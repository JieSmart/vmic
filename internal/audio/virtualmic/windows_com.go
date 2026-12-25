//go:build windows

package virtualmic

import (
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// WASAPI's endpoint data flow values (MMDeviceAPI.h).
const (
	eRender  = 0
	eCapture = 1
	eAll     = 2
)

// shellExecute's window-shown flag.
const swShowNormal = 1

var (
	ole32   = windows.NewLazySystemDLL("ole32.dll")
	shell32 = windows.NewLazySystemDLL("shell32.dll")

	procCoInitializeEx   = ole32.NewProc("CoInitializeEx")
	procCoCreateInstance = ole32.NewProc("CoCreateInstance")
	procShellExecuteW    = shell32.NewProc("ShellExecuteW")
)

// coCreateInstance is ole32's, wrapped so the callers read as Go.
func coCreateInstance(clsid, unkOuter *windows.GUID, ctx uint32, iid *windows.GUID, out *unsafe.Pointer) int32 {
	hr, _, _ := procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(clsid)),
		uintptr(unsafe.Pointer(unkOuter)),
		uintptr(ctx),
		uintptr(unsafe.Pointer(iid)),
		uintptr(unsafe.Pointer(out)),
	)
	return int32(hr)
}

// releaseAt calls a COM object's Release through its vtable.
func releaseAt(fn uintptr, obj unsafe.Pointer) {
	if fn == 0 {
		return
	}
	syscall.SyscallN(fn, uintptr(obj))
}

// callAt calls a COM method through a vtable slot, with the object as its
// first argument.
func callAt(fn uintptr, obj unsafe.Pointer, args ...uintptr) int32 {
	all := make([]uintptr, 0, len(args)+1)
	all = append(all, uintptr(obj))
	all = append(all, args...)
	r, _, _ := syscall.SyscallN(fn, all...)
	return int32(r)
}

// shellExecute runs a program under a verb, elevating for "runas".
func shellExecute(hwnd uintptr, verb, file, params, dir *uint16, show int32) error {
	r, _, err := procShellExecuteW.Call(
		hwnd,
		uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(file)),
		uintptr(unsafe.Pointer(params)),
		uintptr(unsafe.Pointer(dir)),
		uintptr(show),
	)
	// ShellExecuteW returns > 32 on success, an error code below it.
	if r <= 32 {
		if err != syscall.Errno(0) {
			return fmt.Errorf("ShellExecuteW returned %d: %w", r, err)
		}
		return fmt.Errorf("ShellExecuteW returned %d", r)
	}
	return nil
}

// endpoint is one enumerated device: its stable ID and display name.
type endpoint struct {
	id   string
	name string
}

// findEndpoint returns the ID of the endpoint whose name contains want, or ""
// when there is none.
func findEndpoint(want string, flow int) (string, error) {
	eps, err := enumerateEndpoints(flow)
	if err != nil {
		return "", err
	}
	for _, e := range eps {
		if containsFold(e.name, want) {
			return e.id, nil
		}
	}
	return "", nil
}

// defaultEndpointID returns the current default endpoint of a flow, as the
// console role's.
func defaultEndpointID(flow int) (string, error) {
	enum, err := newDeviceEnumerator()
	if err != nil {
		return "", err
	}
	defer enum.Release()
	return enum.defaultEndpoint(flow)
}

// enumerateEndpoints lists the active endpoints of a flow.
func enumerateEndpoints(flow int) ([]endpoint, error) {
	enum, err := newDeviceEnumerator()
	if err != nil {
		return nil, err
	}
	defer enum.Release()
	return enum.endpoints(flow)
}

// containsFold is a case-insensitive substring test, as the endpoint names are
// localized capitalizations of the same words.
func containsFold(haystack, needle string) bool {
	if len(needle) == 0 {
		return true
	}
	h, n := []rune(haystack), []rune(needle)
	for i := 0; i+len(n) <= len(h); i++ {
		match := true
		for j := range n {
			if lower(h[i+j]) != lower(n[j]) {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func lower(r rune) rune {
	if r >= 'A' && r <= 'Z' {
		return r + ('a' - 'A')
	}
	return r
}
