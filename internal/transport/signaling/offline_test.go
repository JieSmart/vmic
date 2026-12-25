package signaling

import (
	"encoding/json"
	"strings"
	"testing"
)

// Spec 06 §1: the offline Full SDP code round-trips, and survives the way a
// pasted code actually arrives (wrapped, with whitespace).
func TestOfflineCodeRoundTrip(t *testing.T) {
	const sdp = "v=0\r\no=- 4611731400430051336 2 IN IP4 127.0.0.1\r\n" +
		"a=candidate:1 1 udp 2130706431 192.168.1.9 5000 typ host\r\n" +
		"a=fingerprint:sha-256 AB:CD:EF:01:23:45\r\n"
	in := OfflineCode{SDP: sdp, DeviceName: "Jie's Windows", Role: RoleSender}

	code, err := EncodeOffline(in)
	if err != nil {
		t.Fatalf("EncodeOffline: %v", err)
	}
	if strings.ContainsAny(code, "+/=") {
		t.Errorf("the code is not url-safe base64: %q", code)
	}

	out, err := DecodeOffline(code)
	if err != nil {
		t.Fatalf("DecodeOffline: %v", err)
	}
	if out.SDP != sdp {
		t.Errorf("the SDP changed on the round trip")
	}
	if out.DeviceName != in.DeviceName || out.Role != in.Role || out.Version != offlineCodeVersion {
		t.Errorf("decoded %+v", out)
	}
}

func TestOfflineCodeToleratesWrapping(t *testing.T) {
	code, err := EncodeOffline(OfflineCode{SDP: "v=0\r\n", DeviceName: "Mac"})
	if err != nil {
		t.Fatal(err)
	}
	// Break it into 40-character lines, as a chat window would.
	var wrapped strings.Builder
	for i, r := range code {
		if i > 0 && i%40 == 0 {
			wrapped.WriteByte('\n')
		}
		wrapped.WriteRune(r)
	}
	out, err := DecodeOffline(wrapped.String())
	if err != nil {
		t.Fatalf("a wrapped code did not decode: %v", err)
	}
	if out.DeviceName != "Mac" {
		t.Errorf("decoded %+v", out)
	}
	// Leading and trailing whitespace too.
	if _, err := DecodeOffline("  \n\t" + code + " \n"); err != nil {
		t.Errorf("surrounding whitespace broke it: %v", err)
	}
}

func TestOfflineCodeRejectsGarbage(t *testing.T) {
	cases := map[string]string{
		"empty":       "",
		"not base64":  "!!!not base64!!!",
		"not gzip":    "aGVsbG8gd29ybGQ",       // "hello world", base64url, no gzip
		"not json":    mustEncodeRaw(t, []byte("this is not json")),
		"no sdp":      mustEncodeJSON(t, OfflineCode{DeviceName: "x"}),
		"wrong vers":  mustEncodeJSON(t, OfflineCode{SDP: "v=0", Version: 99}),
	}
	for name, code := range cases {
		if _, err := DecodeOffline(code); err == nil {
			t.Errorf("%s: decoded without an error", name)
		}
	}
}

// mustEncodeRaw gzips raw and base64url-encodes it, for a body that is not the
// expected JSON.
func mustEncodeRaw(t *testing.T, raw []byte) string {
	t.Helper()
	code, err := encodeCompressed(raw)
	if err != nil {
		t.Fatal(err)
	}
	return code
}

// mustEncodeJSON compresses a struct the reader will still reject on its fields.
func mustEncodeJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return mustEncodeRaw(t, raw)
}
