package app

import (
	"errors"
	"fmt"
	"log"

	"github.com/jiesmart/vmic/internal/audio/capture"

	sessionpkg "github.com/jiesmart/vmic/internal/session"


	"github.com/jiesmart/vmic/internal/audio"
	"github.com/jiesmart/vmic/internal/audio/dsp"
	"github.com/jiesmart/vmic/internal/audio/playback"
	"github.com/jiesmart/vmic/internal/audio/virtualmic"
	"github.com/jiesmart/vmic/internal/config"
	"github.com/jiesmart/vmic/internal/transport/signaling"
	"github.com/jiesmart/vmic/internal/ui"
)

// transmit is the sender's audio path: capture, the 10ms framer, the DSP chain,
// 20ms assembly and the encoder, with the session's transport on the end.
//
// It runs on the capture goroutine, so nothing here allocates per frame and
// nothing touches a signal: the meter goes through model.PostLevel, which is a
// pair of atomics the UI reads from its ticker.
type transmit struct {
	model *ui.Model
	framer *audio.Framer
	gain   *dsp.Gain
	mute   *dsp.Mute
	vad    *dsp.VADGate
	rn     *dsp.RNNoise
	gateOn bool

	// acc assembles two 10ms frames into one 20ms packet.
	acc []float32
	// pcm is the 20ms scratch the encoder reads.
	pcm []float32

	// send is the session's SendAudio, installed when the session connects.
	send func(pcm []float32) error
}

// newTransmit builds the chain for the sender's current settings.
func newTransmit(model *ui.Model, cfg config.Config) (*transmit, error) {
	t := &transmit{
		model:  model,
		framer: audio.NewFramer(),
		gain:   dsp.NewGain(cfg.Sender.InputGain),
		mute:   dsp.NewMute(),
		vad:    dsp.NewVADGate(),
		acc:    make([]float32, 0, audio.OpusFrameSamples),
		pcm:    make([]float32, audio.OpusFrameSamples),
		gateOn: cfg.Sender.VAD,
	}
	t.vad.SetEnabled(cfg.Sender.VAD)
	if cfg.Sender.RNNoise {
		rn, err := dsp.NewRNNoise()
		if err != nil {
			// Noise suppression is optional by Spec 02 §2.4: report it and keep
			// sending, rather than refusing to start a call over it.
			model.SetRNNoiseStatus(false, err.Error())
		} else {
			t.rn = rn
			model.SetRNNoiseStatus(true, "")
		}
	}
	return t, nil
}

// Close releases the denoiser.
func (t *transmit) Close() {
	if t.rn != nil {
		t.rn.Close()
		t.rn = nil
	}
}

// onBlock is the capture callback: one block of mono float32, of whatever size
// the device delivered.
func (t *transmit) onBlock(block []float32) {
	t.framer.Process(block, func(frame []float32) {
		// The framer hands over its own buffer, valid for this call, and every
		// stage writes in place.
		t.gain.Process(frame)
		t.mute.Process(frame)

		// RNNoise's probability doubles as the VAD; without it the gate falls
		// back to the frame's energy.
		prob := float32(-1)
		if t.rn != nil {
			prob = t.rn.Process(frame)
		}
		t.vad.SetEnabled(t.gateOn)
		t.vad.Process(frame, prob)

		t.model.PostLevel(float64(audio.PeakOf(frame)), audio.LinearToDB(audio.PeakOf(frame)))

		// Two 10ms frames make one 20ms Opus packet.
		t.acc = append(t.acc, frame...)
		if len(t.acc) < audio.OpusFrameSamples {
			return
		}
		copy(t.pcm, t.acc)
		t.acc = t.acc[:0]
		if err := t.send(t.pcm); err != nil {
			// A failed send is the session's to notice and retry. The capture
			// loop keeps running so a reconnect resumes without restarting the
			// microphone, which would take half a second and a permission.
			log.Printf("vmic: send audio: %v", err)
		}
	})
}

// sender is the engine's live send session.
type sender struct {
	transmit *transmit
	capture  *captureStream
	ctrl     *sessionpkg.Controller
}

// StartSender opens the microphone and the session.
func (e *Engine) StartSender(req ui.ConnectRequest, room, pin, deviceID string) error {
	cfg := e.store.Snapshot()
	model := e.modelRef()
	if model == nil {
		return errors.New("vmic: not ready")
	}

	tx, err := newTransmit(model, cfg)
	if err != nil {
		return err
	}

	enc, err := dsp.NewEncoder(dsp.EncoderOptions{
		BitrateBPS: cfg.Sender.OpusBitrateBPS,
		FEC:        true,
		DTX:        cfg.Sender.OpusDTX,
	})
	if err != nil {
		tx.Close()
		return fmt.Errorf("vmic: the Opus encoder did not start: %w", err)
	}

	s := &sender{transmit: tx}

	ctrl, err := sessionpkg.New(sessionpkg.Config{
		Role:          sessionpkg.SendRole,
		Room:          room,
		PIN:           pin,
		DeviceName:    e.deviceName(),
		InstanceID:    cfg.ClientInstanceID,
		AutoReconnect: cfg.AutoReconnect,
		Audio:         &senderAudio{enc: enc},
		Events:        e.sendEvents(),
		Connect: func() (sessionpkg.Transport, error) {
			return e.dialTransport(sessionpkg.SendRole, req, room, pin)
		},
	})
	if err != nil {
		enc.Close()
		tx.Close()
		return err
	}
	s.ctrl = ctrl
	tx.send = ctrl.SendAudio

	// The microphone: opened after the session exists, so a refused connection
	// does not flash the microphone permission.
	cap, err := openCapture(deviceID, tx.onBlock)
	if err != nil {
		ctrl.Shutdown()
		enc.Close()
		tx.Close()
		return fmt.Errorf("vmic: open the microphone: %w", err)
	}
	s.capture = cap

	e.mu.Lock()
	e.sender = s
	e.mu.Unlock()

	if err := ctrl.Connect(); err != nil {
		e.stopSender()
		return err
	}
	return nil
}

// stopSender ends the session and releases the microphone.
func (e *Engine) stopSender() {
	e.mu.Lock()
	s := e.sender
	e.sender = nil
	e.mu.Unlock()
	if s == nil {
		return
	}
	if s.ctrl != nil {
		_ = s.ctrl.Disconnect()
	}
	if s.capture != nil {
		s.capture.Close()
	}
	if s.transmit != nil {
		s.transmit.Close()
	}
}

// senderEvents maps the controller's reports onto the model.
func (e *Engine) sendEvents() sessionpkg.Events {
	model := e.modelRef()
	toUI := func(state sessionpkg.State) {
		switch state {
		case sessionpkg.Connecting:
			model.SetConnecting()
		case sessionpkg.Connected:
			// The peer name arrives with the transport's joined message.
			if name := e.peerName(); name != "" {
				model.SetConnected(name)
			} else {
				model.SetConnected("")
			}
		case sessionpkg.Reconnecting:
			model.SetReconnecting()
		case sessionpkg.PendingTakeover:
			// The dialog is raised by OnTakeover below.
		default:
			model.SetIdle()
		}
	}
	return sessionpkg.Events{
		OnState:  toUI,
		OnPeer:   func(name string) { model.SetConnected(name) },
		OnStats:  func(rtt int, loss float64, kbps int) { model.SetStats(rtt, loss, kbps) },
		OnLevel:  func(peak, db float64) { model.PostLevel(peak, db) },
		OnError:  func(msg string) { model.SetError(msg) },
		OnNotice: func(msg string) { model.SetNotice(msg) },
	}
}

// receiver is the engine's live receive session.
type receiver struct {
	ctrl   *sessionpkg.Controller
	sink   playback.Sink
	monitor *playback.Monitor
	lan    *lanReceiver
}

// StartReceiver opens the virtual sound card and the session.
func (e *Engine) StartReceiver(req ui.ConnectRequest, room, pin string) error {
	cfg := e.store.Snapshot()
	model := e.modelRef()
	if model == nil {
		return errors.New("vmic: not ready")
	}

	drv, err := virtualmic.New().Detect()
	if err != nil {
		return err
	}
	if !drv.Installed {
		return fmt.Errorf("vmic: the virtual microphone is not installed")
	}
	// The device must be at the rate the engine runs at; a mismatched rate
	// would make every frame the wrong length.
	if err := virtualmic.New().AlignSampleRate(drv.RenderDeviceID, audio.SampleRate); err != nil {
		log.Printf("vmic: align the virtual microphone's sample rate: %v", err)
	}

	// The device the manager reported, as the sink's own identifier: on macOS
	// that is its CoreAudio object ID, on Windows the endpoint ID the manager
	// found.
	sink, err := playback.NewVirtualMicSink(drv.RenderDeviceID, 2)
	if err != nil {
		return err
	}

	dec, err := dsp.NewDecoder()
	if err != nil {
		_ = sink.Close()
		return fmt.Errorf("vmic: the Opus decoder did not start: %w", err)
	}

	// The monitor, when the user has it on, is part of the session from the
	// start: giving it to the controller later would mean the first audio played
	// unheard. It writes to the default output, which is where the user's
	// headphones are.
	r := &receiver{sink: sink}
	if on, volume := model.MonitorOn(); on {
		if mon := e.newMonitor(volume); mon != nil {
			r.monitor = mon
		}
	}

	ctrl, err := sessionpkg.New(sessionpkg.Config{
		Role:          sessionpkg.ReceiveRole,
		Room:          room,
		PIN:           pin,
		DeviceName:    e.deviceName(),
		InstanceID:    cfg.ClientInstanceID,
		Sink:          sink,
		Monitor:       r.monitor,
		AutoReconnect: cfg.AutoReconnect,
		Audio:         &receiverAudio{dec: dec},
		Events:        e.receiveEvents(),
		Connect: func() (sessionpkg.Transport, error) {
			return e.dialTransport(sessionpkg.ReceiveRole, req, room, pin)
		},
	})
	if err != nil {
		dec.Close()
		_ = sink.Close()
		return err
	}
	r.ctrl = ctrl

	e.mu.Lock()
	e.receiver = r
	e.mu.Unlock()

	// Take over the system microphone only once the session is up. Doing it
	// before would leave the user's microphone switched if the connection is
	// refused, and the marker exists for crashes, not for refusals.
	if cfg.Receiver.AutoSwitchDefaultMic {
		if rec := e.receiveEvents(); rec.OnError != nil {
			// The takeover's failure is reported through the normal error path.
			if err := e.takeOverDefaultInput(drv.CaptureDeviceID); err != nil {
				rec.OnError(err.Error())
			}
		}
	}

	if err := ctrl.Connect(); err != nil {
		_ = e.restoreDefaultInput()
		e.stopReceiver()
		return err
	}
	return nil
}

// stopReceiver ends the session and releases the sound card.
func (e *Engine) stopReceiver() {
	e.mu.Lock()
	r := e.receiver
	e.receiver = nil
	e.mu.Unlock()
	if r == nil {
		return
	}
	if r.ctrl != nil {
		_ = r.ctrl.Disconnect()
	}
	if r.monitor != nil {
		_ = r.monitor.Close()
	}
	if r.sink != nil {
		_ = r.sink.Close()
	}
	// The system microphone goes back to the device the marker names, which is
	// the same path a crashed run's recovery takes.
	if err := e.restoreDefaultInput(); err != nil {
		log.Printf("vmic: restore the default microphone: %v", err)
	}
}

// receiveEvents maps the controller's reports onto the model, including the
// takeover prompt the receiver itself answers.
func (e *Engine) receiveEvents() sessionpkg.Events {
	model := e.modelRef()
	return sessionpkg.Events{
		OnState: func(state sessionpkg.State) {
			switch state {
			case sessionpkg.Connecting:
				model.SetConnecting()
			case sessionpkg.Connected:
				model.SetConnected(e.peerName())
			case sessionpkg.Reconnecting:
				model.SetReconnecting()
			case sessionpkg.PendingTakeover:
				model.SetConnecting()
			default:
				model.SetIdle()
			}
		},
		OnPeer: func(name string) { model.SetConnected(name) },
		OnLevel: func(peak, db float64) {
			model.PostLevel(peak, db)
		},
		OnStats: func(rtt int, loss float64, kbps int) {
			model.SetStats(rtt, loss, kbps)
		},
		OnError: func(msg string) { model.SetError(msg) },
		OnNotice: func(msg string) { model.SetNotice(msg) },
		OnTakeover: func(req signaling.TakeoverRequest) {
			// The receiver's own UI answers; the model raises the dialog and the
			// answer comes back through AnswerTakeover.
			model.BeginTakeover(ui.TakeoverPrompt{
				RequestID:  req.RequestID,
				SenderName: req.NewSenderName,
				Source:     req.Source,
			})
		},
		OnTakeoverEnded: func() { model.EndTakeover() },
	}
}

// senderAudio is a sender's codec side.
type senderAudio struct{ enc *dsp.Encoder }

func (a *senderAudio) Encoder() sessionpkg.Encoder { return a.enc }
func (a *senderAudio) Decoder() sessionpkg.Decoder { return nil }

// receiverAudio is a receiver's codec side.
type receiverAudio struct{ dec *dsp.Decoder }

func (a *receiverAudio) Encoder() sessionpkg.Encoder { return nil }
func (a *receiverAudio) Decoder() sessionpkg.Decoder { return a.dec }

// captureStream is the microphone, through internal/audio/capture.
type captureStream struct {
	capturer capture.Capturer
}

// openCapture starts the microphone and delivers mono blocks to onBlock.
//
// The adapter lives in internal/audio/capture: it is where a stereo 44.1kHz
// device becomes the 48kHz mono the engine runs at, which is the one place that
// conversion should happen (Spec 02 §2.1).
func openCapture(deviceID string, onBlock func([]float32)) (*captureStream, error) {
	c := capture.New(capture.Options{
		SampleRate:    audio.SampleRate,
		FrameDuration: audio.FrameDuration(),
		OnError:       func(err error) { log.Printf("vmic: capture: %v", err) },
	})
	if err := c.Start(deviceID, onBlock); err != nil {
		return nil, err
	}
	return &captureStream{capturer: c}, nil
}

// Close stops the microphone.
func (c *captureStream) Close() {
	if c.capturer != nil {
		_ = c.capturer.Stop()
		c.capturer = nil
	}
}

// muteCapture applies the mute request to the live chain.
func (e *Engine) muteCapture(muted bool) {
	e.mu.Lock()
	s := e.sender
	e.mu.Unlock()
	if s != nil && s.transmit != nil {
		s.transmit.mute.SetMuted(muted)
	}
}

// setCaptureGain applies the gain request.
func (e *Engine) setCaptureGain(linear float64) {
	e.mu.Lock()
	s := e.sender
	e.mu.Unlock()
	if s != nil && s.transmit != nil {
		s.transmit.gain.SetLinear(linear)
	}
}

// setCaptureGate applies the VAD switch.
func (e *Engine) setCaptureGate(on bool) {
	e.mu.Lock()
	s := e.sender
	e.mu.Unlock()
	if s != nil && s.transmit != nil {
		s.transmit.gateOn = on
	}
}

// setRNNoiseEnabled turns the denoiser on or off for the live chain.
func (e *Engine) setRNNoiseEnabled(on bool) {
	e.mu.Lock()
	s := e.sender
	e.mu.Unlock()
	if s == nil || s.transmit == nil {
		return
	}
	if on && s.transmit.rn == nil {
		rn, err := dsp.NewRNNoise()
		if err != nil {
			e.modelRef().SetRNNoiseStatus(false, err.Error())
			return
		}
		s.transmit.rn = rn
		return
	}
	if !on && s.transmit.rn != nil {
		s.transmit.rn.Close()
		s.transmit.rn = nil
	}
}

// peerName is the live session's peer name, for the state report.
func (e *Engine) peerName() string {
	e.mu.Lock()
	s, r := e.sender, e.receiver
	e.mu.Unlock()
	if s != nil && s.ctrl != nil {
		return s.ctrl.Peer()
	}
	if r != nil && r.ctrl != nil {
		return r.ctrl.Peer()
	}
	return ""
}

// newMonitor makes a monitor on the default output device, or reports why not.
//
// It is a method so the error reaches the model the same way every other audio
// failure does, and it returns nil rather than a broken monitor: the main path
// must not depend on the monitor existing.
func (e *Engine) newMonitor(volume float64) *playback.Monitor {
	sink, err := playback.NewVirtualMicSink("", 2)
	if err != nil {
		if m := e.modelRef(); m != nil {
			m.SetError(err.Error())
		}
		return nil
	}
	return playback.NewMonitor(sink, volume, func(err error) {
		if m := e.modelRef(); m != nil {
			m.SetError(err.Error())
		}
	})
}
