//go:build windows

package virtualmic

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/jiesmart/vmic/internal/config"
)

// COM identifiers for the default-endpoint policy (Spec 03 §3.3).
//
// IPolicyConfig is an undocumented interface that every consumer of the
// Windows audio stack uses to change the default endpoint: there is no
// documented API for it. The identifiers are the ones Windows itself ships.
var (
	clsidPolicyConfig = windows.GUID{
		Data1: 0x870af99c, Data2: 0x171d, Data3: 0x4f9e,
		Data4: [8]byte{0xaf, 0x0d, 0xe6, 0x3d, 0xf4, 0x0c, 0x2b, 0xc9},
	}
	iidPolicyConfig = windows.GUID{
		Data1: 0xf8679f50, Data2: 0x850a, Data3: 0x41cf,
		Data4: [8]byte{0x9c, 0x72, 0x43, 0x0f, 0x29, 0x02, 0x90, 0xc8},
	}
	clsctxAll = uint32(0x17) // CLSCTX_ALL
)

// The endpoint roles SetDefaultEndpoint is called for, all three so that
// communication apps follow too.
var endpointRoles = [3]int32{0, 1, 2} // eConsole, eMultimedia, eCommunications

// driverName is what VB-Cable calls its endpoints.
const (
	cableRenderName  = "CABLE Input"
	cableCaptureName = "CABLE Output"
	cableVendor      = "VB-Audio"
)

// platformManager is the Windows manager: VB-Cable through WASAPI, and the
// vendor's own installer.
type platformManager struct{}

func newManager() *platformManager { return &platformManager{} }

func (m *platformManager) kind() DriverKind { return KindVBCable }

// Detect finds the CABLE Input and CABLE Output endpoints in WASAPI.
func (m *platformManager) Detect() (DriverStatus, error) {
	st := DriverStatus{DriverName: "VB-Cable", CanAutoInstall: false}
	render, err := findEndpoint(cableRenderName, eRender)
	if err != nil {
		return st, err
	}
	capture, err := findEndpoint(cableCaptureName, eCapture)
	if err != nil {
		return st, err
	}
	if render == "" || capture == "" {
		return st, nil
	}
	st.Installed = true
	st.RenderDeviceID = render
	st.CaptureDeviceID = capture
	return st, nil
}

// AlignSampleRate is a no-op on Windows: the output format comes from
// IAudioClient::GetMixFormat at playback time, which Spec 03 §3.3 requires,
// so writing to the device's own rate is wrong rather than missing.
func (m *platformManager) AlignSampleRate(deviceID string, targetHz float64) error { return nil }

// SwitchDefaultInput sets CABLE Output as the default capture device for all
// three roles.
func (m *platformManager) SwitchDefaultInput(captureDeviceID string) (string, error) {
	prev, err := defaultEndpointID(eCapture)
	if err != nil {
		return "", err
	}
	if err := setDefaultEndpoint(captureDeviceID); err != nil {
		return "", err
	}
	return prev, nil
}

// RestoreDefaultInput puts back the device the marker names, or the first
// physical microphone when it is gone.
func (m *platformManager) RestoreDefaultInput(prevDeviceID string) error {
	devs, err := m.InputDevices()
	if err != nil {
		return err
	}
	target, fellBack := pickRecoveredDevice(prevDeviceID, devs)
	if target == "" {
		return errors.New("virtualmic: no device to restore the default input to")
	}
	_ = fellBack
	return setDefaultEndpoint(target)
}

// InputDevices lists WASAPI's capture endpoints.
func (m *platformManager) InputDevices() ([]InputDevice, error) {
	ids, err := enumerateEndpoints(eCapture)
	if err != nil {
		return nil, err
	}
	out := make([]InputDevice, 0, len(ids))
	for _, e := range ids {
		isVirtual := strings.Contains(e.name, cableVendor)
		out = append(out, InputDevice{ID: e.id, Name: e.name, IsVirtual: isVirtual})
	}
	return out, nil
}

// RecoverIfNeeded restores the default input a crashed run left switched.
func (m *platformManager) RecoverIfNeeded(stateFilePath string) error {
	marker, err := readMarker(stateFilePath)
	if err != nil || marker == nil {
		return err
	}
	return m.RestoreDefaultInput(marker.PreviousUID)
}

// Install runs the installer the user downloaded, elevated, as Spec 03 §3.2
// requires: VMic never bundles VB-Cable.
func (m *platformManager) Install(localInstallerPath string) error {
	if localInstallerPath == "" {
		return errors.New("virtualmic: choose the VB-Cable installer you downloaded first")
	}
	verb := windows.StringToUTF16Ptr("runas")
	file := windows.StringToUTF16Ptr(localInstallerPath)
	args := windows.StringToUTF16Ptr("-i -h")
	if err := shellExecute(0, verb, file, args, nil, swShowNormal); err != nil {
		return fmt.Errorf("virtualmic: run %s: %w", localInstallerPath, err)
	}
	return nil
}

// readMarker reads the crash marker a previous run left.
func readMarker(dir string) (*config.RestoreInput, error) {
	store, err := config.Open(dir)
	if err != nil {
		return nil, err
	}
	return store.ReadRestoreInput()
}

// OpenDownloadPage opens VB-Audio's page.
func (m *platformManager) OpenDownloadPage() error {
	return exec.Command("cmd", "/c", "start", "", driverDownloadURL).Start()
}

// OpenDownloadPageURL is shared with the engine.
const driverDownloadURL = "https://vb-audio.com/Cable/"

// cableInstallTimeout is the bound Spec 03 §3.2 gives the vendor's installer.
const cableInstallTimeout = 10 * time.Second

// setDefaultEndpoint switches every role to id, and reports
// ErrAutoSwitchUnsupported when COM refuses, which is the graceful
// degradation Spec 03 §3.3 asks for.
func setDefaultEndpoint(id string) error {
	pol, err := newPolicyConfig()
	if err != nil {
		return err
	}
	defer pol.Release()
	name, err := windows.UTF16PtrFromString(id)
	if err != nil {
		return err
	}
	for _, role := range endpointRoles {
		if hr := pol.setDefaultEndpoint(name, role); hr != 0 {
			return fmt.Errorf("%w: SetDefaultEndpoint role %d returned 0x%08x", ErrAutoSwitchUnsupported, role, hr)
		}
	}
	return nil
}

// policyConfig is the vtable of IPolicyConfig, cut down to the one method
// the manager calls. The vtable before SetDefaultEndpoint is fixed by the
// interface: IUnknown's three methods, then GetMixFormat,
// GetDeviceFormat, ResetDeviceFormat, SetDeviceFormat, GetProcessingPeriod,
// SetProcessingPeriod, GetShareMode, SetShareMode, GetPropertyValue,
// SetPropertyValue, then SetDefaultEndpoint.
type policyConfig struct {
	vtbl *policyConfigVtbl
}

type policyConfigVtbl struct {
	queryInterface        uintptr
	addRef                uintptr
	release               uintptr
	getMixFormat          uintptr
	getDeviceFormat       uintptr
	resetDeviceFormat     uintptr
	setDeviceFormat       uintptr
	getProcessingPeriod   uintptr
	setProcessingPeriod   uintptr
	getShareMode          uintptr
	setShareMode          uintptr
	getPropertyValue      uintptr
	setPropertyValue      uintptr
	setDefaultEndpoint    uintptr
	setEndpointVisibility uintptr
}

func newPolicyConfig() (*policyConfig, error) {
	var obj unsafe.Pointer
	hr := coCreateInstance(&clsidPolicyConfig, nil, clsctxAll, &iidPolicyConfig, &obj)
	if hr != 0 || obj == nil {
		return nil, fmt.Errorf("%w: CoCreateInstance returned 0x%08x", ErrAutoSwitchUnsupported, hr)
	}
	return (*policyConfig)(obj), nil
}

func (p *policyConfig) Release() {
	releaseAt(p.vtbl.release, unsafe.Pointer(p))
}

func (p *policyConfig) setDefaultEndpoint(deviceName *uint16, role int32) int32 {
	return callAt(p.vtbl.setDefaultEndpoint, unsafe.Pointer(p), uintptr(unsafe.Pointer(deviceName)), uintptr(role))
}
