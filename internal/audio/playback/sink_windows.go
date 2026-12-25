//go:build windows

package playback

import (
	"fmt"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// WASAPI shared-mode renderer, bound by hand: package windows ships no WASAPI
// and cgo is not an option (GOAL §3.1).
//
// The format is not guessed. Spec 03 §3.3 requires IAudioClient::GetMixFormat
// first, and this sink takes whatever it says: the adapter above already
// handles stereo, and the sink refuses anything else rather than writing noise.

// WASAPI and COM constants.
const (
	// CLSCTX_ALL.
	clsctxAll = 0x17
	// AUDCLNT_SHAREMODE_SHARED.
	shareModeShared = 0
	// AUDCLNT_STREAMFLAGS_EVENTCALLBACK: the client is told when to write.
	streamFlagsEventCallback = 0x00040000
	// WAVEFORMATEX's tag for IEEE float.
	wFormatIEEEFloat = 0x0003
	// AUDCLNT_BUFFERFLAGS_SILENT.
	bufferFlagsSilent = 0x2
	// The reference time unit WASAPI uses: 100ns.
	refTimesPerSecond = 10_000_000
	// bufferDuration100ns is 200ms of buffering, comfortable for a network
	// stream.
	bufferDuration100ns = 2_000_000
)

var (
	clsidMMDeviceEnumerator = makeGUID(0xBCDE0395, 0xE52F, 0x467C, 0x8E, 0x3D, 0xC4, 0x57, 0x92, 0x91, 0x69, 0x2E)
	iidIMMDeviceEnumerator  = makeGUID(0xA95664D2, 0x9614, 0x4F35, 0xA7, 0x46, 0xDE, 0x8D, 0xB6, 0x36, 0x17, 0xE6)
	iidIAudioClient         = makeGUID(0x1CB9AD4C, 0xDBFA, 0x4C32, 0xB1, 0x78, 0xC2, 0xF5, 0x68, 0xA7, 0x03, 0xB2)
	iidIAudioRenderClient   = makeGUID(0xF294ACFC, 0x3146, 0x4483, 0xA7, 0xBF, 0xAD, 0xDC, 0xA7, 0xC2, 0x60, 0xE2)
)

var (
	ole32dll   = windows.NewLazySystemDLL("ole32.dll")
	procCoCreateInstance   = ole32dll.NewProc("CoCreateInstance")
	procCoTaskMemFree      = ole32dll.NewProc("CoTaskMemFree")
)

// makeGUID builds a windows.GUID from its parts, so the identifiers read as the
// headers write them.
func makeGUID(d1 uint32, d2, d3 uint16, d4 ...byte) windows.GUID {
	var g windows.GUID
	g.Data1, g.Data2, g.Data3 = d1, d2, d3
	copy(g.Data4[:], d4)
	return g
}

// wasapiSink is an IAudioClient rendering into a shared-mode device, driven by
// the event WASAPI sets when a buffer is free.
type wasapiSink struct {
	mu     sync.Mutex
	client unsafe.Pointer
	render unsafe.Pointer
	event  windows.Handle
	ch     int
	frames uint32 // the device buffer's capacity in frames
	closed bool
}

// NewVirtualMicSink opens the endpoint whose ID is deviceID ("CABLE Input" on a
// machine with VB-Cable) and starts rendering into it.
func NewVirtualMicSink(deviceID string, channels int) (Sink, error) {
	if err := initCOM(); err != nil {
		return nil, err
	}
	dev, err := openDevice(deviceID)
	if err != nil {
		return nil, err
	}
	defer releaseCOM(dev)

	var client unsafe.Pointer
	if hr := deviceActivateFn(dev, &iidIAudioClient, clsctxAll, nil, &client); hr != 0 || client == nil {
		return nil, fmt.Errorf("playback: Activate(IAudioClient) returned 0x%08x", uint32(hr))
	}

	mix, err := readMixFormat(client)
	if err != nil {
		releaseCOM(client)
		return nil, err
	}
	// Refuse a format the adapter does not produce. Silence would hide the
	// mismatch; an error names it.
	if mix.channels != channels {
		procCoTaskMemFree.Call(uintptr(mix.raw))
		releaseCOM(client)
		return nil, fmt.Errorf("playback: the endpoint wants %d channels, the adapter makes %d", mix.channels, channels)
	}
	// The mix format's memory is the caller's from here on.
	defer procCoTaskMemFree.Call(uintptr(mix.raw))

	// Shared mode, event driven, with a 200ms buffer.
	if hr := audioClientInitializeFn(client, shareModeShared, streamFlagsEventCallback, bufferDuration100ns, 0, mix.raw, nil); hr != 0 {
		releaseCOM(client)
		return nil, fmt.Errorf("playback: Initialize returned 0x%08x", uint32(hr))
	}

	var capacity uint32
	if hr := audioClientGetBufferSizeFn(client, &capacity); hr != 0 {
		releaseCOM(client)
		return nil, fmt.Errorf("playback: GetBufferSize returned 0x%08x", uint32(hr))
	}

	event, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		releaseCOM(client)
		return nil, fmt.Errorf("playback: CreateEvent: %w", err)
	}
	if hr := audioClientSetEventHandleFn(client, event); hr != 0 {
		windows.CloseHandle(event)
		releaseCOM(client)
		return nil, fmt.Errorf("playback: SetEventHandle returned 0x%08x", uint32(hr))
	}

	var render unsafe.Pointer
	if hr := audioClientGetServiceFn(client, &iidIAudioRenderClient, &render); hr != 0 || render == nil {
		windows.CloseHandle(event)
		releaseCOM(client)
		return nil, fmt.Errorf("playback: GetService(IAudioRenderClient) returned 0x%08x", uint32(hr))
	}

	if hr := audioClientStartFn(client); hr != 0 {
		windows.CloseHandle(event)
		releaseCOM(render)
		releaseCOM(client)
		return nil, fmt.Errorf("playback: Start returned 0x%08x", uint32(hr))
	}

	return &wasapiSink{
		client: client,
		render: render,
		event:  event,
		ch:     channels,
		frames: capacity,
	}, nil
}

// Write copies frames into the endpoint's next buffer, filling at most what is
// free. It never waits: a full buffer returns 0, which the caller counts as a
// drop.
func (s *wasapiSink) Write(interleaved []float32, frames int) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.client == nil {
		return 0, ErrMonitorClosed
	}

	var padding uint32
	if hr := audioClientGetCurrentPaddingFn(s.client, &padding); hr != 0 {
		return 0, fmt.Errorf("playback: GetCurrentPadding returned 0x%08x", uint32(hr))
	}
	available := s.frames - padding
	want := uint32(frames)
	if want > available {
		want = available
	}
	if want == 0 {
		return 0, nil
	}

	var dst unsafe.Pointer
	if hr := renderClientGetBufferFn(s.render, uintptr(want), &dst); hr != 0 || dst == nil {
		return 0, fmt.Errorf("playback: GetBuffer returned 0x%08x", uint32(hr))
	}
	// Copy the frames we are writing, leaving the rest of the buffer as WASAPI
	// left it: only `want` frames are committed below.
	n := int(want) * s.ch
	copy(unsafe.Slice((*float32)(dst), n), interleaved[:n])

	if hr := renderClientReleaseBufferFn(s.render, uintptr(want), 0); hr != 0 {
		return 0, fmt.Errorf("playback: ReleaseBuffer returned 0x%08x", uint32(hr))
	}
	return int(want), nil
}

// Channels is the endpoint's channel count.
func (s *wasapiSink) Channels() int { return s.ch }

// Buffered is how many frames the endpoint holds.
func (s *wasapiSink) Buffered() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client == nil {
		return 0
	}
	var padding uint32
	if hr := audioClientGetCurrentPaddingFn(s.client, &padding); hr != 0 {
		return 0
	}
	return int(padding)
}

// Close stops and releases the endpoint.
func (s *wasapiSink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	if s.client != nil {
		audioClientStopFn(s.client)
		releaseCOM(s.render)
		releaseCOM(s.client)
		s.render, s.client = nil, nil
	}
	if s.event != 0 {
		windows.CloseHandle(s.event)
		s.event = 0
	}
	return nil
}

// deviceMixFormat is what GetMixFormat returned, and the raw WAVEFORMATEX the
// COM calls take.
type deviceMixFormat struct {
	channels int
	raw      unsafe.Pointer
}

// readMixFormat asks the endpoint for the format it mixes in.
func readMixFormat(client unsafe.Pointer) (deviceMixFormat, error) {
	var raw unsafe.Pointer
	if hr := audioClientGetMixFormatFn(client, &raw); hr != 0 || raw == nil {
		return deviceMixFormat{}, fmt.Errorf("playback: GetMixFormat returned 0x%08x", uint32(hr))
	}
	// WAVEFORMATEX's first fields: wFormatTag, nChannels, nSamplesPerSec.
	wfx := (*waveFormatEx)(raw)
	if wfx.FormatTag != wFormatIEEEFloat && wfx.FormatTag != 0xFFFE { // 0xFFFE = WAVE_FORMAT_EXTENSIBLE
		procCoTaskMemFree.Call(uintptr(raw))
		return deviceMixFormat{}, fmt.Errorf("playback: the endpoint wants format tag 0x%04x, not float", wfx.FormatTag)
	}
	if int(wfx.Channels) != 2 {
		// The adapter makes stereo; a mono or surround endpoint would need a
		// different adapter, which this build does not claim to have.
		procCoTaskMemFree.Call(uintptr(raw))
		return deviceMixFormat{}, fmt.Errorf("playback: the endpoint has %d channels", wfx.Channels)
	}
	return deviceMixFormat{channels: int(wfx.Channels), raw: raw}, nil
}

// waveFormatEx is WAVEFORMATEX.
type waveFormatEx struct {
	FormatTag      uint16
	Channels       uint16
	SamplesPerSec  uint32
	AvgBytesPerSec uint32
	BlockAlign     uint16
	BitsPerSample  uint16
	CbSize         uint16
}

