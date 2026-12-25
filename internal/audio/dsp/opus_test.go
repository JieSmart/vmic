package dsp

import (
	"math"
	"path/filepath"
	"runtime"
	"testing"
)

// testResources points the loader at the repository's resources directory, so
// the tests exercise the real libraries when they have been staged. When they
// have not, the tests that need them skip with a reason rather than failing a
// checkout that has not built C yet.
func testResources(t *testing.T) {
	t.Helper()
	if ResourceRoot() != "" {
		return
	}
	_, file, _, _ := runtime.Caller(0)
	root := filepath.Join(filepath.Dir(file), "..", "..", "..", "resources")
	SetResourceRoot(root)
}

// requireOpus skips a test when libopus has not been staged.
func requireOpus(t *testing.T) {
	t.Helper()
	testResources(t)
	if ok, reason := OpusStatus(); !ok {
		t.Skipf("libopus is not staged: %s", reason)
	}
}

func requireRNNoise(t *testing.T) {
	t.Helper()
	testResources(t)
	if ok, reason := Available(); !ok {
		t.Skipf("librnnoise is not staged: %s", reason)
	}
}

// sine makes n samples of a sine at freq with amplitude amp.
func sine(n int, freq, amp float64) []float32 {
	out := make([]float32, n)
	for i := range out {
		out[i] = float32(amp * math.Sin(2*math.Pi*freq*float64(i)/48000))
	}
	return out
}

// finite reports whether every sample is a real number: a NaN or an infinity
// reaching a DAC is a click or a loud pop.
func finite(pcm []float32) bool {
	for _, s := range pcm {
		f := float64(s)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return false
		}
	}
	return true
}

// Spec 06 §1 "DSP 管线": Opus encodes and decodes a tone, the compressed size
// is plausible, and the round trip is stable.
func TestOpusRoundTrip(t *testing.T) {
	requireOpus(t)
	enc, err := NewEncoder(EncoderOptions{BitrateBPS: 48000, FEC: true, DTX: false})
	if err != nil {
		t.Fatalf("NewEncoder: %v", err)
	}
	defer enc.Close()
	dec, err := NewDecoder()
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}
	defer dec.Close()

	// 10 frames of 20ms each.
	var totalBytes, packets int
	for i := 0; i < 10; i++ {
		pcm := sine(960, 440, 0.3)
		pkt, err := enc.Encode(pcm)
		if err != nil {
			t.Fatalf("Encode frame %d: %v", i, err)
		}
		if len(pkt) == 0 {
			t.Fatalf("frame %d encoded to nothing", i)
		}
		totalBytes += len(pkt)
		packets++

		out, err := dec.Decode(pkt, false)
		if err != nil {
			t.Fatalf("Decode frame %d: %v", i, err)
		}
		if len(out) != 960 {
			t.Fatalf("frame %d decoded to %d samples", i, len(out))
		}
		if !finite(out) {
			t.Fatalf("frame %d decoded to NaN or infinity", i)
		}
	}

	// 20ms of 48kHz float32 mono is 3840 bytes; 48kbps over 200ms is 1200
	// bytes. Anything close to raw means the encoder is not compressing.
	raw := packets * 960 * 4
	if totalBytes >= raw/2 {
		t.Errorf("encoded %d bytes from %d raw: no compression", totalBytes, raw)
	}
	if totalBytes == 0 {
		t.Error("no bytes at all")
	}
}

// A lost frame must be concealed, not crash, whether by FEC from the next
// packet or by the decoder's own PLC.
func TestOpusPacketLossRecovery(t *testing.T) {
	requireOpus(t)
	enc, _ := NewEncoder(EncoderOptions{FEC: true})
	defer enc.Close()
	dec, _ := NewDecoder()
	defer dec.Close()

	first, _ := enc.Encode(sine(960, 440, 0.3))
	second, _ := enc.Encode(sine(960, 440, 0.3))
	if _, err := dec.Decode(first, false); err != nil {
		t.Fatalf("first: %v", err)
	}

	// The frame between first and second is missing; ask for FEC from second.
	recovered, err := dec.Conceal(second, true)
	if err != nil {
		t.Fatalf("Conceal with FEC: %v", err)
	}
	if len(recovered) != 960 || !finite(recovered) {
		t.Errorf("FEC recovered %d samples, finite=%v", len(recovered), finite(recovered))
	}

	// PLC alone, with nothing to recover from.
	plc, err := dec.Decode(nil, false)
	if err != nil {
		t.Fatalf("PLC: %v", err)
	}
	if len(plc) != 960 || !finite(plc) {
		t.Errorf("PLC produced %d samples, finite=%v", len(plc), finite(plc))
	}
}

func TestOpusRejectsWrongFrameSize(t *testing.T) {
	requireOpus(t)
	enc, _ := NewEncoder(EncoderOptions{})
	defer enc.Close()
	if _, err := enc.Encode(make([]float32, 480)); err == nil {
		t.Error("a 10ms frame was accepted where 20ms is required")
	}
}

func TestOpusEncoderCloseIsIdempotent(t *testing.T) {
	requireOpus(t)
	enc, _ := NewEncoder(EncoderOptions{})
	enc.Close()
	enc.Close() // must not double-free
	dec, _ := NewDecoder()
	dec.Close()
	dec.Close()
}
