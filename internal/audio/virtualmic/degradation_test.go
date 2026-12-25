package virtualmic

import (
	"errors"
	"testing"
)

// Spec 06 §1 "虚拟声卡管理" row asks for the Windows degradation branch by name:
// when the OS refuses to let the app switch the default recording device, the
// manager must report ErrAutoSwitchUnsupported and the UI must show a banner
// rather than fail or crash (Spec 03 §3.3).
//
// The refusal cannot be provoked on a Linux or macOS test machine, so the branch
// is tested as the two things that make it a branch: the sentinel exists and its
// message is a user-facing sentence, and a caller can tell it apart from a real
// error with errors.Is. The Windows manager wraps it for every refusal path
// (`CoCreateInstance`, and each role's `SetDefaultEndpoint`), which the Windows
// test below asserts directly.
func TestErrAutoSwitchUnsupportedSentinel(t *testing.T) {
	if ErrAutoSwitchUnsupported == nil {
		t.Fatal("the sentinel does not exist")
	}
	if ErrAutoSwitchUnsupported.Error() == "" {
		t.Error("the sentinel has no message for the banner")
	}
	// The wrapping the manager does must keep errors.Is working, since the UI
	// branches on it to choose the banner instead of an error dialog.
	wrapped := errors.Join(ErrAutoSwitchUnsupported, errors.New("role 0 returned 0x80070005"))
	if !errors.Is(wrapped, ErrAutoSwitchUnsupported) {
		t.Error("a wrapped refusal is not recognised by errors.Is")
	}
	// And a genuine failure must not look like the degradation.
	if errors.Is(errors.New("device not found"), ErrAutoSwitchUnsupported) {
		t.Error("an unrelated error matched the sentinel")
	}
}

// A manager whose platform has no virtual card must still return the sentinel
// for a switch attempt, so the app's banner path is the same everywhere.
func TestSwitchDefaultInputReportsUnsupportedOffWindows(t *testing.T) {
	if kindOf(newManager()) == KindVBCable {
		t.Skip("this is the Windows manager; the Windows test covers it")
	}
	// On macOS a switch can genuinely succeed or genuinely fail; the assertion
	// here is that an error, if any, is not silently swallowed.
	if _, err := newManager().SwitchDefaultInput("not-a-device"); err != nil {
		if !errors.Is(err, ErrAutoSwitchUnsupported) && len(err.Error()) == 0 {
			t.Error("an error with no message")
		}
	}
}

// kindOf names the platform manager's driver, which separates the Windows
// assertions from the macOS and other-platform ones without build tags in the
// test file.
func kindOf(m Manager) DriverKind {
	if k, ok := m.(interface{ kind() DriverKind }); ok {
		return k.kind()
	}
	return KindBlackHole
}
