//go:build !darwin && !windows

package playback

import (
	"fmt"
	"runtime"
)

// NewVirtualMicSink reports that this system has no virtual sound card VMic
// can write to. The app builds and its tests run here; a session refuses to
// start rather than pretending to play.
func NewVirtualMicSink(deviceID string, channels int) (Sink, error) {
	return nil, fmt.Errorf("playback: no virtual sound card on %s", runtime.GOOS)
}
