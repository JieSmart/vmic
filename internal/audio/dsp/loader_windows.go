//go:build windows

package dsp

import (
	"fmt"

	"golang.org/x/sys/windows"
)

// openLibrary loads a DLL. purego has no Dlopen on Windows (its loader exists
// only for the Unix systems), so this uses LoadLibrary, which is the native
// equivalent and the handle format RegisterLibFunc takes.
func openLibrary(path string) (uintptr, error) {
	dll, err := windows.LoadLibrary(path)
	if err != nil {
		return 0, fmt.Errorf("dsp: LoadLibrary %s: %w", path, err)
	}
	return uintptr(dll), nil
}
