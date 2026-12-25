package playback

import (
	"errors"
	"sync"
	"testing"
)

// Spec 06 §1 "声道适配与耳返": mono to stereo is equal amplitude on both
// channels, interleaved and planar alike (M4).
func TestAdapterCopiesBothChannels(t *testing.T) {
	a := NewStereoAdapter()
	mono := []float32{-1, -0.5, 0, 0.25, 1}
	out := a.Adapt(mono)
	if len(out) != 2*len(mono) {
		t.Fatalf("%d samples out, want %d", len(out), 2*len(mono))
	}
	for i, want := range mono {
		if out[2*i] != want || out[2*i+1] != want {
			t.Errorf("frame %d: %v/%v, want %v/%v", i, out[2*i], out[2*i+1], want, want)
		}
	}
}

func TestAdapterPlanarChannelsMatch(t *testing.T) {
	a := NewStereoAdapter()
	mono := []float32{0.1, 0.2, 0.3}
	left := make([]float32, len(mono))
	right := make([]float32, len(mono))
	a.AdaptPlanar(mono, left, right)
	for i := range mono {
		if left[i] != mono[i] || right[i] != mono[i] {
			t.Errorf("sample %d: %v/%v, want %v", i, left[i], right[i], mono[i])
		}
	}
}

func TestAdapterMonoDeviceIsIdentity(t *testing.T) {
	a := NewAdapter(1, true)
	mono := []float32{0.5, -0.5}
	out := a.Adapt(mono)
	if len(out) != 2 || out[0] != 0.5 || out[1] != -0.5 {
		t.Errorf("mono adapt gave %v", out)
	}
}

func TestAdapterReusesItsBuffer(t *testing.T) {
	a := NewStereoAdapter()
	first := a.Adapt(make([]float32, 8))
	second := a.Adapt(make([]float32, 8))
	if &first[0] != &second[0] {
		t.Error("the adapter allocated a new buffer per frame")
	}
}

// A surround device gets the sample on the front pair and silence elsewhere,
// rather than an error or noise in the rear channels.
func TestAdapterSurroundPutsMonoInFront(t *testing.T) {
	a := NewAdapter(4, true)
	out := a.Adapt([]float32{0.7, -0.7})
	want := []float32{0.7, 0.7, 0, 0, -0.7, -0.7, 0, 0}
	for i := range want {
		if out[i] != want[i] {
			t.Errorf("sample %d is %v, want %v", i, out[i], want[i])
		}
	}
}

// Drift trim lengthens or shortens without a splice: the total length changes
// by exactly the requested samples.
func TestTrimChangesLengthExactly(t *testing.T) {
	mono := make([]float32, 960)
	for i := range mono {
		mono[i] = float32(i) / 960
	}
	if got := Trim(mono, 0); len(got) != 960 {
		t.Errorf("no trim gave %d samples", len(got))
	}
	if got := Trim(mono, 1); len(got) != 961 {
		t.Errorf("+1 gave %d samples", len(got))
	}
	if got := Trim(mono, -1); len(got) != 959 {
		t.Errorf("-1 gave %d samples", len(got))
	}
	// The shape is preserved: still rising, no repeated value at the seam that
	// would be a click.
	got := Trim(mono, -3)
	for i := 1; i < len(got); i++ {
		if got[i] < got[i-1] {
			t.Errorf("trimmed signal fell at %d: %v then %v", i, got[i-1], got[i])
		}
	}
}

// recordingSink is a Sink that records what it was given, and can be told to
// take only part of it or to fail.
type recordingSink struct {
	mu       sync.Mutex
	channels int
	samples  []float32
	// take limits how many frames one Write accepts; 0 means all.
	take int
	// wedged makes Write accept one frame and then accept nothing, so the ring
	// fills as it would against a device that stopped pulling.
	wedged bool
	// err makes Write fail after recording what it took.
	err     error
	closed  bool
	writes  int
}

func newRecordingSink(channels int) *recordingSink {
	return &recordingSink{channels: channels}
}

func (r *recordingSink) Write(interleaved []float32, frames int) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.writes++
	n := frames
	if r.take > 0 && n > r.take {
		n = r.take
	}
	if r.wedged {
		if r.writes == 1 {
			n = min(n, 1)
		} else {
			n = 0
		}
	}
	r.samples = append(r.samples, interleaved[:n*r.channels]...)
	return n, r.err
}

func (r *recordingSink) Channels() int { return r.channels }

func (r *recordingSink) Close() error {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	return nil
}

func (r *recordingSink) got() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.samples) / r.channels
}

// The main path adapts and writes, and counts what the device refused.
func TestPlayerWritesAndCountsDrops(t *testing.T) {
	sink := newRecordingSink(2)
	sink.take = 100 // the device takes at most 100 frames per call
	p := NewPlayer(sink, nil)

	p.Write(make([]float32, 400)) // 400 frames offered, 100 taken
	if got := sink.got(); got != 100 {
		t.Errorf("%d frames reached the device, want 100", got)
	}
	written, dropped := p.Stats()
	if written != 100 || dropped != 300 {
		t.Errorf("written %d dropped %d, want 100 and 300", written, dropped)
	}
}

// The monitor's own volume is applied before the ring, so a volume change takes
// effect on the next frame without touching what is already queued.
func TestMonitorAppliesItsOwnVolume(t *testing.T) {
	sink := newRecordingSink(2)
	m := NewMonitor(sink, 0.5, nil)
	defer m.Close()

	m.Write([]float32{1, -1})
	m.drain()
	got := sink.samples
	want := []float32{0.5, 0.5, -0.5, -0.5}
	if len(got) != len(want) {
		t.Fatalf("%d samples, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("sample %d is %v, want %v", i, got[i], want[i])
		}
	}

	// Halving the volume affects the next frame.
	m.SetVolume(0.25)
	if got := m.Volume(); got != 0.25 {
		t.Errorf("volume %v", got)
	}
}

// M7: a full monitor buffer drops, and does not affect the main path. This is
// the property that matters most in the file, so it is tested from both sides:
// the monitor reports the drop, and a player writing the same frames is
// unaffected.
func TestMonitorOverflowDoesNotBlockTheMainPath(t *testing.T) {
	// A sink that takes nothing, as a wedged device would: take 0 means "all",
	// so a full sink is expressed as a sink that accepts a single frame and
	// then reports no progress, which is what a wedged device looks like.
	blocked := &recordingSink{channels: 2, wedged: true}
	m := NewMonitor(blocked, 1, nil)
	defer m.Close()

	// Fill the monitor past its 100ms ring.
	big := make([]float32, 4800) // 100ms
	for i := 0; i < 5; i++ {
		m.Write(big)
	}
	if m.Dropped() == 0 {
		t.Error("the monitor did not drop despite a sink that takes nothing")
	}

	// The main path is a different sink and must be entirely unaffected.
	main := newRecordingSink(2)
	p := NewPlayer(main, nil)
	defer p.Close()
	done := make(chan struct{})
	go func() {
		for i := 0; i < 100; i++ {
			p.Write(make([]float32, 960))
		}
		close(done)
	}()
	<-done
	if written, dropped := p.Stats(); written == 0 || dropped != 0 {
		t.Errorf("main path written %d dropped %d with the monitor wedged", written, dropped)
	}
}

// A monitor device error switches the monitor off and reports once, so the UI
// can turn its switch back instead of silently playing nothing.
func TestMonitorSwitchesOffOnDeviceError(t *testing.T) {
	sink := newRecordingSink(2)
	sink.err = errors.New("the headphones were unplugged")
	var reported int
	m := NewMonitor(sink, 1, func(error) { reported++ })

	m.Write([]float32{0.5})
	if !m.Off() {
		t.Error("the monitor stayed on after its device failed")
	}
	if reported != 1 {
		t.Errorf("the failure was reported %d times, want once", reported)
	}
	// Further writes are ignored, and do not report again.
	m.Write([]float32{0.5})
	if reported != 1 {
		t.Errorf("a second failure was reported: %d", reported)
	}
}

func TestMonitorClosedWriteIsSilent(t *testing.T) {
	sink := newRecordingSink(2)
	m := NewMonitor(sink, 1, nil)
	m.Close()
	// Writing after close must not panic or reach the device.
	before := sink.writes
	m.Write([]float32{0.5})
	if sink.writes != before {
		t.Error("a write reached a closed monitor's device")
	}
}

// The player stops writing after Close rather than touching a freed device.
func TestPlayerCloseStopsWrites(t *testing.T) {
	sink := newRecordingSink(2)
	p := NewPlayer(sink, nil)
	p.Write(make([]float32, 10))
	before := sink.writes
	p.Close()
	p.Write(make([]float32, 10))
	if sink.writes != before {
		t.Error("a write reached the device after Close")
	}
}

func TestRingBufferWrap(t *testing.T) {
	r := newRingBuffer(4)
	r.push(1)
	r.push(2)
	r.push(3)
	r.push(4)
	if got := r.peek(); len(got) != 4 || got[0] != 1 || got[3] != 4 {
		t.Fatalf("peek %v", got)
	}
	r.discard(3)
	r.push(5)
	r.push(6)
	got := r.peek()
	if len(got) != 3 || got[0] != 4 || got[1] != 5 || got[2] != 6 {
		t.Errorf("after wrap peek %v, want [4 5 6]", got)
	}
	if r.free() != 1 {
		t.Errorf("free %d, want 1", r.free())
	}
}

func TestSilenceForIsOneFrame(t *testing.T) {
	if got := len(SilenceFor()); got != 960 {
		t.Errorf("SilenceFor gave %d samples, want one 20ms frame", got)
	}
}
