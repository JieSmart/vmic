// Package app wires VMic's interface to the rest of the program: the audio
// engine, the virtual sound card, the transport and the session state
// machine.
//
// It owns the process's runtime objects (windows, tray) and satisfies
// ui.Backend, so internal/ui stays testable without a microphone. Phases
// build out the engine: today the driver and audio links report themselves
// unavailable rather than pretending, and the connection paths return the
// error that explains what is missing.
package app

import (
	"errors"
	"fmt"
	"log"
	"sync"

	"github.com/egoist/mygo"

	"github.com/jiesmart/vmic/internal/audio/dsp"
	"github.com/jiesmart/vmic/internal/audio/playback"
	"github.com/jiesmart/vmic/internal/config"
	"github.com/jiesmart/vmic/internal/session"
	"github.com/jiesmart/vmic/internal/transport/discovery"
	"github.com/jiesmart/vmic/internal/transport/webrtc"
	"github.com/jiesmart/vmic/internal/ui"
)

// ErrNotImplemented marks a path whose subsystem a later phase supplies.
// It is a plain error rather than a silent success so the UI says so.
var ErrNotImplemented = errors.New("this part of VMic is not built yet")

// Engine is the process's long-lived state and the ui.Backend for the
// window. It is made before App.Run and started inside WhenReady.
type Engine struct {
	store *config.Store

	mu    sync.Mutex
	model *ui.Model
	tray  *mygo.Tray
	card  *mygo.Window

	// The live sessions, at most one of each.
	sender   *sender
	receiver *receiver
	// lan is the receiver's own signaling endpoint, while a receiver runs.
	lan *lanReceiver
	// lastLANCert and lastLANAddr are the pinned certificate of a receiver
	// found on the network, so a sender trusts it without a CA.
	lastLANCert []byte
	lastLANAddr string
	// browser watches the LAN for receivers while the sender page is open.
	browser *discovery.Browser
	// offlinePeer is the peer an offline code is negotiated on, and
	// offlineCtrl the session that drives it once answered.
	offlinePeer *webrtc.Peer
	offlineCtrl *session.Controller

	hotkeyOff func()
	started   bool
	shutdown  bool
}

// NewEngine makes the engine on a loaded settings store.
func NewEngine(store *config.Store) *Engine {
	return &Engine{store: store}
}

// OpenStore loads the settings from the app's user data directory.
func OpenStore() (*config.Store, error) {
	dir, err := mygo.App.Path(mygo.PathUserData)
	if err != nil {
		return nil, fmt.Errorf("locate user data: %w", err)
	}
	return config.Open(dir)
}

// AttachModel gives the engine the window's model, which it reports to.
func (e *Engine) AttachModel(m *ui.Model) {
	e.mu.Lock()
	e.model = m
	e.mu.Unlock()
}

// AttachTray records the menu bar icon so its state can follow the model.
func (e *Engine) AttachTray(t *mygo.Tray) {
	e.mu.Lock()
	e.tray = t
	e.mu.Unlock()
}

// AttachTrayCard records the tray card window.
func (e *Engine) AttachTrayCard(w *mygo.Window) {
	e.mu.Lock()
	e.card = w
	e.mu.Unlock()
}

func (e *Engine) modelRef() *ui.Model {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.model
}

// Start brings up what the app needs at launch: the audio libraries, the
// device list, the network summaries, and the virtual sound card's state.
func (e *Engine) Start() {
	e.mu.Lock()
	if e.started || e.shutdown {
		e.mu.Unlock()
		return
	}
	e.started = true
	m := e.model
	e.mu.Unlock()

	if m == nil {
		log.Print("vmic: engine started without a model")
		return
	}

	// The native libraries load from the app's resources; tell the audio
	// packages where that is before anything asks for a codec.
	if dir, err := mygo.App.Path(mygo.PathResources); err == nil {
		dsp.SetResourceRoot(dir)
	} else {
		log.Printf("vmic: locate resources: %v", err)
	}

	// A crashed run may have left the system microphone switched to the
	// virtual one. Recover it before anything else claims the device.
	if err := e.recoverDefaultInput(); err != nil {
		log.Printf("vmic: recover the default microphone: %v", err)
	}

	c := e.store.Snapshot()
	// Enabling launch at login is a user's choice that this machine may refuse
	// (an ad-hoc-signed development build has no login-item entitlement). Only
	// an explicit request failing is worth telling the user about; the default
	// of "off" needs no call at all.
	if c.LaunchAtLogin {
		if err := applyLaunchAtLogin(true); err != nil {
			log.Printf("vmic: %v", err)
			m.SetError(err.Error())
		}
	}

	m.RefreshDevices()
	m.SetRNNoiseStatus(dsp.Available())
	m.RefreshDriver()
	e.watchLANPeers()
}

// Shutdown releases the devices, active sessions, discovery browser, and
// restores the microphone. It runs from App.OnWillQuit.
func (e *Engine) Shutdown() {
	e.mu.Lock()
	if e.shutdown {
		e.mu.Unlock()
		return
	}
	e.shutdown = true
	off := e.hotkeyOff
	m := e.model
	tray := e.tray
	offlineCtrl := e.offlineCtrl
	offlinePeer := e.offlinePeer
	e.offlineCtrl = nil
	e.offlinePeer = nil
	e.mu.Unlock()

	if off != nil {
		off()
	}
	_ = e.Disconnect()
	e.stopWatchingLANPeers()
	if offlineCtrl != nil {
		offlineCtrl.Shutdown()
	}
	if offlinePeer != nil {
		_ = offlinePeer.Close()
	}
	if m != nil {
		if err := e.restoreDefaultInput(); err != nil {
			log.Printf("vmic: restore the default microphone: %v", err)
		}
	}
	if tray != nil {
		tray.Destroy()
	}
}

// ToggleTrayCard shows or hides the tray card, as the icon's click does.
func (e *Engine) ToggleTrayCard() {
	e.mu.Lock()
	card := e.card
	e.mu.Unlock()
	if card == nil {
		return
	}
	if card.IsVisible() {
		card.Hide()
		return
	}
	card.Show()
	card.Focus()
}

// HideTrayCard dismisses the tray popover if it is currently visible.
func (e *Engine) HideTrayCard() {
	e.mu.Lock()
	card := e.card
	e.mu.Unlock()
	if card != nil && card.IsVisible() {
		card.Hide()
	}
}

// UpdateTrayIcon switches the menu bar template icon across the three states
// defined in Spec 05 §4.1 (idle, connected/active, muted).
func (e *Engine) UpdateTrayIcon(conn string, muted bool) {
	e.mu.Lock()
	tray := e.tray
	e.mu.Unlock()
	if tray == nil {
		return
	}
	st := TrayIdle
	switch {
	case muted:
		st = TrayMuted
	case conn != ui.ConnIdle:
		st = TrayConnected
	}
	if err := tray.SetIconSize(trayIconForState(st), true, 18, 18); err != nil {
		log.Printf("vmic: update tray icon: %v", err)
	}
}

// SetLaunchAtLogin applies the user's launch-at-login choice immediately.
func (e *Engine) SetLaunchAtLogin(on bool) {
	if err := applyLaunchAtLogin(on); err != nil {
		log.Printf("vmic: %v", err)
		if m := e.modelRef(); m != nil {
			m.SetError(err.Error())
		}
	}
}

// TrayIcon is the menu bar icon: a template PNG, so macOS tints it to the
// menu bar's contrast.
func (e *Engine) TrayIcon() []byte {
	return trayIconPNG()
}

// RegisterMuteHotkey binds the global mute shortcut, replacing any previous
// binding. An empty accelerator only unbinds.
func (e *Engine) RegisterMuteHotkey(acc string, fn func()) {
	e.mu.Lock()
	off := e.hotkeyOff
	e.hotkeyOff = nil
	e.mu.Unlock()
	if off != nil {
		off()
	}
	if acc == "" {
		return
	}
	off = GlobalShortcutOff(acc, fn)
	e.mu.Lock()
	e.hotkeyOff = off
	e.mu.Unlock()
}

// GlobalShortcutOff registers a global shortcut and returns a function that
// unbinds it, or nil when the system refused it (another app owns the keys).
func GlobalShortcutOff(acc string, fn func()) func() {
	if err := mygo.GlobalShortcut.Register(acc, fn); err != nil {
		log.Printf("vmic: global shortcut %s: %v", acc, err)
		return nil
	}
	return func() { mygo.GlobalShortcut.Unregister(acc) }
}

// ---------------------------------------------------------------------------
// ui.Backend: the parts that exist today. Each phase fills in more.

// RefreshDevices lists the microphones on this machine.
func (e *Engine) RefreshDevices() ([]ui.InputDevice, error) {
	return listInputDevices()
}

// RNNoiseStatus reports whether noise suppression can run, and why not.
func (e *Engine) RNNoiseStatus() (bool, string) {
	return dsp.Available()
}

// Connect starts a session as whichever role is active.
//
// A sender opens the microphone and its session; a receiver opens the virtual
// sound card and its session, and, for a LAN connection, hosts the authority the
// sender talks to.
func (e *Engine) Connect(req ui.ConnectRequest) error {
	cfg := e.store.Snapshot()
	model := e.modelRef()
	if model == nil {
		return errors.New("vmic: not ready")
	}

	if cfg.Role == config.RoleSender {
		if req.Mode == ui.ModeOffline {
			// An offline sender already made its peer when it created the code;
			// connecting means applying the answer it was pasted.
			if req.OfferCode == "" {
				return errors.New("vmic: paste the receiver's answer code first")
			}
			return e.FinishOffline(req.OfferCode)
		}
		return e.StartSender(req, roomFor(cfg, req), pinFor(cfg, req), cfg.Sender.InputDeviceID)
	}

	// A receiver: bring up its own endpoint first, so a LAN sender has somewhere
	// to connect, then its session.
	lan, err := e.startLANReceiver(cfg.Receiver.Room)
	if err != nil {
		return err
	}

	// The receiver's own client connects to its own endpoint on the LAN path;
	// the relay path connects outward instead.
	if req.Mode == ui.ModeLAN || req.Mode == ui.ModeRelay {
		e.mu.Lock()
		e.lan = lan
		e.mu.Unlock()
		if req.Mode == ui.ModeLAN {
			req.Address = lan.LANEndpoint()
		}
	}
	if err := e.StartReceiver(req, cfg.Receiver.Room, cfg.Receiver.Pin); err != nil {
		lan.Close()
		e.mu.Lock()
		e.lan = nil
		e.mu.Unlock()
		return err
	}
	model.SetListenAddr(lan.addr)
	return nil
}

// roomFor is the room the request names, or the receiver's from settings.
func roomFor(cfg config.Config, req ui.ConnectRequest) string {
	if req.Room != "" {
		return req.Room
	}
	if cfg.Role == config.RoleReceiver {
		return cfg.Receiver.Room
	}
	return cfg.Sender.LastRoom
}

// pinFor is the PIN the request carries, or the receiver's from settings.
func pinFor(cfg config.Config, req ui.ConnectRequest) string {
	if req.Pin != "" {
		return req.Pin
	}
	return cfg.Receiver.Pin
}

// Disconnect ends whichever session is running.
func (e *Engine) Disconnect() error {
	e.mu.Lock()
	hasSender, hasReceiver, lan := e.sender != nil, e.receiver != nil, e.lan
	e.mu.Unlock()

	e.stopSender()
	e.stopReceiver()
	if lan != nil {
		lan.Close()
		e.mu.Lock()
		e.lan = nil
		e.mu.Unlock()
	}
	if !hasSender && !hasReceiver {
		return nil
	}
	if m := e.modelRef(); m != nil {
		m.SetListenAddr("")
	}
	return nil
}

// AnswerTakeover forwards the user's decision to the running session.
func (e *Engine) AnswerTakeover(requestID string, approved bool) {
	e.mu.Lock()
	r := e.receiver
	e.mu.Unlock()
	if r != nil && r.ctrl != nil {
		if err := r.ctrl.AnswerTakeover(requestID, approved); err != nil {
			log.Printf("vmic: answer the takeover: %v", err)
		}
	}
}

// SetMuted changes the microphone's mute state.
func (e *Engine) SetMuted(muted bool) { e.muteCapture(muted) }

// SetGain sets input gain, 1.0 for 100%.
func (e *Engine) SetGain(gain float64) { e.setCaptureGain(gain) }

// SetRNNoise turns noise suppression on or off.
func (e *Engine) SetRNNoise(on bool) { e.setRNNoiseEnabled(on) }

// SetVAD turns the voice-activity gate on or off.
func (e *Engine) SetVAD(on bool) { e.setCaptureGate(on) }

// SetMonitor turns the local monitor on or off, and sets its volume.
func (e *Engine) SetMonitor(on bool, volume float64) {
	e.mu.Lock()
	r := e.receiver
	e.mu.Unlock()
	if r == nil {
		return
	}
	if !on {
		if r.ctrl != nil {
			r.ctrl.SetMonitor(nil)
		}
		if r.monitor != nil {
			_ = r.monitor.Close()
			e.mu.Lock()
			r.monitor = nil
			e.mu.Unlock()
		}
		return
	}
	if r.monitor == nil {
		// The monitor writes to the default output, which on macOS is device 0.
		sink, err := playback.NewVirtualMicSink("", 2)
		if err != nil {
			if m := e.modelRef(); m != nil {
				m.SetError(err.Error())
			}
			return
		}
		monitor := playback.NewMonitor(sink, volume, func(err error) {
			if m := e.modelRef(); m != nil {
				m.SetError(err.Error())
			}
		})
		e.mu.Lock()
		r.monitor = monitor
		e.mu.Unlock()
		if r.ctrl != nil {
			r.ctrl.SetMonitor(monitor)
		}
	}
	r.monitor.SetVolume(volume)
}

// SetAutoSwitchMic remembers whether to take over the system microphone, which
// the session applies when it connects.
func (e *Engine) SetAutoSwitchMic(on bool) {}

// RefreshDriver reports the virtual sound card's state.
func (e *Engine) RefreshDriver() (ui.DriverStatus, error) {
	return detectDriver()
}

// InstallDriver installs the bundled macOS driver.
func (e *Engine) InstallDriver() error { return installDriver("") }

// OpenDriverDownloadPage opens the vendor's download page (Windows).
func (e *Engine) OpenDriverDownloadPage() error {
	return mygo.Shell.OpenExternal(driverDownloadURL)
}

// InstallDriverFromFile asks the user for an installer and runs it.
func (e *Engine) InstallDriverFromFile() error {
	path, err := pickDriverInstaller()
	if err != nil || path == "" {
		return err
	}
	return installDriver(path)
}

// CreateOfferCode makes an offline connection code.
func (e *Engine) CreateOfferCode() (string, error) { return e.createOfferCode() }

// AcceptOfferCode answers an offline connection code.
func (e *Engine) AcceptOfferCode(code string) (string, error) { return e.acceptOfferCode(code) }

// NotifyTakeover shows a system notification for a takeover request.
func (e *Engine) NotifyTakeover(p ui.TakeoverPrompt) {
	if !mygo.NotificationsSupported() {
		return
	}
	n := mygo.NewNotification(mygo.NotificationOptions{
		ID:    "takeover-" + p.RequestID,
		Title: "VMic",
		Body:  p.SenderName + " (" + p.Source + ")",
	})
	if err := n.Show(); err != nil {
		log.Printf("vmic: notification: %v", err)
	}
}
