package config

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"math/big"
)

// NewInstanceID mints the stable per-install identifier the signaling
// protocol uses to tell two clients apart across reconnects, including one
// that was just kicked.
//
// It is a UUIDv4 in the version/variant bits that tools expect, built here
// rather than imported so the identifier keeps working without a dependency.
func NewInstanceID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failing means the OS cannot give us entropy; a guessed
		// instance ID would silently break takeover protection, so panic
		// rather than pretend.
		panic(fmt.Sprintf("config: no entropy for instance ID: %v", err))
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // variant 10
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// NewPin makes a fresh 6-digit room PIN. Leading zeros are kept, so every PIN
// is exactly six digits.
func NewPin() string {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		panic(fmt.Sprintf("config: no entropy for PIN: %v", err))
	}
	return fmt.Sprintf("%06d", n.Int64())
}
