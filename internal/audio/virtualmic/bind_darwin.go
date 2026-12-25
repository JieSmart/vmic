//go:build darwin

package virtualmic

import (
	"fmt"

	"github.com/ebitengine/purego"
)

// bindFn registers a C function, turning purego's panic on a missing symbol
// into an error.
//
// purego's RegisterLibFunc panics when dlsym comes back empty, which it does for
// a misspelled or version-removed symbol. A panic reaches the caller as a crash
// of the whole process - and this package is loaded inside App.WhenReady, so a
// single wrong name would take the app down on every launch. An error instead
// leaves the driver card reporting that the audio framework could not be bound,
// which is something a user can see and report.
func bindFn(handle uintptr, fn any, name string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("virtualmic: CoreAudio has no symbol %s: %v", name, r)
		}
	}()
	purego.RegisterLibFunc(fn, handle, name)
	return nil
}
