// Package virtualmic manages the virtual sound card that makes VMic appear
// as a microphone: BlackHole 2ch on macOS, VB-Cable on Windows.
//
// The interface is the one Spec 03 §1 specifies. The platform files do the
// detection, installation and default-device switching; this file holds the
// parts that are the same on both platforms: what a driver status means, the
// polling both installations end with, and the crash-recovery rule that a
// saved device which is gone falls back to the first physical microphone.
package virtualmic

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// DriverStatus is a virtual sound card's presence and shape, as Spec 03 §1
// declares it.
type DriverStatus struct {
	Installed bool
	// DriverName is "BlackHole 2ch" or "VB-Cable".
	DriverName string
	// RenderDeviceID is what VMic writes into: BlackHole 2ch, or CABLE Input.
	RenderDeviceID string
	// CaptureDeviceID is what apps record from: BlackHole 2ch, or CABLE
	// Output.
	CaptureDeviceID string
	SampleRateHz    float64
	// CanAutoInstall is true where VMic may install the driver itself
	// (macOS, with the bundled GPL-3.0 driver) and false where the vendor's
	// installer is closed source (Windows).
	CanAutoInstall bool
}

// ErrAutoSwitchUnsupported is returned when the platform can no longer switch
// the default recording device, as Windows may stop allowing through a
// future update (Spec 03 §3.3). The UI turns it into a banner with a button
// that opens the system's sound settings.
var ErrAutoSwitchUnsupported = errors.New("virtualmic: switching the default device is not supported on this system")

// Manager installs, detects, aligns and switches the virtual sound card.
type Manager interface {
	Detect() (DriverStatus, error)
	// Install installs the driver. On macOS localInstallerPath is ignored and
	// the bundled driver is used; on Windows it is the installer the user
	// downloaded, and empty means they have not chosen one yet.
	Install(localInstallerPath string) error
	// OpenDownloadPage sends the user to the vendor's download page.
	OpenDownloadPage() error
	// AlignSampleRate sets the device's nominal rate.
	AlignSampleRate(deviceID string, targetHz float64) error
	// SwitchDefaultInput makes captureDeviceID the system default input and
	// returns the previous one, to restore later.
	SwitchDefaultInput(captureDeviceID string) (prevDeviceID string, err error)
	// RestoreDefaultInput puts back the device SwitchDefaultInput returned.
	RestoreDefaultInput(prevDeviceID string) error
	// RecoverIfNeeded runs at launch: a marker left in stateFilePath means a
	// previous run crashed while it held the default input.
	RecoverIfNeeded(stateFilePath string) error
}

// InstallWaiter is the part of a manager that can wait for an install to
// finish, which the app calls after Install.
type InstallWaiter interface {
	WaitUntilInstalled() (DriverStatus, error)
}

// DeviceLister is the part of a manager that can say which devices exist,
// which crash recovery needs to tell a disconnected device from a live one.
type DeviceLister interface {
	// InputDevices lists the system's capture devices as {id, name} pairs,
	// virtual ones included.
	InputDevices() ([]InputDevice, error)
}

// InputDevice is one capture device, named by its persistent identifier.
type InputDevice struct {
	ID        string
	Name      string
	IsVirtual bool
}

// New returns the platform manager.
func New() Manager { return newManager() }

// WaitUntilInstalled polls Detect until the driver appears, bounded as each
// spec asks: 5 seconds after the macOS install, 10 on Windows where the
// vendor's installer runs at its own pace.
func WaitUntilInstalled(m Manager, timeout time.Duration) (DriverStatus, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	var last DriverStatus
	for {
		st, err := m.Detect()
		if err != nil {
			return last, err
		}
		last = st
		if st.Installed {
			return st, nil
		}
		select {
		case <-ctx.Done():
			return last, fmt.Errorf("virtualmic: the driver did not appear within %s", timeout)
		case <-ticker.C:
		}
	}
}

// DriverKind tells the two drivers apart, which decides the install timeout.
type DriverKind int

// The drivers.
const (
	KindBlackHole DriverKind = iota
	KindVBCable
)

// pickRecoveredDevice decides which capture device to make the default again
// after a crash: the one the marker names if it is still there, otherwise the
// first physical microphone, so the user is never left recording silence into
// a virtual device that nothing feeds.
//
// This is the rule both platform managers share, and the one Spec 03 §2.3
// and §3.3 ask for; it is a pure function so the fallback is testable on any
// machine.
func pickRecoveredDevice(wantUID string, devices []InputDevice) (id string, fellBack bool) {
	for _, d := range devices {
		if d.ID == wantUID {
			return d.ID, false
		}
	}
	for _, d := range devices {
		if !d.IsVirtual {
			return d.ID, true
		}
	}
	return "", true
}
