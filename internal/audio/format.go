// Package audio is VMic's audio engine: the pieces that turn a microphone's
// callback into 10ms frames, clean them up, encode them, and put the far end
// back together into a stream a virtual sound card accepts.
//
// Everything inside works at one format (Spec 02 §1): 48kHz, mono, float32 in
// [-1, 1]. Devices that disagree are converted at the edge by capture and
// playback, never in the middle, so every stage between can be tested with the
// same sample rate and channel count.
package audio

import (
	"math"
	"time"
)

// The internal format. These are the numbers the specs reason with; changing
// one means every buffer length, jitter target and Opus packet size changes
// with it, so they are constants rather than settings.
const (
	// SampleRate is the rate everything inside runs at.
	SampleRate = 48000
	// Channels is the internal channel count: mono.
	Channels = 1

	// FrameMs is the framer's and RNNoise's frame, 10ms.
	FrameMs = 10
	// FrameSamples is FrameMs at SampleRate.
	FrameSamples = SampleRate * FrameMs / 1000 // 480

	// OpusFrameMs is the Opus packet and RTP frame, 20ms.
	OpusFrameMs = 20
	// OpusFrameSamples is OpusFrameMs at SampleRate.
	OpusFrameSamples = SampleRate * OpusFrameMs / 1000 // 960
)

// MuteRampSamples is the length of the mute fade, 5ms, which Spec 02 §2.3
// asks for so a mute is not a click.
const MuteRampSamples = SampleRate * 5 / 1000 // 240

// SoftLimit is where the limiter starts bending, so that gain cannot push a
// sample past full scale into digital clipping.
const SoftLimit = 0.95

// FrameDuration is the frame length as a duration.
func FrameDuration() time.Duration { return FrameMs * time.Millisecond }

// OpusFrameDuration is the Opus packet length as a duration.
func OpusFrameDuration() time.Duration { return OpusFrameMs * time.Millisecond }

// LinearToDB converts an amplitude to dBFS, clamped at -60 as the meter's
// floor. A zero amplitude is the floor, not negative infinity, because the UI
// draws it.
func LinearToDB(amp float64) float64 {
	a := math.Abs(amp)
	if a < 0.001 { // -60 dBFS
		return -60
	}
	db := 20 * math.Log10(a)
	if db < -60 {
		return -60
	}
	if db > 0 {
		return 0
	}
	return db
}

// PeakOf is the largest absolute sample in pcm, for the meter.
func PeakOf(pcm []float32) float64 {
	var peak float64
	for _, s := range pcm {
		if a := math.Abs(float64(s)); a > peak {
			peak = a
		}
	}
	return peak
}

// RMSOf is the root mean square of pcm, which the meter shows alongside the
// peak.
func RMSOf(pcm []float32) float64 {
	if len(pcm) == 0 {
		return 0
	}
	var sum float64
	for _, s := range pcm {
		sum += float64(s) * float64(s)
	}
	return math.Sqrt(sum / float64(len(pcm)))
}
