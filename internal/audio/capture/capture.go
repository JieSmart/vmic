// Package capture adapts MyGo's audiocapture plugin to the shape the audio
// engine wants: a device list, a start that delivers mono blocks, and a stop
// (Spec 02 §2.1).
//
// The plugin hands over whatever the device's own callback produced - 256, 512
// or 1024 samples, and stereo on many USB microphones - while everything above
// this layer is 48kHz mono. So the conversion lives here and nowhere else: the
// device's rate, its channel count and its block size are all resolved in this
// package, and what comes out is mono float32 at the engine's rate, ready for
// the framer.
package capture

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/egoist/mygo/plugins/audiocapture"
)

// InputDevice is one microphone the sender can choose.
type InputDevice struct {
	ID        string
	Name      string
	IsDefault bool
}

// Capturer is the interface Spec 02 §2.1 specifies.
//
// Start calls onPCM with mono float32 at the engine's sample rate, in blocks of
// whatever size the device produced after conversion; the framer above does not
// care how big they are, which is the point of keeping the conversion here.
type Capturer interface {
	ListDevices() ([]InputDevice, error)
	Start(deviceID string, onPCM func(monoFloat32 []float32)) error
	Stop() error
}

// Options configure the platform capturer.
type Options struct {
	// SampleRate is the engine's rate: everything handed over is resampled to
	// it by the plugin.
	SampleRate int
	// FrameDuration is the block size the plugin aims for.
	FrameDuration time.Duration
	// OnError hears a capture stream failing while it runs.
	OnError func(error)
}

// Device lists the microphones this machine has.
//
// System-audio loopback devices are left out: they are the machine's own output,
// not something to project to another person.
func Device() ([]InputDevice, error) {
	return ListDevices()
}

// ListDevices is Device, named to match the interface it serves.
func ListDevices() ([]InputDevice, error) {
	devs, err := audiocapture.Devices()
	if err != nil {
		return nil, fmt.Errorf("capture: list microphones: %w", err)
	}
	out := make([]InputDevice, 0, len(devs))
	for _, d := range devs {
		if d.Kind != audiocapture.KindMicrophone {
			continue
		}
		out = append(out, InputDevice{ID: d.ID, Name: d.Name, IsDefault: d.IsDefault})
	}
	return out, nil
}

// plugin is the Capturer over MyGo's plugin.
type plugin struct {
	opts Options

	mu  sync.Mutex
	rec *audiocapture.Recorder
}

// New returns a Capturer over MyGo's audiocapture plugin.
func New(opts Options) Capturer {
	if opts.SampleRate == 0 {
		opts.SampleRate = 48000
	}
	if opts.FrameDuration == 0 {
		opts.FrameDuration = 10 * time.Millisecond
	}
	return &plugin{opts: opts}
}

// ListDevices lists the microphones.
func (p *plugin) ListDevices() ([]InputDevice, error) { return ListDevices() }

// Start opens the device and delivers mono blocks to onPCM.
//
// The plugin resamples and mixes to the requested format, so the callback's
// samples are already mono at the engine's rate; what this wrapper adds is the
// contract (one goroutine per recorder, a Stop that always succeeds) and the
// conversion of an arbitrary device into that format, which it asks the plugin
// for explicitly rather than assuming.
func (p *plugin) Start(deviceID string, onPCM func(mono []float32)) error {
	if onPCM == nil {
		return errors.New("capture: Start needs a callback")
	}

	p.mu.Lock()
	if p.rec != nil {
		p.mu.Unlock()
		return errors.New("capture: already recording")
	}
	p.mu.Unlock()

	rec, err := audiocapture.Open(audiocapture.Options{
		DeviceID: deviceID,
		// The engine's format, asked for at the boundary: the plugin converts a
		// stereo 44.1kHz device to this, which is the "mix to mono" step of
		// Spec 02 §2.1 done by the layer that can see the device.
		Format:        audiocapture.Format{SampleRate: p.opts.SampleRate, Channels: 1},
		FrameDuration: p.opts.FrameDuration,
		OnSamples: func(samples []float32, _ audiocapture.FrameInfo) {
			// The plugin reuses the slice after this returns, so a caller that
			// keeps it copies; the contract here says the same.
			onPCM(samples)
		},
		OnError: func(err error) {
			if p.opts.OnError != nil {
				p.opts.OnError(err)
			}
		},
	})
	if err != nil {
		return fmt.Errorf("capture: open the microphone: %w", err)
	}
	if err := rec.Start(); err != nil {
		_ = rec.Close()
		return fmt.Errorf("capture: start the microphone: %w", err)
	}

	p.mu.Lock()
	p.rec = rec
	p.mu.Unlock()
	return nil
}

// Stop closes the device. It is safe to call when nothing is recording.
func (p *plugin) Stop() error {
	p.mu.Lock()
	rec := p.rec
	p.rec = nil
	p.mu.Unlock()
	if rec == nil {
		return nil
	}
	if err := rec.Close(); err != nil {
		return fmt.Errorf("capture: stop the microphone: %w", err)
	}
	return nil
}
