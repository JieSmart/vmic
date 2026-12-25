//go:build darwin

package playback

import (
	"fmt"
	"os"
	"strconv"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"

	"github.com/jiesmart/vmic/internal/audio"
	"github.com/jiesmart/vmic/internal/audio/dsp"
)

// coreAudioSink writes into libvmic_audio's lock-free ring, which the C
// HAL render callback drains (Spec 02 §3.3 and the B1 rule).
//
// This file runs on the Go side of that boundary: it makes ordinary goroutine
// calls into the library, and nothing here is linked to the render thread.
type coreAudioSink struct {
	mu     sync.Mutex
	handle uintptr
	ch     int
	closed bool

	write      func(p uintptr, pcm unsafePointer, frames uint32) uint32
	buffered   func(p uintptr) uint32
	underruns  func(p uintptr) uint64
	overruns   func(p uintptr) uint64
	stopFn     func(p uintptr) int32
	destroy    func(p uintptr)
}

// unsafePointer is unsafe.Pointer under a name that says what the C signatures
// take; purego passes it as a plain pointer.
type unsafePointer = unsafe.Pointer

// caLib is the library bound once.
type caLib struct {
	create    func(deviceID uint32, sampleRate float64, channels uint32, ringFrames uint32) uintptr
	start     func(p uintptr) int32
	stop      func(p uintptr) int32
	destroy   func(p uintptr)
	write     func(p uintptr, pcm unsafePointer, frames uint32) uint32
	buffered  func(p uintptr) uint32
	underruns func(p uintptr) uint64
	overruns  func(p uintptr) uint64
}

var (
	caOnce sync.Once
	caFns  *caLib
	caErr  error
)

func loadCA() (*caLib, error) {
	caOnce.Do(func() {
		path, err := dsp.LibraryPath(dsp.VMICAudioName)
		if err != nil {
			caErr = err
			return
		}
		if _, statErr := os.Stat(path); statErr != nil {
			caErr = fmt.Errorf("playback: %s is missing: %w", dsp.VMICAudioName, statErr)
			return
		}
		h, err := dsp.OpenLibrary(path)
		if err != nil {
			caErr = fmt.Errorf("playback: load %s: %w", path, err)
			return
		}
		lib := &caLib{}
		purego.RegisterLibFunc(&lib.create, h, "vmic_ca_create")
		purego.RegisterLibFunc(&lib.start, h, "vmic_ca_start")
		purego.RegisterLibFunc(&lib.stop, h, "vmic_ca_stop")
		purego.RegisterLibFunc(&lib.destroy, h, "vmic_ca_destroy")
		purego.RegisterLibFunc(&lib.write, h, "vmic_ca_write")
		purego.RegisterLibFunc(&lib.buffered, h, "vmic_ca_buffered_frames")
		purego.RegisterLibFunc(&lib.underruns, h, "vmic_ca_underrun_count")
		purego.RegisterLibFunc(&lib.overruns, h, "vmic_ca_overrun_count")
		caFns = lib
	})
	return caFns, caErr
}

// NewVirtualMicSink opens the output stream on the virtual sound card.
//
// deviceID is the CoreAudio object ID that internal/audio/virtualmic reported,
// as a decimal string; "" or "0" asks for the system default output, which is
// what the monitor uses. channels is 2 for the virtual cards; the ring holds
// 200ms, as the C header documents.
func NewVirtualMicSink(deviceID string, channels int) (Sink, error) {
	lib, err := loadCA()
	if err != nil {
		return nil, err
	}
	if channels < 1 {
		channels = 2
	}
	id, err := parseDeviceID(deviceID)
	if err != nil {
		return nil, err
	}
	const ringFrames = 48000 * 200 / 1000
	h := lib.create(id, float64(audio.SampleRate), uint32(channels), ringFrames)
	if h == 0 {
		return nil, fmt.Errorf("playback: could not open audio device %d", id)
	}
	s := &coreAudioSink{
		handle:    h,
		ch:        channels,
		write:     lib.write,
		buffered:  lib.buffered,
		underruns: lib.underruns,
		overruns:  lib.overruns,
		stopFn:    lib.stop,
		destroy:   lib.destroy,
	}
	if rc := lib.start(h); rc != 0 {
		lib.destroy(h)
		return nil, fmt.Errorf("playback: could not start audio device %d (OSStatus %d)", id, rc)
	}
	return s, nil
}

// parseDeviceID reads a CoreAudio object ID, treating "" and "0" as the default
// output.
func parseDeviceID(s string) (uint32, error) {
	if s == "" || s == "0" {
		return 0, nil
	}
	id, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("playback: %q is not an audio device ID: %w", s, err)
	}
	return uint32(id), nil
}

// Write hands frames to the ring. The C side copies what fits and returns the
// count; it never blocks.
func (s *coreAudioSink) Write(interleaved []float32, frames int) (int, error) {
	s.mu.Lock()
	if s.closed || s.handle == 0 {
		s.mu.Unlock()
		return 0, ErrMonitorClosed
	}
	h := s.handle
	s.mu.Unlock()

	if len(interleaved) == 0 || frames == 0 {
		return 0, nil
	}
	n := s.write(h, unsafePointer(&interleaved[0]), uint32(frames))
	return int(n), nil
}

// Channels is the stream's channel count.
func (s *coreAudioSink) Channels() int { return s.ch }

// Buffered is how many frames wait in the ring.
func (s *coreAudioSink) Buffered() int {
	s.mu.Lock()
	h := s.handle
	s.mu.Unlock()
	if h == 0 {
		return 0
	}
	return int(s.buffered(h))
}

// Counters exposes the render callback's underruns and the ring's overruns, for
// the diagnostics the settings page shows.
func (s *coreAudioSink) Counters() (underruns, overruns uint64) {
	s.mu.Lock()
	h := s.handle
	s.mu.Unlock()
	if h == 0 {
		return 0, 0
	}
	return s.underruns(h), s.overruns(h)
}

// Close stops the stream and frees the C player.
func (s *coreAudioSink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	if s.handle != 0 {
		s.stopFn(s.handle)
		s.destroy(s.handle)
		s.handle = 0
	}
	return nil
}
