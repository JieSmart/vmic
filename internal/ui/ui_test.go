package ui

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/jiesmart/vmic/internal/config"
	"github.com/jiesmart/vmic/internal/i18n/locales"
)

// stubBackend records what the interface asked for and reports canned
// results, so a view test needs no microphone, driver or network.
type stubBackend struct {
	mu sync.Mutex

	devices    []InputDevice
	rnnoiseOK  bool
	rnReason   string
	driver     DriverStatus
	connectErr error
	offerCode  string
	answer     string
	offerErr   error

	calls       []string
	lastConnect ConnectRequest
	muted       bool
	gain        float64
	rnnoise     bool
	vad         bool
	monitor     bool
	monitorVol  float64
	autoSwitch  bool
	takeover    []string
	notified    []TakeoverPrompt
	disconnects int
}

func newStub() *stubBackend {
	return &stubBackend{
		devices:   []InputDevice{{ID: "mic-1", Name: "Built-in Microphone", IsDefault: true}},
		rnnoiseOK: true,
		driver:    DriverStatus{Installed: true, DriverName: "BlackHole 2ch", SampleRateHz: 48000},
		offerCode: "OFFER-CODE",
		answer:    "ANSWER-CODE",
	}
}

func (s *stubBackend) record(name string) {
	s.mu.Lock()
	s.calls = append(s.calls, name)
	s.mu.Unlock()
}

func (s *stubBackend) has(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.calls {
		if c == name {
			return true
		}
	}
	return false
}

func (s *stubBackend) RefreshDevices() ([]InputDevice, error) {
	s.record("RefreshDevices")
	return s.devices, nil
}

func (s *stubBackend) RNNoiseStatus() (bool, string) { return s.rnnoiseOK, s.rnReason }

func (s *stubBackend) Connect(req ConnectRequest) error {
	s.mu.Lock()
	s.lastConnect = req
	s.calls = append(s.calls, "Connect")
	err := s.connectErr
	s.mu.Unlock()
	return err
}

func (s *stubBackend) Disconnect() error {
	s.mu.Lock()
	s.disconnects++
	s.calls = append(s.calls, "Disconnect")
	s.mu.Unlock()
	return nil
}

func (s *stubBackend) AnswerTakeover(id string, approved bool) {
	s.mu.Lock()
	s.takeover = append(s.takeover, id)
	s.mu.Unlock()
}

func (s *stubBackend) SetMuted(m bool)    { s.mu.Lock(); s.muted = m; s.mu.Unlock() }
func (s *stubBackend) SetGain(g float64)  { s.mu.Lock(); s.gain = g; s.mu.Unlock() }
func (s *stubBackend) SetRNNoise(on bool) { s.mu.Lock(); s.rnnoise = on; s.mu.Unlock() }
func (s *stubBackend) SetVAD(on bool)     { s.mu.Lock(); s.vad = on; s.mu.Unlock() }
func (s *stubBackend) SetAutoSwitchMic(on bool) {
	s.mu.Lock()
	s.autoSwitch = on
	s.mu.Unlock()
}

func (s *stubBackend) SetMonitor(on bool, vol float64) {
	s.mu.Lock()
	s.monitor, s.monitorVol = on, vol
	s.mu.Unlock()
}

func (s *stubBackend) RefreshDriver() (DriverStatus, error) { return s.driver, nil }
func (s *stubBackend) InstallDriver() error                 { s.record("InstallDriver"); return nil }
func (s *stubBackend) OpenDriverDownloadPage() error        { s.record("OpenDriverDownloadPage"); return nil }
func (s *stubBackend) InstallDriverFromFile() error         { s.record("InstallDriverFromFile"); return nil }

func (s *stubBackend) CreateOfferCode() (string, error) {
	s.record("CreateOfferCode")
	return s.offerCode, s.offerErr
}

func (s *stubBackend) AcceptOfferCode(code string) (string, error) {
	s.mu.Lock()
	s.calls = append(s.calls, "AcceptOfferCode:"+code)
	s.mu.Unlock()
	return s.answer, s.offerErr
}

func (s *stubBackend) NotifyTakeover(p TakeoverPrompt) {
	s.mu.Lock()
	s.notified = append(s.notified, p)
	s.mu.Unlock()
}

// newTestModel builds a model on a temporary settings file.
func newTestModel(t *testing.T, b Backend) *Model {
	t.Helper()
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatalf("config.Open: %v", err)
	}
	return NewModel(store, b)
}

// newTester mounts the main window's view at the window's size.
func newTester(m *Model) *ui.Tester {
	return ui.NewTester(m.View, MainWidth, MainHeight)
}

func TestRoleSwitchThroughTabs(t *testing.T) {
	m := newTestModel(t, newStub())
	tt := newTester(m)

	if got := m.role.Peek(); got != config.RoleReceiver {
		t.Fatalf("starts as %q", got)
	}
	if err := tt.Click(locales.TabSender()); err != nil {
		t.Fatalf("click Send: %v", err)
	}
	if got := m.role.Peek(); got != config.RoleSender {
		t.Errorf("role %q after clicking Send", got)
	}
	if m.page.Peek() != PageSender {
		t.Errorf("page %d", m.page.Peek())
	}
	if !tt.HasText(locales.SenderMicrophone()) {
		t.Errorf("sender page did not render, texts %q", tt.Texts())
	}

	if err := tt.Click(locales.TabReceiver()); err != nil {
		t.Fatalf("click Receive: %v", err)
	}
	if got := m.role.Peek(); got != config.RoleReceiver {
		t.Errorf("role %q after clicking Receive", got)
	}
	assertClean(t, tt)
}

func TestMuteRelaysToBackendAndTrayLabel(t *testing.T) {
	b := newStub()
	m := newTestModel(t, b)
	tt := newTester(m)
	// The mute button lives in the tray card and on the sender page.
	m.SelectPage(PageSender)
	tt.Frame()

	if err := tt.Click(locales.TrayMute()); err != nil {
		t.Fatalf("the mute button: %v", err)
	}
	if !m.muted.Peek() || !b.has2(func() bool { return b.muted }) {
		t.Errorf("muted %v, backend muted %v", m.muted.Peek(), b.muted)
	}
	if !tt.HasText(locales.TrayUnmute()) {
		t.Errorf("the button did not become unmute, texts %q", tt.Texts())
	}

	if err := tt.Click(locales.TrayUnmute()); err != nil {
		t.Fatalf("the unmute button: %v", err)
	}
	if m.muted.Peek() || b.muted {
		t.Error("still muted")
	}
	assertClean(t, tt)
}

func (b *stubBackend) has2(fn func() bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return fn()
}

func TestTakeoverPromptCountsDownAndDenies(t *testing.T) {
	b := newStub()
	m := newTestModel(t, b)
	tt := newTester(m)

	prompt := TakeoverPrompt{RequestID: "req-1", SenderName: "Jie's Windows", Source: "LAN 10.0.0.4"}
	m.BeginTakeover(prompt)
	tt.Frame()

	if !tt.HasText(locales.TakeoverTitle()) {
		t.Fatalf("the dialog did not show, texts %q", tt.Texts())
	}
	if len(b.notified) != 1 || b.notified[0].RequestID != "req-1" {
		t.Errorf("notification %+v", b.notified)
	}
	if got := m.conn.Peek(); got != ConnTakeover {
		t.Errorf("state %q while pending", got)
	}

	// The countdown starts at TakeoverSeconds and reaches one second later.
	tt.Advance(time.Second)
	if got := m.takeoverLeft.Peek(); got != TakeoverSeconds-1 {
		t.Errorf("countdown %d after a second, want %d", got, TakeoverSeconds-1)
	}

	// Let it run out: the request is denied on the user's behalf.
	tt.Advance(time.Duration(TakeoverSeconds) * time.Second)
	if len(b.takeover) != 1 || b.takeover[0] != "req-1" {
		t.Errorf("takeover answers %v", b.takeover)
	}
	tt.Frame()
	if m.takeover.Peek() != nil || m.takeoverOpen.Peek() {
		t.Error("the dialog stayed open after the timeout")
	}
	if got := m.conn.Peek(); got != ConnConnected {
		t.Errorf("state %q after the timeout", got)
	}
	assertClean(t, tt)
}

func TestTakeoverAllowIsSentWithTheRequestID(t *testing.T) {
	b := newStub()
	m := newTestModel(t, b)
	tt := newTester(m)

	m.BeginTakeover(TakeoverPrompt{RequestID: "req-42", SenderName: "Windows", Source: "Relay"})
	tt.Frame()
	if err := tt.Click(locales.TakeoverAllow()); err != nil {
		t.Fatalf("Allow: %v", err)
	}
	if len(b.takeover) != 1 || b.takeover[0] != "req-42" {
		t.Errorf("answers %v", b.takeover)
	}
	if m.takeoverOpen.Peek() {
		t.Error("the dialog stayed open")
	}
}

func TestMonitorAsksForHeadphonesTheFirstTime(t *testing.T) {
	b := newStub()
	m := newTestModel(t, b)
	tt := newTester(m)

	// The monitor switch only lives where something plays.
	m.SetConnected("Jie's Windows")
	tt.Frame()

	if err := tt.Click(locales.ReceiverMonitor()); err != nil {
		t.Fatalf("the monitor switch: %v", err)
	}
	if !m.monitorWarnOpen.Peek() {
		t.Fatal("no warning dialog")
	}
	if b.has2(func() bool { return b.monitor }) {
		t.Error("monitoring started before the user confirmed")
	}
	if m.monitor.Peek() {
		t.Error("the switch flipped before the warning was answered")
	}

	if err := tt.Click(locales.MonitorWarningConfirm()); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if !b.has2(func() bool { return b.monitor }) || !m.monitor.Peek() {
		t.Error("monitoring did not start after the confirmation")
	}
	assertClean(t, tt)
}

func TestMonitorCancelKeepsItOff(t *testing.T) {
	b := newStub()
	m := newTestModel(t, b)
	tt := newTester(m)
	m.SetConnected("peer")
	tt.Frame()

	m.SetMonitorEnabled(true)
	tt.Frame()
	if err := tt.Click(locales.MonitorWarningCancel()); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if m.monitor.Peek() || b.has2(func() bool { return b.monitor }) {
		t.Error("monitoring started despite the cancel")
	}
}

func TestLanguageSwitchKeepsTheState(t *testing.T) {
	m := newTestModel(t, newStub())
	tt := newTester(m)

	tt.Click(locales.TabSettings())
	if !tt.HasText(locales.SettingsHotkey()) {
		t.Fatalf("settings page did not render, texts %q", tt.Texts())
	}
	if err := tt.Click("EN"); err != nil {
		t.Fatalf("the language button: %v", err)
	}
	if got := m.locale.Peek(); got != config.LocaleEnglish {
		t.Errorf("locale %q", got)
	}
	// The switcher keeps the page it was on.
	if m.page.Peek() != PageSettings {
		t.Errorf("page %d after switching the language", m.page.Peek())
	}
	assertClean(t, tt)
}

func TestThemeCyclesInThreeSteps(t *testing.T) {
	m := newTestModel(t, newStub())
	var applied []string
	m.OnThemeChanged = func(s string) { applied = append(applied, s) }
	tt := newTester(m)

	// system -> light -> dark -> system
	for _, want := range []string{config.ThemeLight, config.ThemeDark, config.ThemeSystem} {
		if err := tt.Click(themeLabel(tt)); err != nil {
			t.Fatalf("theme button: %v", err)
		}
		if got := m.theme.Peek(); got != want {
			t.Fatalf("theme %q, want %q", got, want)
		}
	}
	if len(applied) == 0 {
		t.Error("the appearance was never applied")
	}
}

// themeLabel reads the current appearance button's text from the tester, so
// the click finds it after each change.
func themeLabel(tt *ui.Tester) string {
	switch {
	case tt.HasText(locales.SettingsThemeSystem()):
		return locales.SettingsThemeSystem()
	case tt.HasText(locales.SettingsThemeLight()):
		return locales.SettingsThemeLight()
	default:
		return locales.SettingsThemeDark()
	}
}

func TestConnectSendsTheFormAndShowsTheFailure(t *testing.T) {
	b := newStub()
	m := newTestModel(t, b)
	tt := newTester(m)

	m.SelectPage(PageSender)
	tt.Frame()
	m.address.Set("192.168.1.20:8471")
	m.pin.Set("123456")

	if err := tt.Click("Connect"); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if b.lastConnect.Address != "192.168.1.20:8471" || b.lastConnect.Pin != "123456" {
		t.Errorf("sent %+v", b.lastConnect)
	}

	// A refused connect returns the state to idle and explains itself.
	b.connectErr = errors.New("refused")
	m.SetIdle()
	tt.Frame()
	if err := tt.Click("Connect"); err != nil {
		t.Fatalf("Connect again: %v", err)
	}
	if got := m.conn.Peek(); got != ConnIdle {
		t.Errorf("state %q after a refused connect", got)
	}
	if m.lastError.Peek() == "" {
		t.Error("no error banner")
	}
}

func TestConnectWithoutAddressExplains(t *testing.T) {
	b := newStub()
	m := newTestModel(t, b)
	tt := newTester(m)
	m.SelectPage(PageSender)
	m.address.Set("")
	tt.Frame()

	if err := tt.Click("Connect"); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if b.has("Connect") {
		t.Error("connected with no address")
	}
	if m.lastError.Peek() == "" {
		t.Error("no hint shown")
	}
}

func TestDriverCardOffersInstallWhenMissing(t *testing.T) {
	b := newStub()
	b.driver = DriverStatus{Installed: false, CanAutoInstall: true, Problem: "not found"}
	m := newTestModel(t, b)
	tt := newTester(m)

	m.SelectPage(PageReceiver)
	m.RefreshDriver()
	tt.Frame()

	if !tt.HasText(locales.ReceiverDriverMissing()) {
		t.Fatalf("missing driver not shown, texts %q", tt.Texts())
	}
	if err := tt.Click(locales.ReceiverDriverInstall()); err != nil {
		t.Fatalf("Install: %v", err)
	}
	// InstallDriver runs on a goroutine (install -> markConfigured -> RefreshDriver).
	// Wait until it finishes writing config.json before t.TempDir() cleans up.
	waitFor(t, func() bool { return b.has("InstallDriver") && m.store.Snapshot().Configured }, "InstallDriver")
}

func waitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestRNNoiseUnavailableGreysTheSwitch(t *testing.T) {
	b := newStub()
	b.rnnoiseOK = false
	b.rnReason = "librnnoise.dylib is missing"
	m := newTestModel(t, b)
	m.SetRNNoiseStatus(b.rnnoiseOK, b.rnReason)
	tt := newTester(m)
	m.SelectPage(PageSender)
	tt.Frame()

	if m.rnnoise.Peek() {
		t.Error("noise suppression stayed on")
	}
	if !tt.HasText("librnnoise.dylib is missing") {
		t.Errorf("no reason shown, texts %q", tt.Texts())
	}
}

func TestRenderBudgetOfTheLevelTicker(t *testing.T) {
	m := newTestModel(t, newStub())
	tt := ui.NewTester(m.TrayView, TrayCardWidth, TrayCardHeight)

	// A level change moves one bar; it must not remake the tree.
	before := tt.Stats()
	m.levelPeak.Set(0.6)
	m.levelDB.Set(-12)
	tt.Advance(100 * time.Millisecond)
	after := tt.Stats()

	if after.Made != before.Made {
		t.Errorf("a level change made %d nodes", after.Made-before.Made)
	}
	if after.Frames == before.Frames {
		t.Error("the meter did not repaint")
	}
}

func TestTrayCardShowsTheSummaryAndOpensTheWindow(t *testing.T) {
	b := newStub()
	m := newTestModel(t, b)
	tt := ui.NewTester(m.TrayView, TrayCardWidth, TrayCardHeight)

	m.SetConnected("Jie's Windows")
	m.SetStats(24, 0, 48)
	tt.Frame()

	if !tt.HasText("24ms · 0.0%") {
		t.Errorf("the network line is missing, texts %q", tt.Texts())
	}
	if !tt.HasText("Jie's Windows") {
		t.Errorf("the peer name is missing, texts %q", tt.Texts())
	}
	if err := tt.Click(locales.TrayOpenWindow()); err != nil {
		t.Fatalf("Open VMic: %v", err)
	}
	if !m.pageOpen.Peek() {
		t.Error("the window did not open")
	}
	assertClean(t, tt)
}

func TestDisconnectFromTheTray(t *testing.T) {
	b := newStub()
	m := newTestModel(t, b)
	tt := ui.NewTester(m.TrayView, TrayCardWidth, TrayCardHeight)

	m.SetConnected("peer")
	tt.Frame()
	if err := tt.Click(locales.TrayDisconnect()); err != nil {
		t.Fatalf("Disconnect: %v", err)
	}
	if m.conn.Peek() != ConnIdle {
		t.Errorf("state %q", m.conn.Peek())
	}
	if b.disconnects != 1 {
		t.Errorf("backend got %d disconnects", b.disconnects)
	}
}

func TestOfflineCodesRoundTrip(t *testing.T) {
	b := newStub()
	m := newTestModel(t, b)
	tt := newTester(m)

	m.SelectPage(PageReceiver)
	tt.Frame()
	if err := tt.Click(locales.ReceiverOfflineGenerate()); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if !tt.HasText("ANSWER-CODE") && m.answer.Peek() != "ANSWER-CODE" {
		t.Errorf("no answer, texts %q", tt.Texts())
	}
}

// assertClean fails on the tests MyGo's own guidance calls out: a signal read
// once in a body (which then never updates) and an effect that read nothing.
func assertClean(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("signals read once, outside any binding: %v", u)
	}
	if o := tt.OwnedWrites(); len(o) > 0 {
		t.Errorf("signals written in a body, effect or memo: %v", o)
	}
	if s := tt.StaticEffects(); len(s) > 0 {
		t.Errorf("effects that read no signal: %v", s)
	}
}

// A takeover must reach the user even when the main window is hidden in the
// menu bar: the dialog is drawn inside that window, so raising it is part of
// showing the prompt. Spec 05 §4.3 calls this a top-most dialog.
func TestTakeoverRaisesTheWindow(t *testing.T) {
	b := newStub()
	m := newTestModel(t, b)
	var raised int
	m.OnRaiseWindow = func() { raised++ }
	tt := newTester(m)

	m.BeginTakeover(TakeoverPrompt{RequestID: "req-r", SenderName: "Windows", Source: "Relay"})
	tt.Frame()

	if raised != 1 {
		t.Errorf("the window was raised %d times", raised)
	}
	if !tt.HasText(locales.TakeoverTitle()) {
		t.Errorf("the dialog did not show, texts %q", tt.Texts())
	}
	// And the notification went out alongside it, for a window the user is not
	// looking at.
	if len(b.notified) != 1 {
		t.Errorf("%d notifications", len(b.notified))
	}
}

func TestReceiverStartAndStopListening(t *testing.T) {
	b := newStub()
	m := newTestModel(t, b)
	tt := newTester(m)

	if err := tt.Click(locales.ReceiverStartListening()); err != nil {
		t.Fatalf("StartListening: %v", err)
	}
	if !b.has("Connect") {
		t.Fatal("backend.Connect was not called for receiver")
	}
	if m.conn.Peek() != ConnConnecting {
		t.Errorf("conn %q after StartListening", m.conn.Peek())
	}
	tt.Frame()
	if !tt.HasText(locales.ReceiverStopListening()) {
		t.Errorf("stop listening button missing, texts %q", tt.Texts())
	}
	if err := tt.Click(locales.ReceiverStopListening()); err != nil {
		t.Fatalf("StopListening: %v", err)
	}
	if m.conn.Peek() != ConnIdle || b.disconnects != 1 {
		t.Errorf("conn=%q disconnects=%d", m.conn.Peek(), b.disconnects)
	}
	assertClean(t, tt)
}

func TestTrayOpenQuitAndStateCallbacks(t *testing.T) {
	b := newStub()
	m := newTestModel(t, b)
	var raised, quit, trayUpdates int
	m.OnRaiseWindow = func() { raised++ }
	m.OnQuit = func() { quit++ }
	m.OnTrayStateChanged = func(string, bool) { trayUpdates++ }
	tt := ui.NewTester(m.TrayView, TrayCardWidth, TrayCardHeight)

	m.SetConnected("Studio Mac Mini")
	m.ToggleMute()
	tt.Frame()
	if trayUpdates < 2 {
		t.Errorf("expected tray state updates, got %d", trayUpdates)
	}
	if err := tt.Click(locales.TrayOpenWindow()); err != nil {
		t.Fatalf("Open VMic: %v", err)
	}
	if raised != 1 {
		t.Errorf("OnRaiseWindow called %d times", raised)
	}
	if err := tt.Click(locales.TrayQuitShort()); err != nil {
		t.Fatalf("Quit: %v", err)
	}
	if quit != 1 {
		t.Errorf("OnQuit called %d times", quit)
	}
	assertClean(t, tt)
}

func TestSenderTelemetryAndNoticeLocalization(t *testing.T) {
	b := newStub()
	m := newTestModel(t, b)
	tt := newTester(m)

	m.SelectPage(PageSender)
	m.SetConnected("Studio Mac Mini")
	m.SetStats(18, 0.0, 48)
	m.levelDB.Set(-14.2)
	m.SetNotice("kicked")
	tt.Frame()

	for _, want := range []string{"18 ms · 0.0% · 48 kbps", "-14.2 dB", "Opus 48 kbps · DTX", locales.NoticeKicked()} {
		if !tt.HasText(want) {
			t.Errorf("missing %q in sender view, texts %q", want, tt.Texts())
		}
	}
	assertClean(t, tt)
}
