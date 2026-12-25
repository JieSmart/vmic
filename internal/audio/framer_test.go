package audio

import (
	"math"
	"testing"
)

// Spec 06 §1 row "FIFO 分帧": feed block sizes that are not multiples of 480,
// and check every frame is exactly 480 samples and the concatenation is the
// input, sample for sample.
func TestFramerReassemblesAnyBlockSize(t *testing.T) {
	sizes := []int{1, 2, 3, 127, 256, 337, 480, 481, 512, 1024, 960, 1000, 4800}
	for _, size := range sizes {
		size := size
		t.Run(itoa(size), func(t *testing.T) {
			f := NewFramer()
			// A ramp makes any dropped, duplicated or reordered sample visible.
			const blocks = 7
			input := make([]float32, 0, size*blocks)
			for i := 0; i < size*blocks; i++ {
				input = append(input, float32(i)/float32(size*blocks))
			}

			var got []float32
			f.Process(input, func(frame []float32) {
				if len(frame) != FrameSamples {
					t.Fatalf("frame of %d samples, want %d", len(frame), FrameSamples)
				}
				got = append(got, frame...)
			})

			// Every sample that made a complete frame comes out, in order and
			// unchanged; the remainder stays buffered.
			want := len(input) / FrameSamples * FrameSamples
			if len(got) != want {
				t.Fatalf("got %d samples, want %d (input %d, remainder %d)",
					len(got), want, len(input), len(input)-want)
			}
			for i := range got {
				if got[i] != input[i] {
					t.Fatalf("sample %d is %v, want %v", i, got[i], input[i])
				}
			}
			if f.Pending() != len(input)%FrameSamples {
				t.Errorf("pending %d, want %d", f.Pending(), len(input)%FrameSamples)
			}
		})
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func TestFramerSmallBlocksAccumulate(t *testing.T) {
	f := NewFramer()
	frames := 0
	// 240 samples at a time: every other block completes a frame.
	for i := 0; i < 8; i++ {
		f.Process(make([]float32, 240), func([]float32) { frames++ })
	}
	if frames != 4 {
		t.Errorf("%d frames from 8x240 samples, want 4", frames)
	}
	if f.Pending() != 0 {
		t.Errorf("%d samples left over", f.Pending())
	}
}

func TestFramerResetDropsPartialFrame(t *testing.T) {
	f := NewFramer()
	f.Process(make([]float32, 100), func([]float32) { t.Fatal("no frame from 100 samples") })
	if f.Pending() != 100 {
		t.Fatalf("pending %d", f.Pending())
	}
	f.Reset()
	if f.Pending() != 0 {
		t.Errorf("pending %d after Reset", f.Pending())
	}
	// A full frame after a reset is clean.
	got := 0
	f.Process(make([]float32, FrameSamples), func([]float32) { got++ })
	if got != 1 {
		t.Errorf("%d frames after reset, want 1", got)
	}
}

func TestFramerProcessIntoDropsAndCounts(t *testing.T) {
	f := NewFramer()
	dst := make([]float32, FrameSamples) // room for one frame
	// Feed three frames' worth: one lands, two are dropped.
	n := f.ProcessInto(make([]float32, 3*FrameSamples), dst)
	if n != 1 {
		t.Errorf("wrote %d frames into room for 1", n)
	}
	if f.Dropped() != 2 {
		t.Errorf("dropped %d, want 2", f.Dropped())
	}
}

func TestFramerProcessIntoRejectsRaggedDestination(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("a destination that is not whole frames must panic")
		}
	}()
	NewFramer().ProcessInto(nil, make([]float32, FrameSamples+1))
}

// Spec 06 §1: the framer must run without allocating once made. A test that
// asserts AllocsPerRun is 0 catches a slice append or a closure that escapes.
func TestFramerDoesNotAllocate(t *testing.T) {
	f := NewFramer()
	block := make([]float32, 337)
	// Warm up so the first-call setup is not measured.
	f.Process(block, func([]float32) {})

	allocs := testing.AllocsPerRun(100, func() {
		f.Process(block, func([]float32) {})
	})
	if allocs != 0 {
		t.Errorf("Process allocates %.1f times per call", allocs)
	}
}

// Mono to stereo must be equal amplitude on both channels (M4), interleaved
// and non-interleaved alike.
func TestInterleaveCopiesBothChannels(t *testing.T) {
	src := []float32{-1, -0.5, 0, 0.25, 1}
	dst := make([]float32, 2*len(src))
	Interleave(src, dst)
	for i, s := range src {
		if dst[2*i] != s || dst[2*i+1] != s {
			t.Errorf("frame %d: %.2f/%.2f, want %.2f/%.2f", i, dst[2*i], dst[2*i+1], s, s)
		}
	}
}

func TestInterleaveRejectsShortDestination(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("a short destination must panic")
		}
	}()
	Interleave([]float32{1, 2}, make([]float32, 3))
}

func TestDeinterleaveAveragesChannels(t *testing.T) {
	// Left 1.0, right 0.0 averages to 0.5; both 0.25 stays 0.25.
	interleaved := []float32{1, 0, 0.25, 0.25, -1, -1}
	dst := make([]float32, 3)
	DeinterleaveToMono(interleaved, dst)
	want := []float32{0.5, 0.25, -1}
	for i := range want {
		if dst[i] != want[i] {
			t.Errorf("sample %d is %v, want %v", i, dst[i], want[i])
		}
	}
}

func TestLinearToDB(t *testing.T) {
	cases := []struct {
		amp  float64
		want float64
	}{
		{1, 0},
		{0.5, -6.0206},
		{0.1, -20},
		{0, -60},
		{0.0001, -60}, // below the floor clamps
	}
	for _, c := range cases {
		got := LinearToDB(c.amp)
		if math.Abs(got-c.want) > 0.01 {
			t.Errorf("LinearToDB(%v) = %v, want %v", c.amp, got, c.want)
		}
	}
}

func TestPeakAndRMS(t *testing.T) {
	pcm := []float32{0.1, -0.8, 0.3, 0}
	if got := PeakOf(pcm); math.Abs(got-0.8) > 1e-6 {
		t.Errorf("peak %v, want 0.8", got)
	}
	// RMS of 0.1, -0.8, 0.3, 0 is sqrt((0.01+0.64+0.09+0)/4) = sqrt(0.185).
	want := math.Sqrt(0.185)
	if got := RMSOf(pcm); math.Abs(got-want) > 1e-6 {
		t.Errorf("RMS %v, want %v", got, want)
	}
	// An empty block is silent, not a division by zero.
	if got := RMSOf(nil); got != 0 {
		t.Errorf("RMS of nothing is %v", got)
	}
}
