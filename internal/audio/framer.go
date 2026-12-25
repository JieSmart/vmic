package audio

// Framer turns whatever block sizes a capture callback delivers into fixed
// 10ms frames of exactly FrameSamples samples (Spec 02 §2.2).
//
// A device may hand over 256, 512, 1024 or an odd number like 337 samples at a
// time, and never a multiple of 480; the framer buffers the remainder and
// carries it to the next call, so no sample is dropped and no frame is short.
// It allocates nothing after NewFramer: the carry buffer is preallocated and
// the frame it hands over is the caller's.
type Framer struct {
	carry [FrameSamples]float32
	// have is how many of carry's slots hold samples not yet sent.
	have int
	// dropped counts frames whose output callback panicked-free path was
	// skipped because the caller had no room; see ProcessInto.
	droppedFrames uint64
}

// NewFramer returns an empty framer.
func NewFramer() *Framer { return &Framer{} }

// Reset empties the framer, dropping any partial frame. It is what a device
// switch or a restart calls, since samples from before the switch do not
// belong with samples after it.
func (f *Framer) Reset() {
	f.have = 0
}

// Pending reports how many samples are buffered short of a full frame. A UI
// showing latency, or a test proving nothing is lost, reads it.
func (f *Framer) Pending() int { return f.have }

// Dropped is the number of full frames that were lost because the output
// callback rejected them.
func (f *Framer) Dropped() uint64 { return f.droppedFrames }

// Process feeds in samples and calls onFrame once for every complete frame,
// including a frame that is completed by samples already in the carry buffer
// plus the first few of this block.
//
// onFrame receives a slice backed by the framer's own buffer, valid only for
// the duration of the call: a caller that keeps the samples copies them.
// Process calls it syntactically inside the loop, so the slice is reused and
// no allocation happens per frame.
func (f *Framer) Process(in []float32, onFrame func(frame []float32)) {
	for len(in) > 0 {
		// Fill the carry first: a frame may straddle two blocks, or several
		// small ones may not reach 480 at all.
		need := FrameSamples - f.have
		if need > len(in) {
			need = len(in)
		}
		copy(f.carry[f.have:], in[:need])
		f.have += need
		in = in[need:]

		if f.have == FrameSamples {
			onFrame(f.carry[:])
			f.have = 0
		}
	}
}

// ProcessInto is Process for a caller that needs a frame per callback and can
// say so: it writes up to len(dst) frames' worth of samples into dst and
// returns how many frames it wrote. Samples beyond dst's capacity are dropped
// and counted, which is the non-blocking behaviour the audio path needs.
//
// dst must hold a multiple of FrameSamples samples; ProcessInto panics
// otherwise, since that is a programming error, not an input condition.
func (f *Framer) ProcessInto(in, dst []float32) (frames int) {
	if len(dst)%FrameSamples != 0 {
		panic("audio: ProcessInto needs a destination of whole frames")
	}
	capacity := len(dst) / FrameSamples
	written := 0
	// The same fill-and-emit loop as Process, but emitting into dst.
	for len(in) > 0 {
		need := FrameSamples - f.have
		if need > len(in) {
			need = len(in)
		}
		copy(f.carry[f.have:], in[:need])
		f.have += need
		in = in[need:]

		if f.have == FrameSamples {
			if written < capacity {
				copy(dst[written*FrameSamples:], f.carry[:])
				written++
			} else {
				f.droppedFrames++
			}
			f.have = 0
		}
	}
	return written
}

// Interleave is the Output Format Adapter's mono-to-stereo copy: each mono
// sample becomes the same value on the left and the right channel
// (Spec 02 §3.2, M4). It is the one place the two channels are written, so the
// equal-amplitude property is provable by reading this loop.
//
// dst must hold twice len(src) samples.
func Interleave(src []float32, dst []float32) {
	if len(dst) < 2*len(src) {
		panic("audio: Interleave needs 2 samples per mono sample")
	}
	for i, s := range src {
		dst[2*i] = s
		dst[2*i+1] = s
	}
}

// DeinterleaveToMono mixes an interleaved stereo block into mono by averaging
// the channels, which is what capture does to a stereo device before the
// framer (Spec 02 §2.1).
func DeinterleaveToMono(interleaved []float32, dst []float32) {
	frames := len(interleaved) / 2
	if len(dst) < frames {
		panic("audio: DeinterleaveToMono destination is too short")
	}
	for i := 0; i < frames; i++ {
		dst[i] = (interleaved[2*i] + interleaved[2*i+1]) * 0.5
	}
}
