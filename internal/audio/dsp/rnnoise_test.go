package dsp

import (
	"math"
	"testing"
)

// Spec 02 §2.4: RNNoise takes 10ms frames scaled to int16 range, returns the
// frame denoised and the speech probability of it. The scaling is the library's
// contract, so a round trip through it must stay finite and in range.
func TestRNNoiseProcessesAFrame(t *testing.T) {
	requireRNNoise(t)

	rn, err := NewRNNoise()
	if err != nil {
		t.Fatalf("NewRNNoise: %v", err)
	}
	defer rn.Close()

	// A tone with noise on it: something a denoiser has an opinion about.
	frame := sine(RNNoiseFrameSamples, 440, 0.3)
	for i := range frame {
		frame[i] += 0.02 * float32(math.Sin(float64(i)*7.3))
	}

	prob := rn.Process(frame)
	if prob < 0 || prob > 1 {
		t.Errorf("speech probability %v is outside 0..1", prob)
	}
	if !finite(frame) {
		t.Error("the denoised frame has a NaN or an infinity")
	}
	for i, s := range frame {
		if s > 1 || s < -1 {
			t.Fatalf("sample %d is %v, outside full scale", i, s)
		}
	}
}

// The probability must be a real judgement, not a constant: speech-like energy
// and silence must not come back identical.
func TestRNNoiseDistinguishesSpeechFromSilence(t *testing.T) {
	requireRNNoise(t)
	rn, err := NewRNNoise()
	if err != nil {
		t.Fatal(err)
	}
	defer rn.Close()

	speech := sine(RNNoiseFrameSamples, 300, 0.5)
	speechProb := rn.Process(speech)

	// Let the filter settle on quiet, as a real stream would.
	silent := make([]float32, RNNoiseFrameSamples)
	var silentProb float32
	for i := 0; i < 10; i++ {
		frame := append([]float32(nil), silent...)
		silentProb = rn.Process(frame)
	}
	if speechProb == silentProb {
		t.Errorf("speech and silence both scored %v", speechProb)
	}
	if speechProb <= silentProb {
		t.Errorf("speech scored %v, silence %v", speechProb, silentProb)
	}
}

func TestRNNoiseRejectsWrongFrameSize(t *testing.T) {
	requireRNNoise(t)
	rn, err := NewRNNoise()
	if err != nil {
		t.Fatal(err)
	}
	defer rn.Close()
	defer func() {
		if recover() == nil {
			t.Error("a 20ms frame was accepted where 10ms is required")
		}
	}()
	rn.Process(make([]float32, 960))
}

func TestRNNoiseCloseIsIdempotent(t *testing.T) {
	requireRNNoise(t)
	rn, err := NewRNNoise()
	if err != nil {
		t.Fatal(err)
	}
	rn.Close()
	rn.Close()
	// Processing after Close is a no-op rather than a use of freed state.
	frame := make([]float32, RNNoiseFrameSamples)
	if prob := rn.Process(frame); prob != 0 {
		t.Errorf("a closed denoiser returned %v", prob)
	}
}
