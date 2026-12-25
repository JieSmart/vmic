// Package playback writes the received audio into the virtual sound card and,
// separately, into the local monitor.
//
// Two things are worth knowing before reading the files here (Spec 02 §3.2–3.3,
// M4 and M7):
//
//   - The main path must never block. It is what the far end is heard through,
//     and a stall there is a dropout in someone's call. So every write to the
//     device is non-blocking, and a full buffer drops frames and counts them.
//   - The monitor is a separate stream in a separate clock domain, feeding the
//     speakers the user actually listens to. A problem with it (buffer full, a
//     headphone jack pulled) must not reach the main path at all, so it has its
//     own buffer, its own volume, and its own failure handling.
package playback

import "github.com/jiesmart/vmic/internal/audio"

// Adapter converts the internal 48kHz mono float32 stream into the format a
// device will accept (Spec 02 §3.2, M4).
//
// The virtual sound card is stereo; the internal pipeline is mono. Every output
// version of a frame is the same sample on both channels, which is the M4
// requirement, and it is the only place the duplication happens.
type Adapter struct {
	// channels is the device's channel count, 2 for both virtual cards.
	channels int
	// interleaved selects L,R,L,R layout; both current devices want that, and
	// the planar path exists for a device that does not.
	interleaved bool
	// dst is the reusable output buffer, a whole number of frames.
	dst []float32
}

// NewStereoAdapter returns an adapter that writes interleaved stereo: the
// shape BlackHole 2ch and CABLE Input both take.
func NewStereoAdapter() *Adapter {
	return &Adapter{channels: 2, interleaved: true}
}

// NewAdapter returns an adapter for a device with the given channel count.
func NewAdapter(channels int, interleaved bool) *Adapter {
	if channels < 1 {
		channels = 1
	}
	return &Adapter{channels: channels, interleaved: interleaved}
}

// Channels is the device's channel count.
func (a *Adapter) Channels() int { return a.channels }

// Adapt converts mono frames into the device's layout, reusing its buffer. The
// returned slice is valid until the next call.
//
// For one channel it is the input unchanged; for two, the sample appears on both
// left and right (M4); for more, on the first two, with the rest silent, which
// is what a surround device wants rather than an error.
func (a *Adapter) Adapt(mono []float32) []float32 {
	needed := len(mono) * a.channels
	if cap(a.dst) < needed {
		a.dst = make([]float32, needed)
	}
	a.dst = a.dst[:needed]

	switch a.channels {
	case 1:
		copy(a.dst, mono)
	case 2:
		audio.Interleave(mono, a.dst)
	default:
		for i := range a.dst {
			a.dst[i] = 0
		}
		for i, s := range mono {
			base := i * a.channels
			a.dst[base] = s
			a.dst[base+1] = s
		}
	}
	return a.dst
}

// AdaptPlanar writes the same conversion into two planes, for a device that
// takes non-interleaved audio: left and right are identical, sample for sample.
func (a *Adapter) AdaptPlanar(mono []float32, left, right []float32) {
	if len(left) < len(mono) || len(right) < len(mono) {
		panic("playback: planar buffers are shorter than the frame")
	}
	copy(left, mono)
	copy(right, mono)
}

// Trim applies the jitter buffer's drift correction to a frame: a positive n
// duplicates n samples, a negative n drops them, spread so the correction is a
// smooth resampling rather than a splice (Spec 02 §3.1).
//
// The result is len(mono)+n samples. The caller's slice is not modified.
func Trim(mono []float32, n int) []float32 {
	if n == 0 {
		return mono
	}
	if n > 0 {
		// Lengthen by repeating samples evenly.
		out := make([]float32, len(mono)+n)
		step := float64(len(mono)) / float64(len(mono)+n)
		for i := range out {
			out[i] = mono[int(float64(i)*step)]
		}
		return out
	}
	// Shorten by dropping samples evenly.
	drop := -n
	out := make([]float32, len(mono)-drop)
	step := float64(len(mono)) / float64(len(out))
	for i := range out {
		out[i] = mono[int(float64(i)*step)]
	}
	return out
}
