//go:build darwin

package virtualmic

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ebitengine/purego"

	"github.com/jiesmart/vmic/internal/config"
)

// CoreAudio object and selector IDs the manager needs (CoreAudio
// AudioHardware.h and AudioHardwareBase.h). They are stable ABI.
const (
	// kAudioObjectSystemObject is the HAL's root object.
	kAudioObjectSystemObject = 1

	// kAudioHardwarePropertyDevices enumerates every audio object.
	kAudioHardwarePropertyDevices = 'd'<<24 | 'e'<<16 | 'v'<<8 | '#'
	// kAudioHardwarePropertyDefaultInputDevice is the system default input.
	kAudioHardwarePropertyDefaultInputDevice = 'd'<<24 | 'I'<<16 | 'n'<<8 | ' '
	// kAudioObjectPropertyName is an object's display name.
	kAudioObjectPropertyName = 'l'<<24 | 'n'<<16 | 'a'<<8 | 'm'
	// kAudioDevicePropertyDeviceUID is an object's persistent identifier.
	kAudioDevicePropertyDeviceUID = 'u'<<24 | 'i'<<16 | 'd'<<8 | ' '
	// kAudioDevicePropertyNominalSampleRate is a device's nominal rate.
	kAudioDevicePropertyNominalSampleRate = 'n'<<24 | 's'<<16 | 'r'<<8 | 't'
	// kAudioDevicePropertyStreamConfiguration lists a device's channels.
	kAudioDevicePropertyStreamConfiguration = 's'<<24 | 'l'<<16 | 'a'<<8 | 'y'

	// kAudioObjectPropertyScopeGlobal, kAudioObjectPropertyScopeInput.
	kAudioObjectPropertyScopeGlobal = 'g'<<24 | 'l'<<16 | 'o'<<8 | 'b'
	kAudioObjectPropertyScopeInput  = 'i'<<24 | 'n'<<16 | 'p'<<8 | ' '

	kAudioObjectPropertyElementMain = 0

	// driverName is what BlackHole 2ch calls itself, and its bundle in HAL.
	driverName       = "BlackHole 2ch"
	driverBundleName = "BlackHole2ch.driver"
	driverHALDir     = "/Library/Audio/Plug-Ins/HAL"
	driverPath       = driverHALDir + "/" + driverBundleName
)

// audioObjectPropertyAddress mirrors CoreAudio's struct of the same name.
type audioObjectPropertyAddress struct {
	selector uint32
	scope    uint32
	element  uint32
}

// coreAudio is the slice of the HAL this package calls, loaded once.
// CoreAudio's C signatures take both inQualifierDataSize AND inQualifierData.
type coreAudio struct {
	getPropertyData     func(obj uint32, addr *audioObjectPropertyAddress, qualifierSize uint32, qualifierData uintptr, size *uint32, data uintptr) int32
	setPropertyData     func(obj uint32, addr *audioObjectPropertyAddress, qualifierSize uint32, qualifierData uintptr, size uint32, data uintptr) int32
	getPropertyDataSize func(obj uint32, addr *audioObjectPropertyAddress, qualifierSize uint32, qualifierData uintptr, size *uint32) int32
}

var (
	caOnce sync.Once
	caLib  *coreAudio
	caErr  error
)

// loadCoreAudio opens the system framework. CoreAudio.framework is part of
// macOS, so this is not a bundled library and needs no signing.
func loadCoreAudio() (*coreAudio, error) {
	caOnce.Do(func() {
		handle, err := purego.Dlopen("/System/Library/Frameworks/CoreAudio.framework/CoreAudio", purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err != nil {
			caErr = fmt.Errorf("virtualmic: open CoreAudio: %w", err)
			return
		}
		lib := &coreAudio{}
		// The three bindings, each checked. purego panics on a symbol it cannot
		// find, and a panic inside App.WhenReady takes the whole app down; a
		// misnamed function should be a reported failure that greys the virtual
		// microphone card, not a crash on launch.
		if err := bindFn(handle, &lib.getPropertyData, "AudioObjectGetPropertyData"); err != nil {
			caErr = err
			return
		}
		if err := bindFn(handle, &lib.setPropertyData, "AudioObjectSetPropertyData"); err != nil {
			caErr = err
			return
		}
		if err := bindFn(handle, &lib.getPropertyDataSize, "AudioObjectGetPropertyDataSize"); err != nil {
			caErr = err
			return
		}
		caLib = lib
	})
	return caLib, caErr
}

// platformManager is the macOS manager: BlackHole 2ch through the HAL, and
// the bundled driver for installation.
type platformManager struct{}

func newManager() *platformManager { return &platformManager{} }

func (m *platformManager) kind() DriverKind { return KindBlackHole }

// Detect looks for BlackHole by bundle and then by live device.
func (m *platformManager) Detect() (DriverStatus, error) {
	st := DriverStatus{DriverName: driverName, CanAutoInstall: true}

	_, statErr := os.Stat(driverPath)
	installedAtPath := statErr == nil

	dev, ok, err := m.findDevice(driverName)
	if err != nil {
		return st, err
	}
	if !ok {
		// The bundle is on disk but coreaudiod has not loaded it yet, which
		// is transient; report it as not installed so the UI keeps polling.
		return st, nil
	}
	st.Installed = installedAtPath
	// The status carries persistent UIDs, not object IDs: an object ID is
	// reused across reboots and means nothing to the settings file.
	st.RenderDeviceID = dev.uid
	st.CaptureDeviceID = dev.uid
	st.SampleRateHz = m.sampleRate(dev.id)
	return st, nil
}

// findDevice finds the first audio object whose name matches.
func (m *platformManager) findDevice(name string) (audioDevice, bool, error) {
	devs, err := m.devices()
	if err != nil {
		return audioDevice{}, false, err
	}
	for _, d := range devs {
		if strings.EqualFold(d.name, name) || strings.HasPrefix(d.name, name) {
			return d, true, nil
		}
	}
	return audioDevice{}, false, nil
}

// audioDevice is one HAL object with the fields the manager reads.
type audioDevice struct {
	id   uint32
	name string
	uid  string
}

// devices enumerates the HAL's audio objects.
func (m *platformManager) devices() ([]audioDevice, error) {
	lib, err := loadCoreAudio()
	if err != nil {
		return nil, err
	}
	addr := audioObjectPropertyAddress{
		selector: kAudioHardwarePropertyDevices,
		scope:    kAudioObjectPropertyScopeGlobal,
		element:  kAudioObjectPropertyElementMain,
	}
	var size uint32
	if rc := lib.getPropertyDataSize(kAudioObjectSystemObject, &addr, 0, 0, &size); rc != 0 {
		return nil, fmt.Errorf("virtualmic: device list size: OSStatus %d", rc)
	}
	if size == 0 {
		return nil, nil
	}
	count := int(size / 4)
	ids := make([]uint32, count)
	if rc := lib.getPropertyData(kAudioObjectSystemObject, &addr, 0, 0, &size, uintptrOf(ids)); rc != 0 {
		return nil, fmt.Errorf("virtualmic: device list: OSStatus %d", rc)
	}
	out := make([]audioDevice, 0, count)
	for _, id := range ids {
		if id == 0 {
			continue
		}
		out = append(out, audioDevice{
			id:   id,
			name: m.stringProperty(id, kAudioObjectPropertyName),
			uid:  m.stringProperty(id, kAudioDevicePropertyDeviceUID),
		})
	}
	return out, nil
}

// objectID resolves what the UI carries to a HAL object: a UID, which the
// status reports, or a bare object ID, which is what an older settings file
// may hold.
func (m *platformManager) objectID(ref string) (uint32, error) {
	devs, err := m.devices()
	if err != nil {
		return 0, err
	}
	for _, d := range devs {
		if d.uid == ref {
			return d.id, nil
		}
	}
	if id, err := parseDeviceID(ref); err == nil {
		return id, nil
	}
	return 0, fmt.Errorf("virtualmic: no audio device with UID %q", ref)
}

// sampleRate reads a device's nominal rate, 0 when it cannot be read.
func (m *platformManager) sampleRate(id uint32) float64 {
	lib, err := loadCoreAudio()
	if err != nil {
		return 0
	}
	addr := audioObjectPropertyAddress{
		selector: kAudioDevicePropertyNominalSampleRate,
		scope:    kAudioObjectPropertyScopeGlobal,
		element:  kAudioObjectPropertyElementMain,
	}
	var rate float64
	size := uint32(8)
	if rc := lib.getPropertyData(id, &addr, 0, 0, &size, uintptrOf2(&rate)); rc != 0 {
		return 0
	}
	return rate
}

// stringProperty reads a CFString property as a Go string.
func (m *platformManager) stringProperty(id, selector uint32) string {
	lib, err := loadCoreAudio()
	if err != nil {
		return ""
	}
	addr := audioObjectPropertyAddress{
		selector: selector,
		scope:    kAudioObjectPropertyScopeGlobal,
		element:  kAudioObjectPropertyElementMain,
	}
	var cfStr uintptr
	size := uint32(8)
	if rc := lib.getPropertyData(id, &addr, 0, 0, &size, uintptrOf2(&cfStr)); rc != 0 || cfStr == 0 {
		return ""
	}
	s, err := cfStringToGo(cfStr)
	if err != nil {
		return ""
	}
	return s
}

// AlignSampleRate sets the device's nominal rate to targetHz.
func (m *platformManager) AlignSampleRate(deviceID string, targetHz float64) error {
	lib, err := loadCoreAudio()
	if err != nil {
		return err
	}
	id, err := m.objectID(deviceID)
	if err != nil {
		return err
	}
	addr := audioObjectPropertyAddress{
		selector: kAudioDevicePropertyNominalSampleRate,
		scope:    kAudioObjectPropertyScopeGlobal,
		element:  kAudioObjectPropertyElementMain,
	}
	rate := targetHz
	if rc := lib.setPropertyData(id, &addr, 0, 0, 8, uintptrOf2(&rate)); rc != 0 {
		return fmt.Errorf("virtualmic: set sample rate: OSStatus %d", rc)
	}
	return nil
}

// SwitchDefaultInput makes the BlackHole device the default input, saving
// the previous one.
func (m *platformManager) SwitchDefaultInput(captureDeviceID string) (string, error) {
	lib, err := loadCoreAudio()
	if err != nil {
		return "", err
	}
	id, err := m.objectID(captureDeviceID)
	if err != nil {
		return "", err
	}
	prevID, prevUID := m.defaultInput()
	if prevUID != "" && prevID == id {
		// Already the default: nothing to remember, nothing to restore.
		return "", nil
	}
	addr := audioObjectPropertyAddress{
		selector: kAudioHardwarePropertyDefaultInputDevice,
		scope:    kAudioObjectPropertyScopeGlobal,
		element:  kAudioObjectPropertyElementMain,
	}
	if rc := lib.setPropertyData(kAudioObjectSystemObject, &addr, 0, 0, 4, uintptrOf2(&id)); rc != 0 {
		return "", fmt.Errorf("virtualmic: switch the default input: OSStatus %d", rc)
	}
	return prevUID, nil
}

// defaultInput returns the system default input's object ID and UID.
func (m *platformManager) defaultInput() (uint32, string) {
	lib, err := loadCoreAudio()
	if err != nil {
		return 0, ""
	}
	addr := audioObjectPropertyAddress{
		selector: kAudioHardwarePropertyDefaultInputDevice,
		scope:    kAudioObjectPropertyScopeGlobal,
		element:  kAudioObjectPropertyElementMain,
	}
	var id uint32
	size := uint32(4)
	if rc := lib.getPropertyData(kAudioObjectSystemObject, &addr, 0, 0, &size, uintptrOf2(&id)); rc != 0 {
		return 0, ""
	}
	return id, m.stringProperty(id, kAudioDevicePropertyDeviceUID)
}

// RestoreDefaultInput puts back the device with the saved UID, or the first
// physical microphone when it is gone.
func (m *platformManager) RestoreDefaultInput(prevDeviceID string) error {
	if prevDeviceID == "" {
		return nil
	}
	devs, err := m.devices()
	if err != nil {
		return err
	}
	input := make([]InputDevice, 0, len(devs))
	byUID := make(map[string]audioDevice, len(devs))
	for _, d := range devs {
		isVirtual := strings.HasPrefix(d.name, driverName)
		input = append(input, InputDevice{ID: d.uid, Name: d.name, IsVirtual: isVirtual})
		byUID[d.uid] = d
	}
	target, fellBack := pickRecoveredDevice(prevDeviceID, input)
	if target == "" {
		return errors.New("virtualmic: no device to restore the default input to")
	}
	if fellBack {
		log.Printf("virtualmic: the previous input %q is gone; using %q", prevDeviceID, byUID[target].name)
	}
	lib, err := loadCoreAudio()
	if err != nil {
		return err
	}
	dev := byUID[target]
	addr := audioObjectPropertyAddress{
		selector: kAudioHardwarePropertyDefaultInputDevice,
		scope:    kAudioObjectPropertyScopeGlobal,
		element:  kAudioObjectPropertyElementMain,
	}
	if rc := lib.setPropertyData(kAudioObjectSystemObject, &addr, 0, 0, 4, uintptrOf2(&dev.id)); rc != 0 {
		return fmt.Errorf("virtualmic: restore the default input: OSStatus %d", rc)
	}
	return nil
}

// InputDevices lists the HAL's capture devices.
func (m *platformManager) InputDevices() ([]InputDevice, error) {
	devs, err := m.devices()
	if err != nil {
		return nil, err
	}
	out := make([]InputDevice, 0, len(devs))
	for _, d := range devs {
		out = append(out, InputDevice{
			ID:        d.uid,
			Name:      d.name,
			IsVirtual: strings.HasPrefix(d.name, driverName),
		})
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

// Install copies the bundled driver into HAL and restarts coreaudiod, as
// Spec 03 §2.2 spells out. The copy runs through osascript for the
// administrator password; the app bundles the GPL-3.0 driver, so nothing is
// downloaded.
func (m *platformManager) Install(localInstallerPath string) error {
	src, err := bundledDriverPath()
	if err != nil {
		return err
	}
	script := buildInstallAppleScript(driverPath, src)
	cmd := exec.Command("/usr/bin/osascript", "-e", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("virtualmic: install %s: %w: %s", driverBundleName, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// buildInstallAppleScript constructs a valid AppleScript command that runs the
// privileged HAL driver copy with properly single-quoted POSIX paths escaped
// for an AppleScript string literal (avoiding unescaped Go %q double quotes).
func buildInstallAppleScript(dst, src string) string {
	shellCmd := fmt.Sprintf(
		"rm -rf %[1]s && cp -R %[2]s %[1]s && chown -R root:wheel %[1]s && chmod -R 755 %[1]s && /usr/bin/killall -9 coreaudiod",
		shellSingleQuote(dst),
		shellSingleQuote(src),
	)
	return fmt.Sprintf(`do shell script %s with administrator privileges`, appleScriptString(shellCmd))
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func appleScriptString(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return `"` + r.Replace(s) + `"`
}

// bundledDriverPath finds the driver inside the app's resources.
func bundledDriverPath() (string, error) {
	dir, err := resourceDir()
	if err != nil {
		return "", err
	}
	// mygo flattens platform directories, so the driver sits at the root of
	// Resources in a build; development keeps the platform directory.
	candidates := []string{
		filepath.Join(dir, driverBundleName),
		filepath.Join(dir, platformDirName(), driverBundleName),
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && st.IsDir() {
			return c, nil
		}
	}
	return "", fmt.Errorf("virtualmic: %s is not in the app's resources; run scripts/fetch-blackhole.sh", driverBundleName)
}

// OpenDownloadPage opens the official BlackHole release page.
func (m *platformManager) OpenDownloadPage() error {
	return exec.Command("/usr/bin/open", "https://github.com/ExistentialAudio/BlackHole").Run()
}

// readMarker reads a crash marker; it is nil when there is none.
func readMarker(dir string) (*config.RestoreInput, error) {
	store, err := config.Open(dir)
	if err != nil {
		return nil, err
	}
	return store.ReadRestoreInput()
}

// WaitUntilInstalled polls Detect for five seconds, the bound Spec 03 §2.2
// gives the bundled driver's install.
func (m *platformManager) WaitUntilInstalled() (DriverStatus, error) {
	return WaitUntilInstalled(m, blackHoleInstallTimeout)
}

// blackHoleInstallTimeout is the bound Spec 03 §2.2 gives the install.
const blackHoleInstallTimeout = 5 * time.Second
