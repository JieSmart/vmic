package dsp

import (
	"fmt"
	"os"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

// RNNoise suppresses noise on 10ms frames and reports how likely each frame
// was speech, which the VAD gate reuses (Spec 02 §2.4).
//
// The library is loaded once and shared: each Denoiser has its own state, since
// the suppression is stateful per stream.
type RNNoise struct {
	mu     sync.Mutex
	state  uintptr
	frame  []float32 // scratch for the ×32768 scaling
	closed bool

	processFrame func(state uintptr, out, in unsafe.Pointer) float32
}

// rnnoiseLib is the loaded library, shared by every denoiser.
type rnnoiseLib struct {
	create  func() uintptr
	process func(state uintptr, out, in unsafe.Pointer) float32
	destroy func(state uintptr)
}

var (
	rnnoiseOnce sync.Once
	rnnoiseRef  *rnnoiseLib
	rnnoiseErr  error
)

// loadRNNoise opens librnnoise and binds its three functions.
func loadRNNoise() (*rnnoiseLib, error) {
	rnnoiseOnce.Do(func() {
		path, err := libraryPath(rnnoiseName)
		if err != nil {
			rnnoiseErr = err
			return
		}
		if _, statErr := os.Stat(path); statErr != nil {
			rnnoiseErr = fmt.Errorf("dsp: %s is missing: %w", rnnoiseName, statErr)
			return
		}
		handle, err := openLib(path)
		if err != nil {
			rnnoiseErr = fmt.Errorf("dsp: load %s: %w", path, err)
			return
		}
		ref := &rnnoiseLib{}
		purego.RegisterLibFunc(&ref.create, handle, "rnnoise_create")
		purego.RegisterLibFunc(&ref.process, handle, "rnnoise_process_frame")
		purego.RegisterLibFunc(&ref.destroy, handle, "rnnoise_destroy")
		rnnoiseRef = ref
	})
	return rnnoiseRef, rnnoiseErr
}

// NewRNNoise makes a denoiser. It fails when the library did not load, which
// the app reports as "noise suppression unavailable" rather than as a fatal
// error.
func NewRNNoise() (*RNNoise, error) {
	lib, err := loadRNNoise()
	if err != nil {
		return nil, err
	}
	state := lib.create()
	if state == 0 {
		return nil, fmt.Errorf("dsp: rnnoise_create returned no state")
	}
	return &RNNoise{
		state:        state,
		frame:        make([]float32, RNNoiseFrameSamples),
		processFrame: lib.process,
	}, nil
}

// RNNoiseFrameSamples is the only frame length RNNoise accepts: 480 samples at
// 48kHz, which is the same 10ms the framer emits.
const RNNoiseFrameSamples = 480

// Available reports whether noise suppression can run at all on this machine,
// with the reason when it cannot.
func Available() (bool, string) {
	if _, err := loadRNNoise(); err != nil {
		return false, err.Error()
	}
	return true, ""
}

// Process denoises one 10ms frame in place and returns RNNoise's speech
// probability for it.
//
// The library works in int16 range, so the frame is scaled by 32768 on the way
// in and back on the way out (Spec 02 §2.4); the scaling is the library's
// contract, not a choice.
func (r *RNNoise) Process(pcm []float32) float32 {
	if len(pcm) != RNNoiseFrameSamples {
		panic(fmt.Sprintf("dsp: RNNoise needs %d samples, got %d", RNNoiseFrameSamples, len(pcm)))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return 0
	}
	for i, s := range pcm {
		r.frame[i] = s * 32768
	}
	prob := r.processFrame(r.state, unsafe.Pointer(&r.frame[0]), unsafe.Pointer(&r.frame[0]))
	for i, s := range r.frame {
		pcm[i] = s / 32768
	}
	return prob
}

// Close releases the denoiser's state. It is safe to call twice.
func (r *RNNoise) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.state == 0 {
		r.closed = true
		return
	}
	lib, err := loadRNNoise()
	if err == nil {
		lib.destroy(r.state)
	}
	r.state = 0
	r.closed = true
}
