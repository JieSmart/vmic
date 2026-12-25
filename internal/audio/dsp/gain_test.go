package dsp

import (
	"math"
	"testing"
)

// Spec 06 §1 "DSP 管线": gain and the soft limiter must never produce a NaN or
// an overflow, whatever the gain and whatever the input.
func TestGainAndSoftLimitStayFinite(t *testing.T) {
	g := NewGain(2.0)
	for _, amp := range []float64{0, 0.1, 0.5, 0.95, 0.99, 1.0} {
		pcm := make([]float32, 480)
		for i := range pcm {
			pcm[i] = float32(amp)
		}
		g.Process(pcm)
		for i, s := range pcm {
			if math.IsNaN(float64(s)) || math.IsInf(float64(s), 0) {
				t.Fatalf("amp %.2f sample %d is %v", amp, i, s)
			}
			if s > 1 || s < -1 {
				t.Fatalf("amp %.2f sample %d is %v, past full scale", amp, i, s)
			}
		}
	}
}

// Below the threshold the limiter must be exactly transparent, so quiet speech
// is not coloured.
func TestSoftLimitLeavesQuietSamplesAlone(t *testing.T) {
	pcm := []float32{-0.9, -0.5, 0, 0.3, 0.9}
	want := append([]float32(nil), pcm...)
	SoftLimit(pcm)
	for i := range want {
		if pcm[i] != want[i] {
			t.Errorf("sample %d changed from %v to %v", i, want[i], pcm[i])
		}
	}
}

// Above the threshold it must bend, not clip flat: a sample at 2.0 becomes
// noticeably less than 2.0 and still more than the threshold.
func TestSoftLimitBendsInsteadOfClipping(t *testing.T) {
	pcm := []float32{2.0, -2.0, 1.5}
	SoftLimit(pcm)
	if pcm[0] <= SoftLimitValue || pcm[0] >= 1 {
		t.Errorf("2.0 became %v, want between %v and 1", pcm[0], SoftLimitValue)
	}
	if pcm[1] != -pcm[0] {
		t.Errorf("the curve is not symmetric: %v and %v", pcm[0], pcm[1])
	}
	if pcm[2] >= pcm[0] {
		t.Errorf("1.5 (%v) should bend less than 2.0 (%v)", pcm[2], pcm[0])
	}
}

func TestGainClampsToTheUIOffer(t *testing.T) {
	g := NewGain(5)
	if got := g.Linear(); got != 2 {
		t.Errorf("gain %v, want it clamped to 2", got)
	}
	g.SetLinear(-1)
	if got := g.Linear(); got != 0 {
		t.Errorf("gain %v, want 0", got)
	}
	g.SetLinear(math.NaN())
	if got := g.Linear(); got != 1 {
		t.Errorf("a NaN gain became %v, want 1", got)
	}
}

// Spec 02 §2.3: muting fades over 5ms rather than stepping to zero, so the
// waveform has no discontinuity a listener hears as a click.
func TestMuteFadesInFiveMilliseconds(t *testing.T) {
	m := NewMute()
	// A constant 0.5, so the fade is the only thing changing the samples.
	pcm := make([]float32, MuteRampLength)
	for i := range pcm {
		pcm[i] = 0.5
	}
	m.SetMuted(true)
	m.Process(pcm)

	// The first sample is still nearly full and the last is zero: a ramp, not
	// a step.
	if pcm[0] >= 0.5 || pcm[0] < 0.45 {
		t.Errorf("first sample %v, want just below 0.5", pcm[0])
	}
	if last := pcm[len(pcm)-1]; last > 0.01 {
		t.Errorf("last sample %v, want silence", last)
	}
	// Monotonic decrease: no bounce in the middle.
	for i := 1; i < len(pcm); i++ {
		if pcm[i] > pcm[i-1]+1e-6 {
			t.Fatalf("sample %d (%v) rose above sample %d (%v)", i, pcm[i], i-1, pcm[i-1])
		}
	}
	// After the ramp the stage is fully muted.
	if !m.Muted() {
		t.Error("not reported as muted")
	}
	if m.Attenuation() != 0 {
		t.Errorf("attenuation %v after the ramp, want exactly 0", m.Attenuation())
	}

	// Unmuting ramps back up to full.
	rest := make([]float32, MuteRampLength)
	for i := range rest {
		rest[i] = 0.5
	}
	m.SetMuted(false)
	m.Process(rest)
	if rest[len(rest)-1] != 0.5 {
		t.Errorf("unmuted to %v, want 0.5", rest[len(rest)-1])
	}
}

func TestMutePassesSamplesUntouchedWhenAudible(t *testing.T) {
	m := NewMute()
	pcm := []float32{0.1, -0.2, 0.3}
	want := append([]float32(nil), pcm...)
	m.Process(pcm)
	for i := range want {
		if pcm[i] != want[i] {
			t.Errorf("sample %d changed from %v to %v", i, want[i], pcm[i])
		}
	}
}

// Spec 02 §2.5: the gate silences non-speech, but keeps 200ms open after
// speech so a word's tail is not cut off.
func TestVADGateHangoverKeepsWordTails(t *testing.T) {
	g := NewVADGate()
	g.SetEnabled(true)

	speech := make([]float32, 480)
	for i := range speech {
		speech[i] = 0.5
	}

	// A speech frame opens the hold.
	if !g.Process(speech, 0.9) {
		t.Fatal("a speech frame was gated")
	}
	// Silence for HangoverFrames frames still passes, though the probability
	// is zero.
	for i := 0; i < HangoverFrames; i++ {
		frame := make([]float32, 480)
		for j := range frame {
			frame[j] = 0.5
		}
		if !g.Process(frame, 0) {
			t.Fatalf("frame %d of the hangover was gated", i)
		}
		if frame[0] == 0 {
			t.Fatalf("frame %d of the hangover was silenced", i)
		}
	}
	// Past the hangover, silence is gated and blanked.
	frame := make([]float32, 480)
	for j := range frame {
		frame[j] = 0.5
	}
	if g.Process(frame, 0) {
		t.Error("a silent frame past the hangover was let through")
	}
	if frame[0] != 0 {
		t.Errorf("a gated frame still carries %v", frame[0])
	}
}

func TestVADGateOffIsTransparent(t *testing.T) {
	g := NewVADGate() // off by default
	frame := make([]float32, 480)
	for i := range frame {
		frame[i] = 0.001 // far below the -45dBFS threshold
	}
	if !g.Process(frame, 0) {
		t.Error("an off gate gated a frame")
	}
	if frame[0] != 0.001 {
		t.Errorf("an off gate changed the samples: %v", frame[0])
	}
}

// With RNNoise absent the gate falls back to energy, which must still be a
// working gate: quiet frames silence, loud frames pass.
func TestVADGateFallsBackToEnergy(t *testing.T) {
	g := NewVADGate()
	g.SetEnabled(true)

	loud := make([]float32, 480)
	for i := range loud {
		loud[i] = 0.5 // about -6 dBFS
	}
	if !g.Process(loud, -1) { // -1: no probability available
		t.Error("a loud frame was gated")
	}

	// Run out a hangover first, then a quiet frame is gated.
	g2 := NewVADGate()
	g2.SetEnabled(true)
	for i := 0; i < HangoverFrames+1; i++ {
		g2.Process(make([]float32, 480), -1)
	}
	quiet := make([]float32, 480)
	for i := range quiet {
		quiet[i] = 0.001 // about -60 dBFS, below -45
	}
	if g2.Process(quiet, -1) {
		t.Error("a quiet frame passed the energy fallback")
	}
}

func TestMulScaled(t *testing.T) {
	pcm := []float32{1, -0.5, 0.25}
	MulScaled(pcm, 0.5)
	want := []float32{0.5, -0.25, 0.125}
	for i := range want {
		if pcm[i] != want[i] {
			t.Errorf("sample %d is %v, want %v", i, pcm[i], want[i])
		}
	}
}
