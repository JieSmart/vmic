// Package ui is VMic's Liquid Glass interface: the tray card, the main
// window with its three pages, and the two dialogs that interrupt.
//
// It is MyGo 1.0 native UI, so a view runs once and everything that changes
// is a signal property or a binding. Nothing here touches audio, WebRTC or
// the virtual sound card directly: those sit behind [Backend], which the app
// wires to the real thing and a test to a stub. That keeps every view
// testable with ui.NewTester, on any machine, with no microphone.
package ui

import (
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/egoist/mygo/ui"

	"github.com/jiesmart/vmic/internal/config"
	"github.com/jiesmart/vmic/internal/i18n/locales"
)

// Connection states, held as strings so the signal is comparable.
const (
	ConnIdle       = "idle"
	ConnConnecting = "connecting"
	ConnConnected  = "connected"
	ConnReconnect  = "reconnecting"
	ConnTakeover   = "pending_takeover"
)

// Page indexes of the main window's segmented control.
const (
	PageSender = iota
	PageReceiver
	PageSettings
)

// Modes of the sender's connection segmented control.
const (
	ModeLAN = iota
	ModeRelay
	ModeOffline
)

// InputDevice is one microphone the sender can capture.
type InputDevice struct {
	ID        string
	Name      string
	IsDefault bool
}

// DriverStatus is the virtual sound card's state as the receiver shows it.
type DriverStatus struct {
	Installed      bool
	DriverName     string
	SampleRateHz   float64
	CanAutoInstall bool
	// Problem explains why it is not ready, in the user's language when the
	// backend knows: a missing driver, a failed load, a refused permission.
	Problem string
}

// DiscoveredPeer is a receiver found on the local network.
type DiscoveredPeer struct {
	Key  string // stable key for ui.For
	Name string
	Addr string
}

// TakeoverPrompt is a sender asking to replace the connected one.
type TakeoverPrompt struct {
	RequestID  string
	SenderName string
	Source     string
}

// ConnectRequest is what the sender's Connect button submits.
type ConnectRequest struct {
	Mode    int
	Address string // LAN or manual address
	Room    string
	Pin     string
	// OfferCode carries the offline answer the user pasted back.
	OfferCode string
}

// Backend is everything the interface asks the rest of the app to do. The
// app implements it with the audio engine, the transport and the session
// controller; a test implements the parts it exercises.
//
// Calls arrive on the main thread, from handlers. Long work (installing a
// driver, gathering ICE) must not block: the implementation reports back
// through the model's setters, which are safe from any goroutine.
type Backend interface {
	// RefreshDevices lists capture devices for the sender's picker.
	RefreshDevices() ([]InputDevice, error)
	// RNNoiseStatus reports whether noise suppression can run, and why not.
	RNNoiseStatus() (available bool, reason string)

	// Connect starts the session the request describes, as sender.
	Connect(req ConnectRequest) error
	// Disconnect ends the current session at the user's request, so no
	// reconnect is attempted.
	Disconnect() error
	// AnswerTakeover approves or denies a pending takeover.
	AnswerTakeover(requestID string, approved bool)

	SetMuted(muted bool)
	SetGain(gain float64) // 1.0 is 100%
	SetRNNoise(on bool)
	SetVAD(on bool)
	SetMonitor(on bool, volume float64) // volume 0..1
	SetAutoSwitchMic(on bool)

	// Driver management for the receiver's virtual sound card.
	RefreshDriver() (DriverStatus, error)
	InstallDriver() error
	OpenDriverDownloadPage() error
	InstallDriverFromFile() error

	// Offline connection codes.
	CreateOfferCode() (code string, err error)
	AcceptOfferCode(code string) (answer string, err error)

	// NotifyTakeover asks the OS to show a notification about a new sender.
	NotifyTakeover(prompt TakeoverPrompt)
}

// Model is the window's state. It is made once, before the window opens, and
// its signals outlive any single view.
type Model struct {
	backend Backend
	store   *config.Store

	// Layout and identity.
	page     *ui.Signal[int]
	role     *ui.Signal[string]
	theme    *ui.Signal[string]
	locale   *ui.Signal[string]
	pageOpen *ui.Signal[bool] // main window visible, for the tray toggle

	// Connection.
	conn           *ui.Signal[string]
	peerName       *ui.Signal[string]
	rttMS          *ui.Signal[int]
	lossPct        *ui.Signal[float64]
	bitrate        *ui.Signal[int]
	lastError      *ui.Signal[string]
	bannerIsNotice *ui.Signal[bool]

	// Sender controls.
	devices       *ui.Signal[[]InputDevice]
	deviceID      *ui.Signal[string]
	deviceName    *ui.Signal[string]
	gain          *ui.Signal[float64] // 0..200, percent
	rnnoise       *ui.Signal[bool]
	rnnoiseUsable *ui.Signal[bool]
	rnnoiseReason *ui.Signal[string]
	vad           *ui.Signal[bool]
	muted         *ui.Signal[bool]
	opusBitrate   *ui.Signal[int]
	opusDTX       *ui.Signal[bool]

	// Level meter, written by the throttled ticker only.
	levelPeak *ui.Signal[float64]
	levelDB   *ui.Signal[float64]

	// Receiver controls.
	driver          *ui.Signal[DriverStatus]
	room            *ui.Signal[string]
	pin             *ui.Signal[string]
	listenAddr      *ui.Signal[string]
	autoSwitchMic   *ui.Signal[bool]
	monitor         *ui.Signal[bool]
	monitorVolume   *ui.Signal[float64] // 0..100
	monitorWarnOpen *ui.Signal[bool]
	monitorAcked    *ui.Signal[bool]
	driverBusy      *ui.Signal[bool]

	// Sender connection form.
	mode       *ui.Signal[int]
	address    *ui.Signal[string]
	senderRoom *ui.Signal[string]
	lanPeers   *ui.Signal[[]DiscoveredPeer]
	offerCode  *ui.Signal[string]
	answer     *ui.Signal[string]

	// Takeover.
	takeover     *ui.Signal[*TakeoverPrompt]
	takeoverLeft *ui.Signal[int]
	takeoverOpen *ui.Signal[bool]

	// Settings.
	hotkey         *ui.Signal[ui.KeyShortcut]
	launchAtLogin  *ui.Signal[bool]
	startMinimized *ui.Signal[bool]
	autoReconnect  *ui.Signal[bool]
	relayURL       *ui.Signal[string]
	relayToken     *ui.Signal[string]
	stunServers    *ui.Signal[string]
	turnURL        *ui.Signal[string]
	turnUser       *ui.Signal[string]
	turnPass       *ui.Signal[string]
	copied         *ui.Signal[string] // what the last copy copied

	// Hotkey is called when the user records a new mute shortcut, so the app
	// can re-register it with the system. Nil in tests.
	OnHotkeyChanged func(acc string)
	// OnThemeChanged applies the appearance outside the window. Nil in tests.
	OnThemeChanged func(theme string)
	// OnLocaleChosen switches the app's language. Nil in tests.
	OnLocaleChosen func(tag string)
	// OnRaiseWindow shows and focuses the main window, which a takeover needs
	// because its dialog lives inside it. Nil in tests.
	OnRaiseWindow func()
	// OnQuit exits the application (wired from the tray card's Quit button).
	OnQuit func()
	// OnTrayStateChanged updates the system tray icon when connection or mute
	// state changes. Nil in tests.
	OnTrayStateChanged func(conn string, muted bool)
	// OnLaunchAtLoginChanged applies the launch-at-login toggle immediately.
	OnLaunchAtLoginChanged func(on bool)

	// Level writes from audio goroutines, coalesced for the 30fps ticker.
	level struct {
		peak atomic.Uint64 // float64 bits
		db   atomic.Uint64
	}
	levelTicking atomic.Bool

	// ctx is the main window context; trayCtx is the tray flyout context.
	// Keeping them separate prevents TrayView mounting from hijacking main-window posts.
	ctx     atomic.Pointer[ui.Context]
	trayCtx atomic.Pointer[ui.Context]

	persistMu   sync.Mutex
	persistLast ModelSettings
}

// ModelSettings is the subset of signals that mirrors config.json. It is a
// comparable value so a Watch can save only when something changed.
type ModelSettings struct {
	Role           string
	Theme          string
	Locale         string
	LaunchAtLogin  bool
	StartMinimized bool
	AutoReconnect  bool
	Hotkey         string
	DeviceID       string
	Gain           float64
	RNNoise        bool
	VAD            bool
	Mode           int
	Address        string
	SenderRoom     string
	Room           string
	Pin            string
	AutoSwitchMic  bool
	MonitorVolume  float64
	RelayURL       string
	RelayToken     string
	Stun           string
	TurnURL        string
	TurnUser       string
	TurnPass       string
}

// NewModel builds the model from saved settings and the backend.
func NewModel(store *config.Store, b Backend) *Model {
	cfg := store.Snapshot()
	startPage := PageReceiver
	if cfg.Role == config.RoleSender {
		startPage = PageSender
	}
	senderRoom := cfg.Sender.LastRoom
	if senderRoom == "" {
		senderRoom = cfg.Receiver.Room
	}
	m := &Model{
		backend: b,
		store:   store,

		page:     ui.NewSignal(startPage),
		role:     ui.NewSignal(cfg.Role),
		theme:    ui.NewSignal(cfg.Theme),
		locale:   ui.NewSignal(cfg.Locale),
		pageOpen: ui.NewSignal(true),

		conn:           ui.NewSignal(ConnIdle),
		peerName:       ui.NewSignal(""),
		rttMS:          ui.NewSignal(0),
		lossPct:        ui.NewSignal(0.0),
		bitrate:        ui.NewSignal(0),
		lastError:      ui.NewSignal(""),
		bannerIsNotice: ui.NewSignal(false),

		devices:       ui.NewSignalFunc([]InputDevice(nil), equalDevices),
		deviceID:      ui.NewSignal(cfg.Sender.InputDeviceID),
		gain:          ui.NewSignal(math.Round(cfg.Sender.InputGain * 100)),
		rnnoise:       ui.NewSignal(cfg.Sender.RNNoise),
		rnnoiseUsable: ui.NewSignal(true),
		rnnoiseReason: ui.NewSignal(""),
		vad:           ui.NewSignal(cfg.Sender.VAD),
		muted:         ui.NewSignal(false),
		opusBitrate:   ui.NewSignal(cfg.Sender.OpusBitrateBPS),
		opusDTX:       ui.NewSignal(cfg.Sender.OpusDTX),

		levelPeak: ui.NewSignal(0.0),
		levelDB:   ui.NewSignal(-60.0),

		driver:          ui.NewSignal(DriverStatus{}),
		room:            ui.NewSignal(cfg.Receiver.Room),
		pin:             ui.NewSignal(cfg.Receiver.Pin),
		listenAddr:      ui.NewSignal(""),
		autoSwitchMic:   ui.NewSignal(cfg.Receiver.AutoSwitchDefaultMic),
		monitor:         ui.NewSignal(false),
		monitorVolume:   ui.NewSignal(math.Round(cfg.Receiver.MonitorVolume * 100)),
		monitorWarnOpen: ui.NewSignal(false),
		monitorAcked:    ui.NewSignal(cfg.Receiver.MonitorWarningAcked),
		driverBusy:      ui.NewSignal(false),

		deviceName: ui.NewSignal(""),
		mode:       ui.NewSignal(modeIndex(cfg.Sender.LastTargetMode)),
		address:    ui.NewSignal(cfg.Sender.LastTargetAddr),
		senderRoom: ui.NewSignal(senderRoom),
		lanPeers:   ui.NewSignalFunc([]DiscoveredPeer(nil), equalPeers),
		offerCode:  ui.NewSignal(""),
		answer:     ui.NewSignal(""),

		takeover:     ui.NewSignal[*TakeoverPrompt](nil),
		takeoverLeft: ui.NewSignal(0),
		takeoverOpen: ui.NewSignal(false),

		hotkey:         ui.NewSignal(mustShortcut(cfg.GlobalMuteHotkey)),
		launchAtLogin:  ui.NewSignal(cfg.LaunchAtLogin),
		startMinimized: ui.NewSignal(cfg.StartMinimizedToTray),
		autoReconnect:  ui.NewSignal(cfg.AutoReconnect),
		relayURL:       ui.NewSignal(cfg.Network.RelayURL),
		relayToken:     ui.NewSignal(cfg.Network.RelayToken),
		stunServers:    ui.NewSignal(strings.Join(cfg.Network.CustomSTUNURLs, ", ")),
		turnURL:        ui.NewSignal(cfg.Network.CustomTURNURL),
		turnUser:       ui.NewSignal(cfg.Network.CustomTURNUser),
		turnPass:       ui.NewSignal(cfg.Network.CustomTURNPass),
		copied:         ui.NewSignal(""),
	}
	m.level.db.Store(math.Float64bits(-60.0))
	m.persistLast = m.settings()
	return m
}

func modeIndex(mode string) int {
	switch mode {
	case config.TargetRelay:
		return ModeRelay
	case config.TargetOffline:
		return ModeOffline
	default:
		return ModeLAN
	}
}

func modeName(i int) string {
	switch i {
	case ModeRelay:
		return config.TargetRelay
	case ModeOffline:
		return config.TargetOffline
	default:
		return config.TargetLAN
	}
}

func equalDevices(a, b []InputDevice) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func equalPeers(a, b []DiscoveredPeer) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (m *Model) settings() ModelSettings {
	return ModelSettings{
		Role:           m.role.Peek(),
		Theme:          m.theme.Peek(),
		Locale:         m.locale.Peek(),
		LaunchAtLogin:  m.launchAtLogin.Peek(),
		StartMinimized: m.startMinimized.Peek(),
		AutoReconnect:  m.autoReconnect.Peek(),
		Hotkey:         m.hotkey.Peek().Accelerator(),
		DeviceID:       m.deviceID.Peek(),
		Gain:           m.gain.Peek(),
		RNNoise:        m.rnnoise.Peek(),
		VAD:            m.vad.Peek(),
		Mode:           m.mode.Peek(),
		Address:        m.address.Peek(),
		SenderRoom:     m.senderRoom.Peek(),
		Room:           m.room.Peek(),
		Pin:            m.pin.Peek(),
		AutoSwitchMic:  m.autoSwitchMic.Peek(),
		MonitorVolume:  m.monitorVolume.Peek(),
		RelayURL:       m.relayURL.Peek(),
		RelayToken:     m.relayToken.Peek(),
		Stun:           m.stunServers.Peek(),
		TurnURL:        m.turnURL.Peek(),
		TurnUser:       m.turnUser.Peek(),
		TurnPass:       m.turnPass.Peek(),
	}
}

// persist writes the form back to config.json, but only the fields that
// changed: the UI's gain is a percentage and the file holds a ratio, and a
// round trip through each would otherwise rewrite the file on every frame.
func (m *Model) persist() {
	if m.store == nil {
		return
	}
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	now := m.settings()
	if now == m.persistLast {
		return
	}
	m.persistLast = now
	err := m.store.Update(func(c *config.Config) {
		c.Configured = true
		c.Role = now.Role
		c.Theme = now.Theme
		c.Locale = now.Locale
		c.LaunchAtLogin = now.LaunchAtLogin
		c.StartMinimizedToTray = now.StartMinimized
		c.AutoReconnect = now.AutoReconnect
		if now.Hotkey != "" {
			c.GlobalMuteHotkey = now.Hotkey
		}
		c.Sender.InputDeviceID = now.DeviceID
		c.Sender.InputGain = clamp(now.Gain/100, 0, 2)
		c.Sender.RNNoise = now.RNNoise
		c.Sender.VAD = now.VAD
		c.Sender.LastTargetMode = modeName(now.Mode)
		c.Sender.LastTargetAddr = now.Address
		c.Sender.LastRoom = now.SenderRoom
		c.Receiver.Room = now.Room
		c.Receiver.Pin = now.Pin
		c.Receiver.AutoSwitchDefaultMic = now.AutoSwitchMic
		c.Receiver.MonitorVolume = clamp(now.MonitorVolume/100, 0, 1)
		c.Network.RelayURL = now.RelayURL
		c.Network.RelayToken = now.RelayToken
		c.Network.CustomSTUNURLs = splitList(now.Stun)
		c.Network.CustomTURNURL = now.TurnURL
		c.Network.CustomTURNUser = now.TurnUser
		c.Network.CustomTURNPass = now.TurnPass
	})
	if err != nil {
		m.lastError.Set(err.Error())
	}
}

func splitList(s string) []string {
	out := make([]string, 0, 2)
	for _, part := range strings.Split(s, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func clamp(v, lo, hi float64) float64 {
	return math.Min(math.Max(v, lo), hi)
}

// ---------------------------------------------------------------------------
// Setters the backend calls. They are safe from any goroutine: work off the
// main thread goes through the window's Post, which the model keeps once the
// first view has run.

// post runs fn on the main thread, or directly when the model has no window
// yet (a test may set state before the tester mounts the view).
func (m *Model) post(fn func()) {
	if c := m.ctx.Load(); c != nil {
		c.Post(fn)
		return
	}
	if c := m.trayCtx.Load(); c != nil {
		c.Post(fn)
		return
	}
	fn()
}

func (m *Model) notifyTrayState() {
	if m.OnTrayStateChanged != nil {
		m.OnTrayStateChanged(m.conn.Peek(), m.muted.Peek())
	}
}

func (m *Model) SetConnected(peer string) {
	m.post(func() {
		m.conn.Set(ConnConnected)
		m.peerName.Set(peer)
		m.lastError.Set("")
		m.bannerIsNotice.Set(false)
		m.syncReceiverReady()
		m.notifyTrayState()
	})
}

func (m *Model) SetConnecting() {
	m.post(func() {
		m.conn.Set(ConnConnecting)
		m.notifyTrayState()
	})
}

func (m *Model) SetReconnecting() {
	m.post(func() {
		m.conn.Set(ConnReconnect)
		m.notifyTrayState()
	})
}

func (m *Model) SetIdle() {
	m.post(func() {
		m.conn.Set(ConnIdle)
		m.peerName.Set("")
		m.rttMS.Set(0)
		m.lossPct.Set(0)
		m.bitrate.Set(0)
		m.level.peak.Store(0)
		m.level.db.Store(math.Float64bits(-60.0))
		m.levelPeak.Set(0)
		m.levelDB.Set(-60)
		m.syncReceiverReady()
		m.notifyTrayState()
	})
}

// SetError shows an error message in the banner without changing the state.
func (m *Model) SetError(msg string) {
	m.post(func() {
		m.bannerIsNotice.Set(false)
		m.lastError.Set(msg)
	})
}

// SetNotice shows an informational banner, translating known session tokens.
func (m *Model) SetNotice(msg string) {
	m.post(func() {
		m.bannerIsNotice.Set(true)
		m.lastError.Set(localizeNotice(msg))
	})
}

func localizeNotice(msg string) string {
	switch msg {
	case "kicked":
		return locales.NoticeKicked()
	case "takeover_rejected", "takeover_timeout":
		return locales.TakeoverTimeout()
	case "takeover_busy":
		return locales.TakeoverBusy()
	case "reconnecting":
		return locales.NoticeReconnecting()
	default:
		return msg
	}
}

// SetStats is the 1Hz network summary.
func (m *Model) SetStats(rttMS int, lossPct float64, kbps int) {
	m.post(func() {
		m.rttMS.Set(rttMS)
		m.lossPct.Set(lossPct)
		m.bitrate.Set(kbps)
	})
}

// PostLevel is called by the audio pipeline, many times a second and from
// whatever goroutine. It only stores the values; the 30fps ticker moves them
// into signals.
func (m *Model) PostLevel(peak, db float64) {
	m.level.peak.Store(math.Float64bits(peak))
	m.level.db.Store(math.Float64bits(db))
}

// SetDevices replaces the sender's device list, and shows the saved
// device's name in the picker (or the default when it is gone).
func (m *Model) SetDevices(devs []InputDevice) {
	m.post(func() {
		m.devices.Set(devs)
		m.deviceName.Set(pickDeviceName(devs, m.deviceID.Peek()))
	})
}

// pickDeviceName finds the name of id, falling back to the default device.
func pickDeviceName(devs []InputDevice, id string) string {
	for _, d := range devs {
		if d.ID == id {
			return d.Name
		}
	}
	for _, d := range devs {
		if d.IsDefault {
			return d.Name
		}
	}
	if len(devs) > 0 {
		return devs[0].Name
	}
	return ""
}

// SetRNNoiseStatus greys the switch out when the library cannot load.
func (m *Model) SetRNNoiseStatus(available bool, reason string) {
	m.post(func() {
		m.rnnoiseUsable.Set(available)
		m.rnnoiseReason.Set(reason)
		if !available {
			m.rnnoise.Set(false)
		}
	})
}

// SetDriver updates the virtual sound card card.
func (m *Model) SetDriver(st DriverStatus) {
	m.post(func() {
		m.driver.Set(st)
		m.syncReceiverReady()
	})
}

// SetDriverBusy marks the install button as working.
func (m *Model) SetDriverBusy(busy bool) {
	m.post(func() { m.driverBusy.Set(busy) })
}

// SetListenAddr shows where the receiver listens.
func (m *Model) SetListenAddr(addr string) {
	m.post(func() { m.listenAddr.Set(addr) })
}

// SetLANPeers replaces the discovered receivers.
func (m *Model) SetLANPeers(peers []DiscoveredPeer) {
	m.post(func() { m.lanPeers.Set(peers) })
}

// SetAnswer shows the code the receiver must send back.
func (m *Model) SetAnswer(code string) {
	m.post(func() { m.answer.Set(code) })
}

// BeginTakeover raises the takeover dialog and its notification.
//
// A takeover is the one moment the user has to act within fifteen seconds, so
// when the main window is hidden in the menu bar it must come back: a dialog
// inside a hidden window is a dialog nobody sees. OnRaiseWindow is the hook the
// app fills in to show and focus it.
func (m *Model) BeginTakeover(p TakeoverPrompt) {
	m.post(func() {
		m.takeover.Set(&p)
		m.takeoverLeft.Set(TakeoverSeconds)
		m.takeoverOpen.Set(true)
		m.conn.Set(ConnTakeover)
	})
	if m.OnRaiseWindow != nil {
		m.OnRaiseWindow()
	}
	if m.backend != nil {
		m.backend.NotifyTakeover(p)
	}
}

// EndTakeover closes the dialog, whatever the answer.
func (m *Model) EndTakeover() {
	m.post(func() {
		m.takeover.Set(nil)
		m.takeoverOpen.Set(false)
		m.takeoverLeft.Set(0)
		if m.conn.Peek() == ConnTakeover {
			m.conn.Set(ConnConnected)
		}
	})
}

// TakeoverSeconds is the countdown a takeover request starts with.
const TakeoverSeconds = 15

// syncReceiverReady disables the monitor switch while nothing plays.
func (m *Model) syncReceiverReady() {
	listening := m.conn.Peek() == ConnConnected || m.conn.Peek() == ConnReconnect
	if !listening && m.monitor.Peek() {
		m.monitor.Set(false)
		if m.backend != nil {
			m.backend.SetMonitor(false, m.monitorVolume.Peek()/100)
		}
	}
}

// ---------------------------------------------------------------------------
// Actions. Handlers call these; tests call them directly to skip the clicks.

// onPageChosen follows the segmented control: choosing a page of a role
// makes that role active, and stops a session of the other one.
func (m *Model) onPageChosen() {
	switch m.page.Peek() {
	case PageSender:
		m.setRole(config.RoleSender)
	case PageReceiver:
		m.setRole(config.RoleReceiver)
	}
	m.persist()
}

// SelectPage switches the main window's page.
func (m *Model) SelectPage(p int) {
	m.page.Set(p)
	if (p == PageSender && m.role.Peek() != config.RoleSender) ||
		(p == PageReceiver && m.role.Peek() != config.RoleReceiver) {
		if p == PageSender {
			m.setRole(config.RoleSender)
		} else {
			m.setRole(config.RoleReceiver)
		}
	}
}

func (m *Model) setRole(role string) {
	if m.role.Peek() == role {
		return
	}
	m.role.Set(role)
	if m.conn.Peek() != ConnIdle {
		if m.backend != nil {
			_ = m.backend.Disconnect()
		}
		m.SetIdle()
	}
	m.persist()
}

// ToggleMute flips the microphone.
func (m *Model) ToggleMute() {
	next := !m.muted.Peek()
	m.muted.Set(next)
	if m.backend != nil {
		m.backend.SetMuted(next)
	}
	m.notifyTrayState()
}

// RaiseWindow marks the main window open and invokes the window-raise hook.
func (m *Model) RaiseWindow() {
	m.pageOpen.Set(true)
	if m.OnRaiseWindow != nil {
		m.OnRaiseWindow()
	}
}

// Quit exits the app through the OnQuit hook.
func (m *Model) Quit() {
	if m.OnQuit != nil {
		m.OnQuit()
	}
}

// markConfigured records that the user has completed at least one setup or
// session action, so subsequent launches can start quietly in the menu bar.
func (m *Model) markConfigured() {
	if m.store == nil {
		return
	}
	if m.store.Snapshot().Configured {
		return
	}
	_ = m.store.Update(func(c *config.Config) { c.Configured = true })
}

// StartListening starts the receiver listening on LAN or Relay.
func (m *Model) StartListening() {
	m.setRole(config.RoleReceiver)
	m.persist()
	m.markConfigured()
	m.lastError.Set("")
	m.bannerIsNotice.Set(false)
	if m.backend == nil {
		return
	}
	mode := ModeLAN
	if strings.TrimSpace(m.relayURL.Peek()) != "" {
		mode = ModeRelay
	}
	req := ConnectRequest{
		Mode: mode,
		Room: strings.TrimSpace(m.room.Peek()),
		Pin:  strings.TrimSpace(m.pin.Peek()),
	}
	if err := m.backend.Connect(req); err != nil {
		m.lastError.Set(locales.ErrorConnect(err.Error()))
		m.conn.Set(ConnIdle)
		m.notifyTrayState()
		return
	}
	m.conn.Set(ConnConnecting)
	m.notifyTrayState()
}

// Connect submits the sender form (or starts listening when in receiver role).
func (m *Model) Connect() {
	if m.role.Peek() == config.RoleReceiver {
		m.StartListening()
		return
	}
	m.persist()
	m.markConfigured()
	m.lastError.Set("")
	m.bannerIsNotice.Set(false)
	if m.backend == nil {
		return
	}
	req := ConnectRequest{
		Mode:    m.mode.Peek(),
		Address: strings.TrimSpace(m.address.Peek()),
		Room:    strings.TrimSpace(m.senderRoom.Peek()),
		Pin:     strings.TrimSpace(m.pin.Peek()),
	}
	if req.Mode == ModeOffline {
		req.OfferCode = strings.TrimSpace(m.answer.Peek())
	}
	if req.Mode != ModeOffline && req.Address == "" && req.Mode == ModeLAN {
		m.lastError.Set(locales.SenderConnectHint())
		return
	}
	if err := m.backend.Connect(req); err != nil {
		m.lastError.Set(locales.ErrorConnect(err.Error()))
		m.conn.Set(ConnIdle)
		m.notifyTrayState()
		return
	}
	m.conn.Set(ConnConnecting)
	m.notifyTrayState()
}

// Disconnect ends the session at the user's request.
func (m *Model) Disconnect() {
	if m.backend != nil {
		if err := m.backend.Disconnect(); err != nil {
			m.lastError.Set(err.Error())
		}
	}
	m.SetIdle()
}

// SetMonitorEnabled turns monitoring on, after the first-time warning.
//
// The switch has already set its own signal when OnChange runs, so whether to
// ask is remembered separately from the switch's value: the prompt shows
// until the user has once confirmed they are wearing headphones.
func (m *Model) SetMonitorEnabled(on bool) {
	if on && !m.monitorAcked.Peek() {
		// Spec 02 §3.3: the first time, ask the user to put headphones on.
		// The switch already shows "on"; put it back until the dialog
		// answers, so the card never claims to monitor before it does.
		m.monitorWarnOpen.Set(true)
		m.monitor.Set(false)
		return
	}
	m.applyMonitor(on)
}

// ConfirmMonitor is the warning dialog's "I'm wearing headphones".
func (m *Model) ConfirmMonitor() {
	m.monitorWarnOpen.Set(false)
	m.applyMonitor(true)
	m.markMonitorWarningAcked()
}

// CancelMonitor is the warning dialog's cancel.
func (m *Model) CancelMonitor() {
	m.monitorWarnOpen.Set(false)
	m.monitor.Set(false)
	if m.backend != nil {
		m.backend.SetMonitor(false, m.monitorVolume.Peek()/100)
	}
}

func (m *Model) applyMonitor(on bool) {
	m.monitor.Set(on)
	if m.backend != nil {
		m.backend.SetMonitor(on, m.monitorVolume.Peek()/100)
	}
}

func (m *Model) markMonitorWarningAcked() {
	m.monitorAcked.Set(true)
	if m.store == nil {
		return
	}
	_ = m.store.Update(func(c *config.Config) { c.Receiver.MonitorWarningAcked = true })
}

func (m *Model) copyText(what, text string) {
	if text == "" {
		return
	}
	c := m.ctx.Load()
	if c == nil {
		c = m.trayCtx.Load()
	}
	if c != nil {
		c.WriteClipboard(text)
		c.After(2*timeSecond, func() {
			if m.copied.Peek() == what {
				m.copied.Set("")
			}
		})
	}
	m.copied.Set(what)
}

// NewPin rolls a fresh room PIN.
func (m *Model) NewPin() {
	pin := config.NewPin()
	m.pin.Set(pin)
	m.persist()
}

// RefreshDevices reloads the microphone list.
func (m *Model) RefreshDevices() {
	if m.backend == nil {
		return
	}
	devs, err := m.backend.RefreshDevices()
	if err != nil {
		m.lastError.Set(err.Error())
		return
	}
	m.SetDevices(devs)
}

// RefreshDriver re-reads the virtual sound card state.
func (m *Model) RefreshDriver() {
	if m.backend == nil {
		return
	}
	st, err := m.backend.RefreshDriver()
	if err != nil {
		m.lastError.Set(err.Error())
		return
	}
	m.SetDriver(st)
}

// InstallDriver installs the bundled macOS driver.
func (m *Model) InstallDriver() {
	if m.backend == nil {
		return
	}
	m.SetDriverBusy(true)
	go func() {
		err := m.backend.InstallDriver()
		m.SetDriverBusy(false)
		if err != nil {
			m.SetError(err.Error())
			return
		}
		m.markConfigured()
		m.RefreshDriver()
	}()
}

// ChooseDriverInstaller runs a user-picked installer (Windows).
func (m *Model) ChooseDriverInstaller() {
	if m.backend == nil {
		return
	}
	m.SetDriverBusy(true)
	go func() {
		err := m.backend.InstallDriverFromFile()
		m.SetDriverBusy(false)
		if err != nil {
			m.SetError(err.Error())
			return
		}
		m.markConfigured()
		m.RefreshDriver()
	}()
}

// OpenDriverDownloads opens the vendor's page.
func (m *Model) OpenDriverDownloads() {
	if m.backend == nil {
		return
	}
	if err := m.backend.OpenDriverDownloadPage(); err != nil {
		m.SetError(err.Error())
	}
}

// CreateOfflineOffer makes the sender's code for the offline path.
func (m *Model) CreateOfflineOffer() {
	if m.backend == nil {
		return
	}
	code, err := m.backend.CreateOfferCode()
	if err != nil {
		m.SetError(locales.ErrorOfflineCode())
		return
	}
	m.offerCode.Set(code)
}

// AcceptOfflineOffer reads the sender's code and shows the answer.
func (m *Model) AcceptOfflineOffer() {
	if m.backend == nil {
		return
	}
	answer, err := m.backend.AcceptOfferCode(strings.TrimSpace(m.offerCode.Peek()))
	if err != nil {
		m.SetError(locales.ErrorOfflineCode())
		return
	}
	m.SetAnswer(answer)
}

// SetTheme applies and remembers an appearance.
func (m *Model) SetTheme(theme string) {
	m.theme.Set(theme)
	if m.OnThemeChanged != nil {
		m.OnThemeChanged(theme)
	}
	m.persist()
}

// SetLocale switches the interface language.
func (m *Model) SetLocale(tag string) {
	m.locale.Set(tag)
	if m.OnLocaleChosen != nil {
		m.OnLocaleChosen(tag)
	}
	m.persist()
}

// MonitorOn reports whether the local monitor is switched on, and at what
// volume (0..1), which the app reads when it starts a session.
func (m *Model) MonitorOn() (bool, float64) {
	return m.monitor.Peek(), m.monitorVolume.Peek() / 100
}

// HotkeyAccelerator is the mute shortcut as mygo.GlobalShortcut takes it.
func (m *Model) HotkeyAccelerator() string {
	return m.hotkey.Peek().Accelerator()
}

// ClearHotkey removes the global shortcut.
func (m *Model) ClearHotkey() {
	m.hotkey.Set(ui.KeyShortcut{})
	if m.OnHotkeyChanged != nil {
		m.OnHotkeyChanged("")
	}
	m.persist()
}

// SetHotkey stores a shortcut the recorder captured, so the app can
// re-register it with the system.
func (m *Model) SetHotkey(k ui.KeyShortcut) {
	if k == m.hotkey.Peek() {
		return
	}
	m.hotkey.Set(k)
	if m.OnHotkeyChanged != nil {
		m.OnHotkeyChanged(k.Accelerator())
	}
	m.persist()
}

// mustShortcut parses a saved accelerator, which the recorder writes. A file
// naming keys this build cannot parse falls back to the default rather than
// leaving the user with no shortcut at all.
func mustShortcut(acc string) ui.KeyShortcut {
	k, err := ui.ParseKeyShortcut(acc)
	if err != nil {
		k, err = ui.ParseKeyShortcut(config.DefaultHotkey)
		if err != nil {
			return ui.KeyShortcut{}
		}
	}
	return k
}

// AnswerTakeover sends the user's takeover decision.
func (m *Model) AnswerTakeover(approved bool) {
	p := m.takeover.Peek()
	if p == nil {
		return
	}
	if m.backend != nil {
		m.backend.AnswerTakeover(p.RequestID, approved)
	}
	m.EndTakeover()
}

// stateLabel is the human text of a connection state.
func stateLabel(state string) string {
	switch state {
	case ConnConnecting:
		return locales.StateConnecting()
	case ConnConnected:
		return locales.StateConnected()
	case ConnReconnect:
		return locales.StateReconnecting()
	case ConnTakeover:
		return locales.StatePendingTakeover()
	default:
		return locales.StateIdle()
	}
}

// roleLabel is "Sender" or "Receiver".
func roleLabel(role string) string {
	if role == config.RoleSender {
		return locales.RoleSender()
	}
	return locales.RoleReceiver()
}

// formatLevel is the tray's one-line network summary.
func formatLevel(rtt int, loss float64) string {
	return fmt.Sprintf("%dms · %.1f%%", rtt, loss)
}

// formatTelemetry includes bitrate alongside latency and packet loss.
func formatTelemetry(rtt int, loss float64, kbps int) string {
	if kbps > 0 {
		return fmt.Sprintf("%d ms · %.1f%% · %d kbps", rtt, loss, kbps)
	}
	return fmt.Sprintf("%d ms · %.1f%%", rtt, loss)
}

// formatDB renders a peak level in dBFS for the meter readout.
func formatDB(db float64) string {
	if db <= -59.5 {
		return "-∞ dB"
	}
	return fmt.Sprintf("%.1f dB", db)
}

// formatPin spaces a 6-digit PIN into two readable groups ("839 412").
func formatPin(pin string) string {
	if len(pin) == 6 {
		return pin[:3] + " " + pin[3:]
	}
	return pin
}

// formatShortcutGlyph renders a macOS-friendly compact shortcut hint.
func formatShortcutGlyph(acc string) string {
	if acc == "" {
		return ""
	}
	r := strings.NewReplacer(
		"CmdOrCtrl+", "⌘",
		"Super+", "⌘",
		"Meta+", "⌘",
		"Cmd+", "⌘",
		"Ctrl+", "⌃",
		"Shift+", "⇧",
		"Alt+", "⌥",
		"Option+", "⌥",
	)
	return r.Replace(acc)
}
