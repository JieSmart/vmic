//go:build darwin || linux

package dsp

import "github.com/ebitengine/purego"

// openLibrary loads a dylib or .so. purego's Dlopen exists on the Unix
// platforms; Windows has no such entry point, which is why this is per system.
func openLibrary(path string) (uintptr, error) {
	return purego.Dlopen(path, purego.RTLD_NOW|purego.RTLD_GLOBAL)
}
