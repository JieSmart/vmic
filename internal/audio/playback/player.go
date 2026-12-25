package playback

import (
	"errors"
	"fmt"
	"math"
	"sync"
	"sync/atomic"

	"github.com/jiesmart/vmic/internal/audio"
)

// ErrMonitorClosed is returned once the monitor's stream has gone, after a
// device failure; the UI turns it into the "monitoring stopped" notice.
var ErrMonitorClosed = errors.New("playback: the monitor stream is closed")

// Monitor is the local ear monitor (Spec 02 §3.3, M7): a completely separate
// stream from the virtual sound card, in its own clock domain, with its own
// volume and its own non-blocking ring.
//
// Its whole design is "must not be able to hurt the main path". It writes
// through Sink, an interface, so the real stream is the device and a test's
// stream can be a recorder; and when its ring is full or its device fails, it
// drops frames and reports, never blocking the caller.
type Monitor struct {
	// sink is the output stream: the default device on the machine.
	sink Sink
	// ring holds up to monitorRingFrames interleaved stereo frames.
	ring *ringBuffer
	// volume is 0..1, applied on the way in so the ring holds what plays.
	volume atomic.Uint64 // math.Float64bits

	mu       sync.Mutex
	off      bool
	dropped  uint64
	failures uint64
	onFail   func(error)
}

// Sink is an output stream a frame can be written to without blocking.
type Sink interface {
	// Write sends interleaved float32 frames. It returns how many frames the
	// device took; it must never block waiting for room.
	Write(interleaved []float32, frames int) (int, error)
	// Channels is the stream's channel count.
	Channels() int
	// Close stops and releases the stream.
	Close() error
}

// monitorRingFrames is the monitor's buffer, 100ms as Spec 02 §3.3 says.
const monitorRingFrames = 48000 * 100 / 1000

// NewMonitor returns a monitor that writes to sink, started at the given volume
// (0..1).
func NewMonitor(sink Sink, volume float64, onFail func(error)) *Monitor {
	m := &Monitor{
		sink:   sink,
		ring:   newRingBuffer(monitorRingFrames * 2), // interleaved samples
		onFail: onFail,
	}
	m.SetVolume(volume)
	return m
}

// SetVolume sets the monitor's own volume, 0..1.
func (m *Monitor) SetVolume(v float64) {
	if v < 0 {
		v = 0
	}
	if v > 1 {
		v = 1
	}
	m.volume.Store(math.Float64bits(v))
}

// Volume is the monitor's own volume.
func (m *Monitor) Volume() float64 {
	return math.Float64frombits(m.volume.Load())
}

// Write puts one mono frame into the monitor, at the monitor's volume.
//
// It never blocks and never returns an error: a monitor that cannot keep up
// drops frames, and a monitor whose device failed switches itself off. Either
// way the main path is already on its way to the sound card by the time this
// returns.
func (m *Monitor) Write(mono []float32) {
	m.mu.Lock()
	if m.off {
		m.mu.Unlock()
		return
	}
	m.mu.Unlock()

	vol := float32(m.Volume())
	// Interleave at the volume, straight into the ring.
	frames := len(mono)
	need := frames * 2
	if m.ring.free() < need {
		m.mu.Lock()
		m.dropped++
		m.mu.Unlock()
		return
	}
	for _, s := range mono {
		v := s * vol
		m.ring.push(v)
		m.ring.push(v)
	}
	m.drain()
}

// drain hands the ring to the sink as far as it accepts it.
func (m *Monitor) drain() {
	for {
		buf := m.ring.peek()
		if len(buf) == 0 {
			return
		}
		frames := len(buf) / 2
		n, err := m.sink.Write(buf, frames)
		if n > 0 {
			m.ring.discard(n * 2)
		}
		if err != nil {
			m.fail(err)
			return
		}
		if n < frames {
			// The device took part of it; try again next time rather than spin.
			return
		}
	}
}

// fail switches the monitor off after a device error, and reports once.
func (m *Monitor) fail(err error) {
	m.mu.Lock()
	if m.off {
		m.mu.Unlock()
		return
	}
	m.off = true
	m.failures++
	onFail := m.onFail
	m.mu.Unlock()

	if onFail != nil {
		onFail(err)
	}
}

// Close stops the monitor and its stream.
func (m *Monitor) Close() error {
	m.mu.Lock()
	if m.off {
		m.mu.Unlock()
		return nil
	}
	m.off = true
	m.mu.Unlock()
	return m.sink.Close()
}

// Off reports whether the monitor has switched itself off, which the UI shows
// by turning its switch back.
func (m *Monitor) Off() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.off
}

// Dropped is how many frames the monitor discarded for want of room.
func (m *Monitor) Dropped() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.dropped
}

// ringBuffer is a fixed-size float32 ring, enough for the monitor's 100ms and
// for the main path's staging, written and read from one goroutine each.
//
// It is not atomic: the monitor's producer and consumer both run on the audio
// goroutine in practice (the device pulls synchronously), and where they do
// not, the sink's own write is the thing that must not block. Keeping this
// simple and single-threaded is deliberate; the cross-thread case is the C
// ring in libvmic_audio, which is atomic where it has to be.
type ringBuffer struct {
	buf   []float32
	head  int // next write
	tail  int // next read
	count int // samples held
	size  int
}

func newRingBuffer(size int) *ringBuffer {
	return &ringBuffer{buf: make([]float32, size), size: size}
}

// free is how many samples can be pushed. The head and tail are equal both when
// the ring is empty and when it is full, so len() alone cannot tell them apart;
// a separate count is what makes the full case skippable rather than a silent
// overwrite of unread audio.
func (r *ringBuffer) free() int {
	return r.size - r.count
}

// len is how many samples are readable.
func (r *ringBuffer) len() int { return r.count }

// push adds one sample, which the caller has room for.
func (r *ringBuffer) push(v float32) {
	r.buf[r.head] = v
	r.head = (r.head + 1) % r.size
	r.count++
}

// peek returns the readable samples as one or two slices joined by the
// caller; here it copies into a scratch view for simplicity, since the monitor
// writes a whole frame at a time and copies are cheap next to a device write.
func (r *ringBuffer) peek() []float32 {
	n := r.len()
	if n == 0 {
		return nil
	}
	out := make([]float32, n)
	if r.head > r.tail {
		copy(out, r.buf[r.tail:r.head])
	} else {
		copied := copy(out, r.buf[r.tail:])
		copy(out[copied:], r.buf[:r.head])
	}
	return out
}

// discard drops n samples from the read side.
func (r *ringBuffer) discard(n int) {
	if n > r.count {
		n = r.count
	}
	r.tail = (r.tail + n) % r.size
	r.count -= n
}

// ThePlayer is the main path: it writes adapted frames into a Sink.
//
// On macOS the Sink is libvmic_audio's ring and HAL; on Windows it is WASAPI.
// Either way the contract is the same, and it is non-blocking.
type ThePlayer struct {
	sink    Sink
	adapter *Adapter

	mu      sync.Mutex
	frames  uint64
	dropped uint64
	closed  bool
	onError func(error)
}

// NewPlayer writes adapted stereo frames into sink.
func NewPlayer(sink Sink, onError func(error)) *ThePlayer {
	return &ThePlayer{sink: sink, adapter: NewStereoAdapter(), onError: onError}
}

// Write sends one mono frame to the virtual sound card, adapting it to the
// device's channel count (M4).
//
// It never blocks: frames the device cannot take are dropped and counted, which
// is what keeps one slow moment from backing up into the decoder.
func (p *ThePlayer) Write(mono []float32) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.mu.Unlock()

	interleaved := p.adapter.Adapt(mono)
	frames := len(interleaved) / p.adapter.Channels()
	n, err := p.sink.Write(interleaved, frames)

	p.mu.Lock()
	p.frames += uint64(n)
	if n < frames {
		p.dropped += uint64(frames - n)
	}
	onError := p.onError
	p.mu.Unlock()

	if err != nil && onError != nil {
		onError(err)
	}
}

// Buffered is how many frames the device still holds, for the latency display.
func (p *ThePlayer) Buffered() int {
	if b, ok := p.sink.(interface{ Buffered() int }); ok {
		return b.Buffered()
	}
	return 0
}

// Stats returns frames written and dropped.
func (p *ThePlayer) Stats() (written, dropped uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.frames, p.dropped
}

// Close releases the device.
func (p *ThePlayer) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	p.mu.Unlock()
	return p.sink.Close()
}

// ErrFormat reports a device whose format the adapter cannot serve, which the
// app shows rather than guessing at.
func ErrFormat(channels int) error {
	return fmt.Errorf("playback: a device with %d channels is not supported", channels)
}

// silence is the frame played while the jitter buffer is still filling.
func silence(samples int) []float32 { return make([]float32, samples) }

// SilenceFor is silence of one 20ms frame, for the first slots of a stream.
func SilenceFor() []float32 { return silence(audio.OpusFrameSamples) }
