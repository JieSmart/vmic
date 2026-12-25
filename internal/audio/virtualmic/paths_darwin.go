//go:build darwin

package virtualmic

import (
	"fmt"
	"strconv"

	"github.com/egoist/mygo"
)

// resourceDirFromMygo asks mygo where the app's resources are.
func resourceDirFromMygo() (string, error) {
	dir, err := mygo.App.Path(mygo.PathResources)
	if err != nil {
		return "", fmt.Errorf("virtualmic: locate resources: %w", err)
	}
	return dir, nil
}

// parseDeviceID reads a CoreAudio object ID from the string the UI carries.
func parseDeviceID(s string) (uint32, error) {
	id, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("virtualmic: %q is not an audio device ID: %w", s, err)
	}
	return uint32(id), nil
}
