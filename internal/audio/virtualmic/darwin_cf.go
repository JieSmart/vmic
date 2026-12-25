//go:build darwin

package virtualmic

import (
	"fmt"
	"runtime"
	"unsafe"

	"github.com/ebitengine/purego"
)

// uintptrOf returns a pointer to the first element of a slice, as an
// integer, for the C calls whose argument is a void*.
func uintptrOf[T any](s []T) uintptr {
	if len(s) == 0 {
		return 0
	}
	return uintptr(unsafe.Pointer(&s[0]))
}

// uintptrOf2 is uintptrOf for a single value, such as a size, an OSStatus out
// parameter or a CFTypeRef.
func uintptrOf2[T any](v *T) uintptr {
	return uintptr(unsafe.Pointer(v))
}

// platformDirName is the resources subdirectory this build's files live in
// under go run and go test.
func platformDirName() string {
	return "darwin-" + runtime.GOARCH
}

// resourceDir is mygo's PathResources: Contents/Resources in a bundle, the
// resources directory under go run and go test.
func resourceDir() (string, error) {
	return resourceDirFromMygo()
}

// cfStringToGo reads a CFStringRef as a Go string through CoreFoundation's
// conversion, which is the supported way to get the characters out without
// touching CoreFoundation's object layout.
func cfStringToGo(ref uintptr) (string, error) {
	lib, err := loadCoreFoundation()
	if err != nil {
		return "", err
	}
	buf := make([]byte, cfStringBufferSize)
	ok := lib.getCString(ref, uintptrOf(buf), uint64(len(buf)), lib.utf8)
	if ok == 0 {
		return "", fmt.Errorf("virtualmic: read a CoreFoundation string")
	}
	// The buffer is NUL-terminated; trim at the first zero.
	for i, b := range buf {
		if b == 0 {
			return string(buf[:i]), nil
		}
	}
	return string(buf), nil
}

// cfStringBufferSize is generous for a device name and keeps the call to one
// allocation.
const cfStringBufferSize = 512

// coreFoundation is the two CoreFoundation functions the string conversion
// needs.
type coreFoundation struct {
	getCString func(str uintptr, buf uintptr, size uint64, encoding uint32) uint8
	utf8       uint32
}

var (
	cfHandle uintptr
	cfLib    *coreFoundation
	cfErr    error
)

func loadCoreFoundation() (*coreFoundation, error) {
	if cfLib != nil || cfErr != nil {
		return cfLib, cfErr
	}
	handle, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		cfErr = fmt.Errorf("virtualmic: open CoreFoundation: %w", err)
		return nil, cfErr
	}
	cfHandle = handle
	lib := &coreFoundation{utf8: 0x08000100} // kCFStringEncodingUTF8
	purego.RegisterLibFunc(&lib.getCString, handle, "CFStringGetCString")
	cfLib = lib
	return lib, nil
}

// releaseCF releases a CFTypeRef. CoreAudio's string copies are owned by the
// caller, so the manager gives each back.
func releaseCF(ref uintptr) {
	if ref == 0 || cfHandle == 0 {
		return
	}
	var release func(ref uintptr)
	purego.RegisterLibFunc(&release, cfHandle, "CFRelease")
	release(ref)
}
