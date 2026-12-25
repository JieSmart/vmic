package virtualmic

import (
	"errors"
	"testing"
)

// The crash-recovery rule both platforms share: the saved device wins when it
// is still there, and a physical microphone takes its place when it is not.
// Spec 03 §2.3 and §3.3 ask for exactly these two branches.
func TestPickRecoveredDevice(t *testing.T) {
	devices := []InputDevice{
		{ID: "blackhole-2ch", Name: "BlackHole 2ch", IsVirtual: true},
		{ID: "builtin-mic", Name: "MacBook Pro Microphone"},
		{ID: "usb-mic", Name: "Blue Yeti"},
	}

	t.Run("the saved device is still there", func(t *testing.T) {
		id, fellBack := pickRecoveredDevice("usb-mic", devices)
		if id != "usb-mic" || fellBack {
			t.Errorf("got %q (fell back %v), want usb-mic without falling back", id, fellBack)
		}
	})

	t.Run("the saved device is gone", func(t *testing.T) {
		id, fellBack := pickRecoveredDevice("bluetooth-headset", devices)
		if id != "builtin-mic" {
			t.Errorf("got %q, want the first physical microphone", id)
		}
		if !fellBack {
			t.Error("a fallback must be reported, so the app can say so")
		}
	})

	t.Run("never a virtual device", func(t *testing.T) {
		onlyVirtual := []InputDevice{{ID: "blackhole-2ch", IsVirtual: true}}
		id, fellBack := pickRecoveredDevice("gone", onlyVirtual)
		if id != "" || !fellBack {
			t.Errorf("got %q, want no device rather than silence", id)
		}
	})

	t.Run("no devices at all", func(t *testing.T) {
		id, _ := pickRecoveredDevice("anything", nil)
		if id != "" {
			t.Errorf("got %q from an empty list", id)
		}
	})
}

// WaitUntilInstalled is what the app calls after Install: it must return as
// soon as the driver appears, and fail when it never does rather than hang.
func TestWaitUntilInstalled(t *testing.T) {
	t.Run("appears", func(t *testing.T) {
		probe := &fakeManager{installedAfter: 2}
		st, err := WaitUntilInstalled(probe, 2*second)
		if err != nil {
			t.Fatalf("WaitUntilInstalled: %v", err)
		}
		if !st.Installed {
			t.Error("reported not installed")
		}
		if probe.calls < 2 {
			t.Errorf("polled %d times, want at least 2", probe.calls)
		}
	})

	t.Run("never appears", func(t *testing.T) {
		probe := &fakeManager{installedAfter: 1 << 30}
		_, err := WaitUntilInstalled(probe, 120*millisecond)
		if err == nil {
			t.Fatal("no error when the driver never shows up")
		}
	})

	t.Run("detect fails", func(t *testing.T) {
		probe := &fakeManager{detectErr: errors.New("HAL is gone")}
		_, err := WaitUntilInstalled(probe, second)
		if err == nil {
			t.Fatal("the detection error was swallowed")
		}
	})
}

// fakeManager answers Detect with a countdown, so the poll loop is exercised
// without a driver.
type fakeManager struct {
	calls          int
	installedAfter int
	detectErr      error
}

func (f *fakeManager) Detect() (DriverStatus, error) {
	if f.detectErr != nil {
		return DriverStatus{}, f.detectErr
	}
	f.calls++
	return DriverStatus{Installed: f.calls >= f.installedAfter}, nil
}

func (f *fakeManager) Install(string) error                      { return nil }
func (f *fakeManager) OpenDownloadPage() error                   { return nil }
func (f *fakeManager) AlignSampleRate(string, float64) error     { return nil }
func (f *fakeManager) SwitchDefaultInput(string) (string, error) { return "", nil }
func (f *fakeManager) RestoreDefaultInput(string) error          { return nil }
func (f *fakeManager) RecoverIfNeeded(string) error              { return nil }

const (
	second      = 1_000_000_000
	millisecond = 1_000_000
)
