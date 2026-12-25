package signaling

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Offline connection codes (Spec 04 §1.4): the Full SDP of one side, compressed
// and base64url'd, so two people who cannot reach a relay can still connect by
// pasting text at each other.
//
// The code is a connection, not a secret: it carries the SDP, which includes the
// DTLS fingerprint, so the cryptographic identity is still established by DTLS
// itself. It is, however, bearer-ish - whoever has it can attempt a connection -
// so the PIN and the fingerprint check still apply on the control channel.

// OfflineCode is what an offline code decodes to.
type OfflineCode struct {
	// SDP is the full session description, candidates included.
	SDP string `json:"sdp"`
	// DeviceName is who sent it, so the dialog can say.
	DeviceName string `json:"device_name"`
	// Role is the sender's role, so a code is not pasted in the wrong place.
	Role string `json:"role,omitempty"`
	// Version lets a future change be refused cleanly.
	Version int `json:"v"`
}

// offlineCodeVersion is the format this build writes and reads.
const offlineCodeVersion = 1

// maxCodeBytes bounds what a paste is allowed to decompress to: a small code
// that expands to gigabytes is an attack, not a connection.
const maxCodeBytes = 1 << 20 // 1 MiB

// EncodeOffline makes a connection code: JSON, gzip, base64url.
func EncodeOffline(code OfflineCode) (string, error) {
	code.Version = offlineCodeVersion
	raw, err := json.Marshal(code)
	if err != nil {
		return "", fmt.Errorf("signaling: encode the offline code: %w", err)
	}
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return "", fmt.Errorf("signaling: compress the offline code: %w", err)
	}
	if _, err := zw.Write(raw); err != nil {
		return "", fmt.Errorf("signaling: compress the offline code: %w", err)
	}
	if err := zw.Close(); err != nil {
		return "", fmt.Errorf("signaling: compress the offline code: %w", err)
	}
	// base64url without padding: safe to paste anywhere, and shorter than the
	// standard alphabet's form.
	return base64.RawURLEncoding.EncodeToString(buf.Bytes()), nil
}

// DecodeOffline reads a connection code back.
//
// It accepts the code with whitespace or newlines in it, because a code pasted
// out of a chat window arrives wrapped.
func DecodeOffline(text string) (OfflineCode, error) {
	cleaned := stripWhitespace(text)
	if cleaned == "" {
		return OfflineCode{}, errors.New("signaling: the connection code is empty")
	}
	raw, err := base64.RawURLEncoding.DecodeString(cleaned)
	if err != nil {
		// Tolerate standard-alphabet base64 too: a code that went through a
		// tool that re-encoded it is still the same code.
		if raw2, err2 := base64.StdEncoding.DecodeString(cleaned); err2 == nil {
			raw = raw2
		} else {
			return OfflineCode{}, fmt.Errorf("signaling: the connection code is not base64: %w", err)
		}
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return OfflineCode{}, fmt.Errorf("signaling: the connection code is not compressed: %w", err)
	}
	defer zr.Close()
	limited := io.LimitReader(zr, maxCodeBytes+1)
	body, err := io.ReadAll(limited)
	if err != nil {
		return OfflineCode{}, fmt.Errorf("signaling: the connection code is truncated: %w", err)
	}
	if len(body) > maxCodeBytes {
		return OfflineCode{}, fmt.Errorf("signaling: the connection code expands past %d bytes", maxCodeBytes)
	}

	var code OfflineCode
	if err := json.Unmarshal(body, &code); err != nil {
		return OfflineCode{}, fmt.Errorf("signaling: the connection code's contents are not valid: %w", err)
	}
	if code.Version != offlineCodeVersion {
		return OfflineCode{}, fmt.Errorf("signaling: the connection code is version %d, this build reads %d", code.Version, offlineCodeVersion)
	}
	if code.SDP == "" {
		return OfflineCode{}, errors.New("signaling: the connection code carries no session description")
	}
	return code, nil
}

// encodeCompressed gzips raw and base64url-encodes it.
func encodeCompressed(raw []byte) (string, error) {
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return "", err
	}
	if _, err := zw.Write(raw); err != nil {
		return "", err
	}
	if err := zw.Close(); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf.Bytes()), nil
}

// stripWhitespace removes spaces and line breaks from a pasted code.
func stripWhitespace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch r {
		case ' ', '\t', '\r', '\n':
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
