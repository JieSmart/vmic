package dsp

import (
	"fmt"
	"os"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

// Opus settings the specs name (Spec 02 §2.6). They are Opus's own constants,
// repeated here so the call sites read as the spec does.
const (
	opusApplicationVoIP = 2048 // OPUS_APPLICATION_VOIP
	opusSignalVoice     = 3001 // OPUS_SIGNAL_VOICE

	// DefaultBitrateBPS is 48kbps in VoIP mode, the spec's default; the UI
	// offers 32–64.
	DefaultBitrateBPS = 48000
	// MaxPacketBytes is Opus's own bound for one packet at any frame size.
	MaxPacketBytes = 4000
)

// Encoder encodes 20ms frames of mono float32 into Opus packets, with in-band
// FEC for loss recovery and optional DTX for silence (Spec 02 §2.6).
type Encoder struct {
	mu   sync.Mutex
	enc  uintptr
	wrap *opusLib
	// out is the packet buffer; Encode returns a slice of it valid until the
	// next call.
	out        []byte
	frameBytes int // Opus's requested frame size in bytes of input
	closed     bool
}

// Decoder decodes Opus packets back to 20ms frames, and recovers a lost frame
// through FEC or PLC.
type Decoder struct {
	mu     sync.Mutex
	dec    uintptr
	wrap   *opusLib
	pcm    []float32
	closed bool
}

// opusLib is the loaded libopus and its wrapper, shared.
//
// The pointers are unsafe.Pointer rather than *float32 or *byte: purego
// registers a function's first argument types, and a typed pointer reads as a
// different register class than the C signature's plain pointer.
type opusLib struct {
	encoderCreate  func(sampleRate int32, channels int32, application int32, err *int32) uintptr
	encoderDestroy func(enc uintptr)
	encodeFloat    func(enc uintptr, pcm unsafe.Pointer, frameSize int32, data unsafe.Pointer, maxBytes int32) int32
	decoderCreate  func(sampleRate int32, channels int32, err *int32) uintptr
	decoderDestroy func(dec uintptr)
	decodeFloat    func(dec uintptr, data unsafe.Pointer, dataLen int32, pcm unsafe.Pointer, frameSize int32, decodeFEC int32) int32
	// Controls, through the fixed-arity wrapper (Spec 01 §4.1): purego cannot
	// call Opus's variadic opus_encoder_ctl on arm64.
	setBitrate     func(enc uintptr, bitrate int32) int32
	setSignal      func(enc uintptr, signal int32) int32
	setInbandFEC   func(enc uintptr, enabled int32) int32
	setPacketLoss  func(enc uintptr, perc int32) int32
	setDTX         func(enc uintptr, enabled int32) int32
	setComplexity  func(enc uintptr, complexity int32) int32
	encoderReset   func(enc uintptr) int32
	decoderReset   func(dec uintptr) int32
}

var (
	opusOnce sync.Once
	opusRef  *opusLib
	opusErr  error
)

// loadOpus opens libopus and, if it is there, the wrapper. A build without the
// wrapper still encodes, just without the tuned controls, which is a degraded
// but working path rather than a failure.
func loadOpus() (*opusLib, error) {
	opusOnce.Do(func() {
		opusPath, err := libraryPath(opusName)
		if err != nil {
			opusErr = err
			return
		}
		if _, statErr := os.Stat(opusPath); statErr != nil {
			opusErr = fmt.Errorf("dsp: %s is missing: %w", opusName, statErr)
			return
		}
		lib := &opusLib{}
		if err := bindOpus(lib, opusPath); err != nil {
			opusErr = err
			return
		}
		// The wrapper is optional.
		if wrapPath, err := libraryPath(wrapName); err == nil && fileExists(wrapPath) {
			bindWrap(lib, wrapPath)
		}
		opusRef = lib
	})
	return opusRef, opusErr
}

func bindOpus(lib *opusLib, path string) error {
	handle, err := openLib(path)
	if err != nil {
		return fmt.Errorf("dsp: load %s: %w", path, err)
	}
	purego.RegisterLibFunc(&lib.encoderCreate, handle, "opus_encoder_create")
	purego.RegisterLibFunc(&lib.encoderDestroy, handle, "opus_encoder_destroy")
	purego.RegisterLibFunc(&lib.encodeFloat, handle, "opus_encode_float")
	purego.RegisterLibFunc(&lib.decoderCreate, handle, "opus_decoder_create")
	purego.RegisterLibFunc(&lib.decoderDestroy, handle, "opus_decoder_destroy")
	purego.RegisterLibFunc(&lib.decodeFloat, handle, "opus_decode_float")
	return nil
}

// bindWrap binds the fixed-arity controls, silently: a missing symbol leaves
// that control unused rather than failing the whole load.
func bindWrap(lib *opusLib, path string) {
	handle, err := openLib(path)
	if err != nil {
		return
	}
	tryBind := func(fn any, name string) {
		// purego panics on a missing symbol, which a wrapper built for an
		// older spec will have; recover so the codec still works.
		defer func() { _ = recover() }()
		purego.RegisterLibFunc(fn, handle, name)
	}
	tryBind(&lib.setBitrate, "vmic_opus_set_bitrate")
	tryBind(&lib.setSignal, "vmic_opus_set_signal")
	tryBind(&lib.setInbandFEC, "vmic_opus_set_inband_fec")
	tryBind(&lib.setPacketLoss, "vmic_opus_set_packet_loss_perc")
	tryBind(&lib.setDTX, "vmic_opus_set_dtx")
	tryBind(&lib.setComplexity, "vmic_opus_set_complexity")
	tryBind(&lib.encoderReset, "vmic_opus_encoder_reset")
	tryBind(&lib.decoderReset, "vmic_opus_decoder_reset")
}

// OpusStatus reports whether the codec can run, and why not.
func OpusStatus() (bool, string) {
	if _, err := loadOpus(); err != nil {
		return false, err.Error()
	}
	return true, ""
}

// EncoderOptions are the transmit settings.
type EncoderOptions struct {
	BitrateBPS int  // 32000..64000; 0 uses DefaultBitrateBPS
	FEC        bool // in-band forward error correction
	DTX        bool // discontinuous transmission for silence
	Complexity int  // 0..10; 0 uses 5
}

// NewEncoder creates an Opus encoder for 48kHz mono VoIP.
func NewEncoder(opts EncoderOptions) (*Encoder, error) {
	lib, err := loadOpus()
	if err != nil {
		return nil, err
	}
	var opusErrCode int32
	enc := lib.encoderCreate(48000, 1, opusApplicationVoIP, &opusErrCode)
	if enc == 0 || opusErrCode != 0 {
		return nil, fmt.Errorf("dsp: opus_encoder_create failed with %d", opusErrCode)
	}
	e := &Encoder{
		enc:        enc,
		wrap:       lib,
		out:        make([]byte, MaxPacketBytes),
		frameBytes: 960 * 4, // 20ms of float32 mono
	}
	// The controls are best-effort: if the wrapper is missing, Opus's defaults
	// (48kHz mono VoIP, no FEC) apply and the stream still works.
	bitrate := opts.BitrateBPS
	if bitrate == 0 {
		bitrate = DefaultBitrateBPS
	}
	e.applyControls(bitrate, opts)
	return e, nil
}

func (e *Encoder) applyControls(bitrate int, opts EncoderOptions) {
	lib := e.wrap
	if lib.setBitrate != nil {
		lib.setBitrate(e.enc, int32(bitrate))
	}
	if lib.setSignal != nil {
		lib.setSignal(e.enc, opusSignalVoice)
	}
	if lib.setInbandFEC != nil {
		lib.setInbandFEC(e.enc, bool32(opts.FEC))
	}
	if lib.setPacketLoss != nil {
		lib.setPacketLoss(e.enc, 5)
	}
	if lib.setDTX != nil {
		lib.setDTX(e.enc, bool32(opts.DTX))
	}
	if lib.setComplexity != nil {
		complexity := opts.Complexity
		if complexity == 0 {
			complexity = 5
		}
		lib.setComplexity(e.enc, int32(complexity))
	}
}

func bool32(b bool) int32 {
	if b {
		return 1
	}
	return 0
}

// SetBitrate changes the bitrate on a live encoder, for the UI's slider.
func (e *Encoder) SetBitrate(bps int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.wrap.setBitrate != nil && !e.closed {
		e.wrap.setBitrate(e.enc, int32(bps))
	}
}

// Encode turns one 20ms frame (960 samples) into an Opus packet.
//
// The returned slice is the encoder's own buffer, valid until the next Encode;
// the transport copies it into the RTP packet it sends.
func (e *Encoder) Encode(pcm []float32) ([]byte, error) {
	if len(pcm) != 960 {
		return nil, fmt.Errorf("dsp: Opus encodes 960 samples, got %d", len(pcm))
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, fmt.Errorf("dsp: encoder is closed")
	}
	n := e.wrap.encodeFloat(e.enc, unsafe.Pointer(&pcm[0]), 960, unsafe.Pointer(&e.out[0]), int32(len(e.out)))
	if n < 0 {
		return nil, fmt.Errorf("dsp: opus_encode_float failed with %d", n)
	}
	return e.out[:n], nil
}

// Close releases the encoder.
func (e *Encoder) Close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return
	}
	e.wrap.encoderDestroy(e.enc)
	e.enc = 0
	e.closed = true
}

// NewDecoder creates an Opus decoder for 48kHz mono.
func NewDecoder() (*Decoder, error) {
	lib, err := loadOpus()
	if err != nil {
		return nil, err
	}
	var opusErrCode int32
	dec := lib.decoderCreate(48000, 1, &opusErrCode)
	if dec == 0 || opusErrCode != 0 {
		return nil, fmt.Errorf("dsp: opus_decoder_create failed with %d", opusErrCode)
	}
	return &Decoder{dec: dec, wrap: lib, pcm: make([]float32, 960)}, nil
}

// Decode turns a packet into 960 samples.
//
// The returned slice is the decoder's own buffer, valid until the next call.
func (d *Decoder) Decode(packet []byte, fec bool) ([]float32, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil, fmt.Errorf("dsp: decoder is closed")
	}
	if len(packet) == 0 {
		// Opus's PLC: an empty packet asks it to conceal a lost frame.
		return d.decodeLocked(nil, 0, fec)
	}
	return d.decodeLocked(unsafe.Pointer(&packet[0]), int32(len(packet)), fec)
}

// Conceal recovers a frame lost in transit, from the next packet via FEC when
// one is available, or from the decoder's own PLC otherwise (Spec 02 §3.1).
func (d *Decoder) Conceal(nextPacket []byte, fec bool) ([]float32, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil, fmt.Errorf("dsp: decoder is closed")
	}
	if fec && len(nextPacket) > 0 {
		return d.decodeLocked(unsafe.Pointer(&nextPacket[0]), int32(len(nextPacket)), true)
	}
	return d.decodeLocked(nil, 0, false)
}

func (d *Decoder) decodeLocked(data unsafe.Pointer, length int32, fec bool) ([]float32, error) {
	n := d.wrap.decodeFloat(d.dec, data, length, unsafe.Pointer(&d.pcm[0]), 960, bool32(fec))
	if n < 0 {
		return nil, fmt.Errorf("dsp: opus_decode_float failed with %d", n)
	}
	return d.pcm[:n], nil
}

// Reset forgets the decoder's state, for a stream that restarts.
func (d *Decoder) Reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.wrap.decoderReset != nil && !d.closed {
		d.wrap.decoderReset(d.dec)
	}
}

// Close releases the decoder.
func (d *Decoder) Close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return
	}
	d.wrap.decoderDestroy(d.dec)
	d.dec = 0
	d.closed = true
}
