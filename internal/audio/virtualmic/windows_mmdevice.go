//go:build windows

package virtualmic

import (
	"fmt"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// IMMDeviceEnumerator and friends, bound by hand: package windows ships no
// MMDevice API, and cgo is not an option (GOAL §3.1).
//
// Every interface here is a COM vtable: the first three slots are IUnknown's,
// then the interface's own methods in declaration order. The structs below
// mirror those orders exactly, so a call through slot N reaches the method
// the header names.

var (
	clsidMMDeviceEnumerator = makeGUID(0xBCDE0395, 0xE52F, 0x467C, 0x8E, 0x3D, 0xC4, 0x57, 0x92, 0x91, 0x69, 0x2E)
	iidIMMDeviceEnumerator  = makeGUID(0xA95664D2, 0x9614, 0x4F35, 0xA7, 0x46, 0xDE, 0x8D, 0xB6, 0x36, 0x17, 0xE6)
	pkeyDeviceFriendlyName  = propertyKey{
		fmtid: makeGUID(0xA45C254E, 0xDF1C, 0x4EFD, 0x80, 0x20, 0x67, 0xD1, 0x46, 0xA8, 0x50, 0xE0),
		pid:   14,
	}
)

// deviceStateActive is DEVICE_STATE_ACTIVE: the endpoint is plugged in and
// enabled, which is what "installed" means to a user.
const deviceStateActive = 0x00000001

// coInitialize once per thread is COM's rule; the manager is called from the
// UI's main thread and from its install goroutine, so it initializes each.
var comOnce sync.Once

func initCOM() error {
	var err error
	comOnce.Do(func() {
		// COINIT_APARTMENTTHREADED = 2. S_FALSE (already initialized on this
		// thread) is success.
		hr, _, _ := procCoInitializeEx.Call(0, 2)
		if int32(hr) != 0 && int32(hr) != 1 {
			err = fmt.Errorf("virtualmic: CoInitializeEx returned 0x%08x", uint32(hr))
		}
	})
	return err
}

// deviceEnumerator is an IMMDeviceEnumerator.
type deviceEnumerator struct{ vtbl *deviceEnumeratorVtbl }

type deviceEnumeratorVtbl struct {
	queryInterface uintptr
	addRef         uintptr
	release        uintptr
	// EnumAudioEndpoints(dataFlow DWORD, dwStateMask DWORD, **IMMDeviceCollection)
	enumAudioEndpoints uintptr
	// GetDefaultAudioEndpoint(dataFlow DWORD, role DWORD, **IMMDevice)
	getDefaultAudioEndpoint uintptr
	// GetDevice(id LPCWSTR, **IMMDevice)
	getDevice          uintptr
	registerCallback   uintptr
	unregisterCallback uintptr
}

func newDeviceEnumerator() (*deviceEnumerator, error) {
	if err := initCOM(); err != nil {
		return nil, err
	}
	var obj unsafe.Pointer
	if hr := coCreateInstance(&clsidMMDeviceEnumerator, nil, clsctxAll, &iidIMMDeviceEnumerator, &obj); hr != 0 || obj == nil {
		return nil, fmt.Errorf("virtualmic: no device enumerator (0x%08x)", uint32(hr))
	}
	return (*deviceEnumerator)(obj), nil
}

func (e *deviceEnumerator) Release() { releaseAt(e.vtbl.release, unsafe.Pointer(e)) }

// endpoints lists the active endpoints of a flow.
func (e *deviceEnumerator) endpoints(flow int) ([]endpoint, error) {
	var coll unsafe.Pointer
	if hr := callAt(e.vtbl.enumAudioEndpoints, unsafe.Pointer(e), uintptr(flow), deviceStateActive, uintptr(unsafe.Pointer(&coll))); hr != 0 || coll == nil {
		return nil, fmt.Errorf("virtualmic: enumerate endpoints (0x%08x)", uint32(hr))
	}
	collection := (*deviceCollection)(coll)
	defer collection.Release()

	count, err := collection.count()
	if err != nil {
		return nil, err
	}
	out := make([]endpoint, 0, count)
	for i := 0; i < count; i++ {
		dev, err := collection.item(i)
		if err != nil {
			continue
		}
		ep, err := dev.describe()
		dev.Release()
		if err != nil {
			continue
		}
		out = append(out, ep)
	}
	return out, nil
}

// defaultEndpoint returns the default endpoint ID of a flow, for the console
// role.
func (e *deviceEnumerator) defaultEndpoint(flow int) (string, error) {
	var dev unsafe.Pointer
	if hr := callAt(e.vtbl.getDefaultAudioEndpoint, unsafe.Pointer(e), uintptr(flow), 0, uintptr(unsafe.Pointer(&dev))); hr != 0 || dev == nil {
		return "", fmt.Errorf("virtualmic: default endpoint (0x%08x)", uint32(hr))
	}
	d := (*device)(dev)
	defer d.Release()
	return d.id()
}

// deviceCollection is an IMMDeviceCollection.
type deviceCollection struct{ vtbl *deviceCollectionVtbl }

type deviceCollectionVtbl struct {
	queryInterface uintptr
	addRef         uintptr
	release        uintptr
	// GetCount(*UINT)
	getCount uintptr
	// Item(UINT, **IMMDevice)
	item uintptr
}

func (c *deviceCollection) Release() { releaseAt(c.vtbl.release, unsafe.Pointer(c)) }

func (c *deviceCollection) count() (int, error) {
	var n uint32
	if hr := callAt(c.vtbl.getCount, unsafe.Pointer(c), uintptr(unsafe.Pointer(&n))); hr != 0 {
		return 0, fmt.Errorf("virtualmic: endpoint count (0x%08x)", uint32(hr))
	}
	return int(n), nil
}

func (c *deviceCollection) item(i int) (*device, error) {
	var dev unsafe.Pointer
	if hr := callAt(c.vtbl.item, unsafe.Pointer(c), uintptr(i), uintptr(unsafe.Pointer(&dev))); hr != 0 || dev == nil {
		return nil, fmt.Errorf("virtualmic: endpoint %d (0x%08x)", i, uint32(hr))
	}
	return (*device)(dev), nil
}

// device is an IMMDevice.
type device struct{ vtbl *deviceVtbl }

type deviceVtbl struct {
	queryInterface uintptr
	addRef         uintptr
	release        uintptr
	activate       uintptr
	// OpenPropertyStore(DWORD stgmAccess, **IPropertyStore)
	openPropertyStore uintptr
	// GetId(**LPWSTR)
	getID uintptr
	// GetState(*DWORD)
	getState uintptr
}

func (d *device) Release() { releaseAt(d.vtbl.release, unsafe.Pointer(d)) }

// id returns the endpoint's stable ID, which is what the settings remember.
func (d *device) id() (string, error) {
	var p *uint16
	if hr := callAt(d.vtbl.getID, unsafe.Pointer(d), uintptr(unsafe.Pointer(&p))); hr != 0 || p == nil {
		return "", fmt.Errorf("virtualmic: endpoint id (0x%08x)", uint32(hr))
	}
	defer coTaskMemFree(unsafe.Pointer(p))
	return syscall.UTF16ToString(unsafe.Slice(p, 1024)), nil
}

// describe returns the endpoint's ID and its display name.
func (d *device) describe() (endpoint, error) {
	id, err := d.id()
	if err != nil {
		return endpoint{}, err
	}
	name, err := d.friendlyName()
	if err != nil {
		// A device without a readable name is still a device; show its ID.
		name = id
	}
	return endpoint{id: id, name: name}, nil
}

// friendlyName reads PKEY_Device_FriendlyName through IPropertyStore.
func (d *device) friendlyName() (string, error) {
	var store unsafe.Pointer
	// STGM_READ = 0
	if hr := callAt(d.vtbl.openPropertyStore, unsafe.Pointer(d), 0, uintptr(unsafe.Pointer(&store))); hr != 0 || store == nil {
		return "", fmt.Errorf("virtualmic: property store (0x%08x)", uint32(hr))
	}
	s := (*propertyStore)(store)
	defer s.Release()

	var value propVariant
	if hr := callAt(s.vtbl.getValue, unsafe.Pointer(s), uintptr(unsafe.Pointer(&pkeyDeviceFriendlyName)), uintptr(unsafe.Pointer(&value))); hr != 0 {
		return "", fmt.Errorf("virtualmic: friendly name (0x%08x)", uint32(hr))
	}
	defer propVariantClear(&value)
	if value.vt != vtLPWSTR || value.pointer == 0 {
		return "", fmt.Errorf("virtualmic: friendly name is not a string")
	}
	p := (*uint16)(unsafe.Pointer(value.pointer))
	defer coTaskMemFree(unsafe.Pointer(value.pointer))
	return syscall.UTF16ToString(unsafe.Slice(p, 512)), nil
}

// propertyStore is an IPropertyStore.
type propertyStore struct{ vtbl *propertyStoreVtbl }

type propertyStoreVtbl struct {
	queryInterface uintptr
	addRef         uintptr
	release        uintptr
	getCount       uintptr
	getAt          uintptr
	// GetValue(REFPROPERTYKEY, *PROPVARIANT)
	getValue uintptr
	setValue uintptr
	commit   uintptr
}

func (s *propertyStore) Release() { releaseAt(s.vtbl.release, unsafe.Pointer(s)) }

// propertyKey mirrors PROPERTYKEY: a GUID and a property ID.
type propertyKey struct {
	fmtid windows.GUID
	pid   uint32
}

// propVariant is the head of PROPVARIANT, all the manager reads: the type
// tag and the value for VT_LPWSTR. PROPVARIANT's payload sits at offset 8 on
// 64-bit Windows, after the tag and three reserved words.
type propVariant struct {
	vt       uint16
	reserved [3]uint16
	pointer  uintptr
}

// VT_LPWSTR is PROPVARIANT's wide-string type tag.
const vtLPWSTR = 31

var (
	ole32DLL             = syscall.NewLazyDLL("ole32.dll")
	procPropVariantClear = ole32DLL.NewProc("PropVariantClear")
	procCoTaskMemFree    = ole32DLL.NewProc("CoTaskMemFree")
)

func propVariantClear(v *propVariant) {
	if v == nil {
		return
	}
	procPropVariantClear.Call(uintptr(unsafe.Pointer(v)))
}

func coTaskMemFree(p unsafe.Pointer) {
	if p == nil {
		return
	}
	procCoTaskMemFree.Call(uintptr(p))
}

// makeGUID builds a windows.GUID from its parts, so the identifiers above
// read like the headers they came from.
func makeGUID(d1 uint32, d2, d3 uint16, d4 ...byte) windows.GUID {
	var g windows.GUID
	g.Data1, g.Data2, g.Data3 = d1, d2, d3
	copy(g.Data4[:], d4)
	return g
}
