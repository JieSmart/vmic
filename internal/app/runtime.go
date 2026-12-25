package app

import (
	"errors"
	"fmt"
	"log"

	"github.com/egoist/mygo"
	"github.com/jiesmart/vmic/internal/audio/capture"

	"github.com/jiesmart/vmic/internal/audio/virtualmic"
	"github.com/jiesmart/vmic/internal/config"
	"github.com/jiesmart/vmic/internal/ui"
)

// driverDownloadURL is VB-Audio's page, which VMic opens rather than
// shipping the installer (Spec 03 §3.2).
const driverDownloadURL = "https://vb-audio.com/Cable/"

// listInputDevices maps the capture devices to the picker's rows.
//
// internal/audio/capture is the adapter Spec 02 §2.1 asks for: one place over
// MyGo's audiocapture plugin, so the picker, the capture stream and the tests
// all see the same device list.
func listInputDevices() ([]ui.InputDevice, error) {
	devs, err := capture.ListDevices()
	if err != nil {
		return nil, err
	}
	out := make([]ui.InputDevice, 0, len(devs))
	for _, d := range devs {
		out = append(out, ui.InputDevice{
			ID:        d.ID,
			Name:      d.Name,
			IsDefault: d.IsDefault,
		})
	}
	return out, nil
}

// detectDriver reports the virtual sound card's state through the platform
// manager.
func detectDriver() (ui.DriverStatus, error) {
	st, err := virtualmic.New().Detect()
	if err != nil {
		return ui.DriverStatus{}, err
	}
	return ui.DriverStatus{
		Installed:      st.Installed,
		DriverName:     st.DriverName,
		SampleRateHz:   st.SampleRateHz,
		CanAutoInstall: st.CanAutoInstall,
	}, nil
}

// installDriver installs the platform driver: the bundled one on macOS, or
// the installer the user picked on Windows.
func installDriver(localInstaller string) error {
	mgr := virtualmic.New()
	st, err := mgr.Detect()
	if err != nil {
		return err
	}
	if st.Installed {
		return nil
	}
	if err := mgr.Install(localInstaller); err != nil {
		return err
	}
	// Wait for the driver to appear, as both specs bound the wait.
	waiter, ok := mgr.(virtualmic.InstallWaiter)
	if !ok {
		return nil
	}
	final, err := waiter.WaitUntilInstalled()
	if err != nil {
		return err
	}
	if !final.Installed {
		return errors.New("the driver was installed but did not appear")
	}
	return nil
}

// pickDriverInstaller asks the user for a downloaded VB-Cable installer.
func pickDriverInstaller() (string, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Title:   "Choose the VB-Cable installer",
		Filters: []mygo.FileFilter{{Name: "Windows installer", Extensions: []string{"exe"}}},
	})
	if err != nil {
		return "", err
	}
	if len(paths) == 0 {
		return "", nil // the user cancelled, which is not an error
	}
	return paths[0], nil
}

// recoverDefaultInput puts back the microphone a crashed run left switched.
func (e *Engine) recoverDefaultInput() error {
	marker, err := e.store.ReadRestoreInput()
	if err != nil {
		return err
	}
	if marker == nil {
		return nil
	}
	log.Printf("vmic: a previous run left %q as the default microphone; restoring it", marker.PreviousName)
	if err := virtualmic.New().RecoverIfNeeded(e.store.Dir()); err != nil {
		return err
	}
	return e.store.ClearRestoreInput()
}

// restoreDefaultInput restores the microphone on a clean quit.
func (e *Engine) restoreDefaultInput() error {
	marker, err := e.store.ReadRestoreInput()
	if err != nil {
		return err
	}
	if marker == nil {
		return nil
	}
	if err := virtualmic.New().RestoreDefaultInput(marker.PreviousUID); err != nil {
		return err
	}
	return e.store.ClearRestoreInput()
}

// applyLaunchAtLogin sets the OS login item to match the setting.
func applyLaunchAtLogin(enabled bool) error {
	if err := mygo.App.SetOpenAtLogin(enabled); err != nil {
		return fmt.Errorf("vmic: set launch at login: %w", err)
	}
	return nil
}

// takeOverDefaultInput switches the system microphone to the virtual card,
// recording the previous one for the restore, so a crash leaves a marker.
func (e *Engine) takeOverDefaultInput(captureDeviceID string) error {
	mgr := virtualmic.New()
	prevUID, err := mgr.SwitchDefaultInput(captureDeviceID)
	if err != nil {
		if errors.Is(err, virtualmic.ErrAutoSwitchUnsupported) {
			// The Windows degradation path: the UI shows the banner.
			if m := e.modelRef(); m != nil {
				m.SetError(err.Error())
			}
			return nil
		}
		return err
	}
	if prevUID == "" {
		// It was already the default, so there is nothing to restore.
		return nil
	}
	name := prevUID
	if lister, ok := mgr.(virtualmic.DeviceLister); ok {
		if devs, err := lister.InputDevices(); err == nil {
			for _, d := range devs {
				if d.ID == prevUID {
					name = d.Name
					break
				}
			}
		}
	}
	return e.rememberDefaultInput(prevUID, name)
}

// rememberDefaultInput records the microphone before VMic takes it over.
func (e *Engine) rememberDefaultInput(uid, name string) error {
	return e.store.WriteRestoreInput(config.RestoreInput{PreviousUID: uid, PreviousName: name})
}
