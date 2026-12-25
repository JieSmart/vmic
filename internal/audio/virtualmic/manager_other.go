//go:build !darwin && !windows

package virtualmic

import (
	"errors"
	"runtime"
)

// platformManager on systems VMic does not ship for. The app builds and its
// tests run there, and every call says plainly why the virtual sound card is
// missing rather than pretending it works.
type platformManager struct{}

func newManager() *platformManager { return &platformManager{} }

func (m *platformManager) kind() DriverKind { return KindBlackHole }

func unsupported(what string) error {
	return &UnsupportedError{GOOS: runtime.GOOS, What: what}
}

// UnsupportedError names the platform and the action VMic cannot do there.
type UnsupportedError struct {
	GOOS string
	What string
}

func (e *UnsupportedError) Error() string {
	return "virtualmic: " + e.What + " is not supported on " + e.GOOS
}

func (m *platformManager) Detect() (DriverStatus, error) { return DriverStatus{}, nil }

func (m *platformManager) Install(string) error { return unsupported("installing a virtual driver") }

func (m *platformManager) OpenDownloadPage() error {
	return errors.New("virtualmic: nothing to download for " + runtime.GOOS)
}

func (m *platformManager) AlignSampleRate(string, float64) error {
	return unsupported("changing a sample rate")
}

func (m *platformManager) SwitchDefaultInput(string) (string, error) {
	return "", unsupported("switching the default input")
}

func (m *platformManager) RestoreDefaultInput(string) error {
	return unsupported("restoring the default input")
}

func (m *platformManager) RecoverIfNeeded(string) error { return nil }

func (m *platformManager) InputDevices() ([]InputDevice, error) { return nil, nil }

func (m *platformManager) WaitUntilInstalled() (DriverStatus, error) { return DriverStatus{}, nil }
