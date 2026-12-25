//go:build windows

package playback

import (
	"fmt"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The COM plumbing of the WASAPI renderer.
//
// Every COM object begins with a pointer to its vtable, and a vtable is an array
// of function pointers whose order is fixed by the interface's declaration. So
// a method is reached by reading the vtable and indexing it; the slot numbers
// here are the declaration order in audioclient.h, with IUnknown's Three first.

// Vtable slots of the interfaces this file uses.
const (
	slotRelease = 2 // IUnknown::Release on every interface

	// IMMDevice: IUnknown, Activate, OpenPropertyStore, GetId, GetState.
	slotDeviceActivate = 3

	// IAudioClient: IUnknown, Initialize, GetBufferSize, GetStreamLatency,
	// GetCurrentPadding, IsFormatSupported, GetMixFormat, GetDevicePeriod,
	// Start, Stop, Reset, SetEventHandle, GetService.
	slotAudioClientInitialize   = 3
	slotAudioClientBufferSize   = 4
	slotAudioClientPadding      = 6
	slotAudioClientMixFormat    = 8
	slotAudioClientStart        = 10
	slotAudioClientStop         = 11
	slotAudioClientSetEvent     = 13
	slotAudioClientGetService   = 14

	// IAudioRenderClient: IUnknown, GetBuffer, ReleaseBuffer.
	slotRenderGetBuffer     = 3
	slotRenderReleaseBuffer = 4

	// IMMDeviceEnumerator: IUnknown, EnumAudioEndpoints,
	// GetDefaultAudioEndpoint, GetDevice, Register…, Unregister….
	slotEnumeratorGetDevice = 5
)

// vtableOf reads an object's vtable pointer.
func vtableOf(obj unsafe.Pointer) uintptr {
	if obj == nil {
		return 0
	}
	return *(*uintptr)(obj)
}

// methodAt is the function pointer in slot n of obj's vtable.
func methodAt(obj unsafe.Pointer, slot int) uintptr {
	vtbl := vtableOf(obj)
	if vtbl == 0 {
		return 0
	}
	return *(*uintptr)(unsafe.Pointer(vtbl + uintptr(slot)*unsafe.Sizeof(uintptr(0))))
}

// releaseCOM calls IUnknown::Release on obj, the one method every interface
// shares.
func releaseCOM(obj unsafe.Pointer) {
	if obj == nil {
		return
	}
	fn := methodAt(obj, slotRelease)
	if fn != 0 {
		syscall.SyscallN(fn, uintptr(obj))
	}
}

// callMethod calls slot of obj with the given arguments.
func callMethod(obj unsafe.Pointer, slot int, args ...uintptr) int32 {
	fn := methodAt(obj, slot)
	if fn == 0 {
		return -1
	}
	all := make([]uintptr, 0, len(args)+1)
	all = append(all, uintptr(obj))
	all = append(all, args...)
	r, _, _ := syscall.SyscallN(fn, all...)
	return int32(r)
}

// renderClientGetBufferFn and renderClientReleaseBufferFn are slot calls with
// names that read at the call sites in sink_windows.go.
func renderClientGetBufferFn(obj unsafe.Pointer, frames uintptr, out *unsafe.Pointer) int32 {
	return callMethod(obj, slotRenderGetBuffer, frames, uintptr(unsafe.Pointer(out)))
}

func renderClientReleaseBufferFn(obj unsafe.Pointer, frames uintptr, flags uintptr) int32 {
	return callMethod(obj, slotRenderReleaseBuffer, frames, flags)
}

// initCOM initializes COM on the calling thread once.
var comOnce sync.Once
var comErr error

func initCOM() error {
	comOnce.Do(func() {
		ole32 := windows.NewLazySystemDLL("ole32.dll")
		proc := ole32.NewProc("CoInitializeEx")
		// COINIT_APARTMENTTHREADED = 2; S_FALSE (1) means already initialized.
		hr, _, _ := proc.Call(0, 2)
		if int32(hr) != 0 && int32(hr) != 1 {
			comErr = fmt.Errorf("playback: CoInitializeEx returned 0x%08x", uint32(hr))
		}
	})
	return comErr
}

// openDevice returns the IMMDevice of the endpoint with the given ID.
func openDevice(deviceID string) (unsafe.Pointer, error) {
	var enum unsafe.Pointer
	if hr := callCoCreateInstance(&clsidMMDeviceEnumerator, nil, clsctxAll, &iidIMMDeviceEnumerator, &enum); hr != 0 || enum == nil {
		return nil, fmt.Errorf("playback: no device enumerator (0x%08x)", uint32(hr))
	}
	defer releaseCOM(enum)

	id, err := windows.UTF16PtrFromString(deviceID)
	if err != nil {
		return nil, err
	}
	var dev unsafe.Pointer
	if hr := callMethod(enum, slotEnumeratorGetDevice, uintptr(unsafe.Pointer(id)), uintptr(unsafe.Pointer(&dev))); hr != 0 || dev == nil {
		return nil, fmt.Errorf("playback: no endpoint %q (0x%08x)", deviceID, uint32(hr))
	}
	return dev, nil
}

// callCoCreateInstance wraps ole32's CoCreateInstance.
func callCoCreateInstance(clsid, outer *windows.GUID, ctx uint32, iid *windows.GUID, out *unsafe.Pointer) int32 {
	hr, _, _ := procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(clsid)),
		uintptr(unsafe.Pointer(outer)),
		uintptr(ctx),
		uintptr(unsafe.Pointer(iid)),
		uintptr(unsafe.Pointer(out)),
	)
	return int32(hr)
}

// The calls sink_windows.go makes, as functions named after the COM methods.
func audioClientInitializeFn(obj unsafe.Pointer, shareMode, flags uintptr, dur, period uintptr, format unsafe.Pointer, session *windows.GUID) int32 {
	return callMethod(obj, slotAudioClientInitialize, shareMode, flags, dur, period, uintptr(format), uintptr(unsafe.Pointer(session)))
}

func audioClientGetBufferSizeFn(obj unsafe.Pointer, out *uint32) int32 {
	return callMethod(obj, slotAudioClientBufferSize, uintptr(unsafe.Pointer(out)))
}

func audioClientGetCurrentPaddingFn(obj unsafe.Pointer, out *uint32) int32 {
	return callMethod(obj, slotAudioClientPadding, uintptr(unsafe.Pointer(out)))
}

func audioClientGetMixFormatFn(obj unsafe.Pointer, out *unsafe.Pointer) int32 {
	return callMethod(obj, slotAudioClientMixFormat, uintptr(unsafe.Pointer(out)))
}

func audioClientStartFn(obj unsafe.Pointer) int32 { return callMethod(obj, slotAudioClientStart) }
func audioClientStopFn(obj unsafe.Pointer) int32  { return callMethod(obj, slotAudioClientStop) }

func audioClientSetEventHandleFn(obj unsafe.Pointer, event windows.Handle) int32 {
	return callMethod(obj, slotAudioClientSetEvent, uintptr(event))
}

func audioClientGetServiceFn(obj unsafe.Pointer, iid *windows.GUID, out *unsafe.Pointer) int32 {
	return callMethod(obj, slotAudioClientGetService, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(out)))
}

func deviceActivateFn(obj unsafe.Pointer, iid *windows.GUID, ctx uint32, params unsafe.Pointer, out *unsafe.Pointer) int32 {
	return callMethod(obj, slotDeviceActivate, uintptr(unsafe.Pointer(iid)), uintptr(ctx), uintptr(params), uintptr(unsafe.Pointer(out)))
}
