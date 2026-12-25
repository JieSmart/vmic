// Package dsp is the transmit chain's signal processing (Spec 02 §2.3–2.6):
// gain with a soft limiter, a click-free mute, noise suppression, the
// voice-activity gate, and the Opus codec.
//
// It depends on two native libraries loaded with purego, never cgo:
// librnnoise and libopus. Both are optional at run time: a build without them
// still sends and receives audio, with the feature greyed out, because a
// microphone that works beats an app that refuses to start.
package dsp

import (
	"math"
	"sync"
)

// Gain applies input gain, then a soft limiter so that a loud source or a
// high gain bends rather than clips (Spec 02 §2.3).
//
// The limiter is a tanh curve above SoftLimit: samples below it pass
// unchanged, so quiet speech is untouched, and anything above is compressed
// towards 1.0. tanh of the scaled excess approaches 1 but never reaches it,
// which is what keeps the output digital-full-scale safe.
type Gain struct {
	mu     sync.RWMutex
	linear float64 // 0..2
}

// NewGain returns a gain stage at the given linear gain (1 = 100%).
func NewGain(linear float64) *Gain {
	g := &Gain{}
	g.SetLinear(linear)
	return g
}

// SetLinear sets the gain, clamped to the range the UI offers.
func (g *Gain) SetLinear(linear float64) {
	if math.IsNaN(linear) {
		linear = 1
	}
	g.mu.Lock()
	g.linear = clamp(linear, 0, 2)
	g.mu.Unlock()
}

// Linear is the current gain.
func (g *Gain) Linear() float64 {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.linear
}

// Process applies the gain and limiter in place.
func (g *Gain) Process(pcm []float32) {
	gain := float32(g.Linear())
	if gain == 1 {
		softLimit(pcm)
		return
	}
	for i, s := range pcm {
		pcm[i] = float32(softLimitSample(float64(s) * float64(gain)))
	}
}

// SoftLimit applies the limiter alone, for a caller that applied its gain
// elsewhere.
func SoftLimit(pcm []float32) { softLimit(pcm) }

func softLimit(pcm []float32) {
	for i, s := range pcm {
		if s > SoftLimitValue || s < -SoftLimitValue {
			pcm[i] = float32(softLimitSample(float64(s)))
		}
	}
}

// SoftLimitValue is where the limiter stops being transparent. Spec 02 §2.3
// names ±0.95, so quiet and normal speech pass through untouched and only the
// approach to full scale is curved.
const SoftLimitValue = 0.95

// softLimitSample is the limiter's curve. Below the knee it is the identity,
// so ordinary speech is untouched. Above it, the excess u is compressed by the
// rational curve u/(u+1), which:
//
//   - meets the knee at value SoftLimitValue with slope 1, so there is no
//     audible kink where it engages,
//   - is monotonic and spreads a 2x overdrive over the whole remaining
//     headroom (input 1.0 → 0.975, 1.5 → 0.996, 2.0 → 0.998), where a tanh
//     curve with so little headroom saturates within a decibel and would clip
//     a hot signal flat anyway,
//   - approaches full scale without reaching it.
//
// Spec 02 §2.3 asks for a soft limiter rather than a hard clip; this curve is
// what delivers that with 0.05 of headroom to work in.
func softLimitSample(x float64) float64 {
	a := math.Abs(x)
	if a <= SoftLimitValue {
		return x
	}
	headroom := 1 - SoftLimitValue
	u := (a - SoftLimitValue) / headroom
	bent := SoftLimitValue + headroom*u/(u+1)
	if bent > maxAmplitude {
		bent = maxAmplitude
	}
	if x < 0 {
		return -bent
	}
	return bent
}

// maxAmplitude is one step inside full scale, so the output is always a legal
// float32 sample and never reaches the value that some DACs treat as invalid.
const maxAmplitude = 0.999999

// Mute is a click-free mute: a 5ms linear fade in and out (Spec 02 §2.3), so
// turning the microphone off does not produce a step in the waveform that a
// listener hears as a pop.
//
// The fade runs on the sample stream itself: the stage keeps where the ramp
// currently sits and moves one step per sample towards the target, so a mute
// asked for in the middle of a block finishes inside it, and a mute asked for
// twice in a row does not restart the ramp.
type Mute struct {
	mu sync.RWMutex
	// muted is the target the user asked for.
	muted bool
	// pos is where the ramp sits, counted in samples from silence: 0 is fully
	// muted and rampLen is fully audible. It moves one per sample until it
	// reaches its end, which is why it lands exactly on 0 and on rampLen
	// instead of drifting a rounding error away from them.
	pos     int
	rampLen int
}

// NewMute returns an unmuted stage. The default is already audible, so the
// first block passes through without a ramp.
func NewMute() *Mute {
	return &Mute{pos: MuteRampLength, rampLen: MuteRampLength}
}

// MuteRampLength is the fade length the stage uses. It is 240 samples (5ms),
// as Spec 02 §2.3 asks; a test can substitute a shorter ramp to check the
// shape without 480 samples of arithmetic.
const MuteRampLength = 240

// SetMuted asks for mute (true) or sound (false). The change takes effect over
// the next 5ms, not instantly.
func (m *Mute) SetMuted(muted bool) {
	m.mu.Lock()
	m.muted = muted
	m.mu.Unlock()
}

// Muted reports the target, not the ramp's current position: a caller asking
// whether the user muted reads the intent.
func (m *Mute) Muted() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.muted
}

// Attenuation is the ramp's current multiplier, for a test to watch it move.
func (m *Mute) Attenuation() float64 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return float64(m.pos) / float64(m.rampLen)
}

// Process applies the ramp in place.
//
// Fully audible blocks are returned untouched, and fully muted ones are zeroed
// outright, which is the "skip the work while muted" the spec allows; only the
// ramp itself scales sample by sample.
func (m *Mute) Process(pcm []float32) {
	m.mu.Lock()
	muted, pos, rampLen := m.muted, m.pos, m.rampLen
	if !muted && pos == rampLen {
		m.mu.Unlock()
		return
	}
	perSample := func() {
		for i := range pcm {
			switch {
			case muted && pos > 0:
				pos--
			case !muted && pos < rampLen:
				pos++
			}
			pcm[i] = float32(float64(pcm[i]) * float64(pos) / float64(rampLen))
		}
	}
	m.mu.Unlock()

	if muted && pos == 0 {
		for i := range pcm {
			pcm[i] = 0
		}
		return
	}
	perSample()

	m.mu.Lock()
	m.pos = pos
	m.mu.Unlock()
}

// VADGate is the voice-activity gate (Spec 02 §2.5): when the user turns it on,
// frames judged non-speech are silenced, with a hangover so the end of a word
// is not cut off.
//
// The judgement comes from RNNoise's probability when that runs, or from the
// frame's energy when it does not; the gate only decides what to silence.
type VADGate struct {
	mu       sync.RWMutex
	enabled  bool
	holdoff  int // frames still to keep open after speech ended
	holdMax  int
	thresholdDB float64
	lastSpeech bool
}

// NewVADGate returns a gate that keeps 200ms (20 frames) open after speech, as
// the spec's hangover asks.
func NewVADGate() *VADGate {
	return &VADGate{
		holdMax:     HangoverFrames,
		thresholdDB: -45,
	}
}

// HangoverFrames is the 200ms hold after speech, in 10ms frames.
const HangoverFrames = 200 / 10

// SetEnabled turns the gate on or off. Off passes every frame through.
func (v *VADGate) SetEnabled(on bool) {
	v.mu.Lock()
	v.enabled = on
	v.mu.Unlock()
}

// Enabled reports whether the gate is filtering.
func (v *VADGate) Enabled() bool {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return v.enabled
}

// Process silences pcm when the gate is on and the frame is not speech, or is
// within the hangover after speech. speechProb is RNNoise's probability when
// available, or a negative value to use the frame's energy instead.
//
// It returns whether the frame was let through, so the transmitter can skip
// encoding silence (or let DTX carry it).
func (v *VADGate) Process(pcm []float32, speechProb float32) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.enabled {
		return true
	}
	speech := v.isSpeechLocked(pcm, speechProb)
	if speech {
		v.holdoff = v.holdMax
		v.lastSpeech = true
		return true
	}
	if v.holdoff > 0 {
		v.holdoff--
		return true
	}
	v.lastSpeech = false
	for i := range pcm {
		pcm[i] = 0
	}
	return false
}

func (v *VADGate) isSpeechLocked(pcm []float32, speechProb float32) bool {
	if speechProb >= 0 {
		return speechProb >= 0.5
	}
	// No RNNoise: fall back to energy against the dBFS threshold.
	peak := 0.0
	for _, s := range pcm {
		if a := math.Abs(float64(s)); a > peak {
			peak = a
		}
	}
	if peak <= 0 {
		return false
	}
	return 20*math.Log10(peak) >= v.thresholdDB
}

// clamp keeps v inside [lo, hi].
func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// stateless helpers

// MulScaled multiplies pcm by k in place, for a caller that has its own gain
// computation (the monitor volume).
func MulScaled(pcm []float32, k float64) {
	f := float32(k)
	for i := range pcm {
		pcm[i] *= f
	}
}
