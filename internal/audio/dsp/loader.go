package dsp

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
)

// LibNames are the files each platform ships, under the app's resources.
// They are the names CMake writes and scripts/check-libs.sh checks, so a
// mismatch between the build and the loader is one edit away from obvious.
var (
	// opusName is libopus, the codec.
	opusName = platformName("libopus.dylib", "libopus.so", "opus.dll")
	// rnnoiseName is the noise suppressor.
	rnnoiseName = platformName("librnnoise.dylib", "librnnoise.so", "rnnoise.dll")
	// wrapName is the fixed-arity Opus control shim VMic builds
	// (Spec 01 §4.1), which avoids the variadic call purego cannot make
	// safely on arm64.
	wrapName = platformName("libvmic_audio.dylib", "libvmic_audio.so", "vmic_opus_wrap.dll")
)

// platformName picks the file name for the running system.
func platformName(darwin, linux, windows string) string {
	switch runtime.GOOS {
	case "windows":
		return windows
	case "linux":
		return linux
	default:
		return darwin
	}
}

// VMICAudioName is the C thin library: Opus's fixed-arity shims and, on macOS,
// the CoreAudio ring-buffer player. Both dsp and playback load it, so the name
// lives here once.
var VMICAudioName = platformName("libvmic_audio.dylib", "libvmic_audio.so", "vmic_opus_wrap.dll")

// LibraryPath is libraryPath for packages that need the same staged files, as
// playback does for libvmic_audio: the app's resources, then its platform
// directory.
func LibraryPath(name string) (string, error) { return libraryPath(name) }

// resourceRoot is where the native libraries live, set by the app before any
// audio work starts. It is a variable rather than a parameter so tests can
// point it at a build directory.
var (
	resourceRootMu sync.RWMutex
	resourceRoot   string
)

// SetResourceRoot tells the DSP package where the app's resources are, which
// the app sets from mygo.PathResources inside WhenReady.
func SetResourceRoot(dir string) {
	resourceRootMu.Lock()
	resourceRoot = dir
	resourceRootMu.Unlock()
}

// ResourceRoot is the directory native libraries are loaded from.
func ResourceRoot() string {
	resourceRootMu.RLock()
	defer resourceRootMu.RUnlock()
	return resourceRoot
}

// fileExists reports whether path names an existing file.
func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

// libraryPath builds a library's full path, preferring the app's platform
// directory (as the builder lays it out) and falling back to a flat layout
// (as go run and go test see the repository).
func libraryPath(name string) (string, error) {
	root := ResourceRoot()
	if root == "" {
		return "", fmt.Errorf("dsp: no resource root set; call dsp.SetResourceRoot with mygo.PathResources")
	}
	// The builder merges resources/<goos>-<goarch> into the app's resources,
	// so in a build the file is directly under root. In development the
	// platform directory is still there.
	platformDir := filepath.Join(root, runtime.GOOS+"-"+runtime.GOARCH)
	candidates := []string{
		filepath.Join(root, name),
		filepath.Join(platformDir, name),
	}
	for _, c := range candidates {
		if fileExists(c) {
			return c, nil
		}
	}
	// Return the flat path so the loader's error names the location the app
	// expects, not a development-only one.
	return candidates[0], nil
}

// openLib opens a native library and returns a handle RegisterLibFunc accepts.
func openLib(path string) (uintptr, error) { return openLibrary(path) }

// OpenLibrary is openLib for other packages that load the same staged
// libraries, as playback does with libvmic_audio.
func OpenLibrary(path string) (uintptr, error) { return openLibrary(path) }
