// Package session is the client's state machine: what state the sender and the
// receiver are in, who may send, and what happens when the network fails.
//
// It sits between the UI and everything else. The UI asks it to connect and
// shows what it reports; the audio and transport packages do the work and hand
// it packets. Nothing above it decides who is authoritative or when to retry,
// which is why the rules the specs spend most of §3 on can be tested here with no
// microphone, no network and no window.
package session

import (
	"math/rand"
	"sync"
	"time"
)

// State is the connection state the UI shows.
type State int

// The states of Spec 04 §3.2, plus the reconnect wait.
const (
	// Idle means no session.
	Idle State = iota
	// Connecting means a handshake is in progress.
	Connecting
	// Connected means media flows.
	Connected
	// Reconnecting means the connection dropped and a retry is scheduled.
	Reconnecting
	// PendingTakeover means this sender is waiting for the receiver to allow it.
	PendingTakeover
)

// String names a state for logs and test output.
func (s State) String() string {
	switch s {
	case Connecting:
		return "connecting"
	case Connected:
		return "connected"
	case Reconnecting:
		return "reconnecting"
	case PendingTakeover:
		return "pending_takeover"
	default:
		return "idle"
	}
}

// Backoff is the exponential retry policy of Spec 04 §3.3:
// 1s → 2s → 4s → 8s → 15s, capped at 15s, with ±20% jitter so several clients
// that lost the same relay do not return in lockstep.
type Backoff struct {
	// Base is the first delay, 1s by default.
	Base time.Duration
	// Factor is the multiplier, 2 by default.
	Factor float64
	// Cap is the largest delay, 15s by default.
	Cap time.Duration
	// Jitter is the fraction either way, 0.2 by default.
	Jitter float64

	// attempt counts failures since the last success.
	attempt int
}

// DefaultBackoff returns the spec's policy.
func DefaultBackoff() *Backoff {
	return &Backoff{Base: time.Second, Factor: 2, Cap: 15 * time.Second, Jitter: 0.2}
}

// Reset returns the policy to its first step, which a successful connection
// does: the next failure starts at 1s again rather than at the cap.
func (b *Backoff) Reset() { b.attempt = 0 }

// Attempt is how many failures have happened since the last reset.
func (b *Backoff) Attempt() int { return b.attempt }

// Next returns the delay before the next attempt and advances the policy.
//
// The jitter is applied with jitterFn (rand.Float64 by default) so a test can
// pin it.
func (b *Backoff) Next(jitterFn func() float64) time.Duration {
	if b.Base <= 0 {
		b.Base = time.Second
	}
	if b.Factor < 1 {
		b.Factor = 2
	}
	if b.Cap <= 0 {
		b.Cap = 15 * time.Second
	}
	if b.Jitter < 0 {
		b.Jitter = 0.2
	}
	d := float64(b.Base)
	for i := 0; i < b.attempt; i++ {
		d *= b.Factor
		if d >= float64(b.Cap) {
			break
		}
	}
	if d > float64(b.Cap) {
		d = float64(b.Cap)
	}
	b.attempt++

	if b.Jitter > 0 {
		if jitterFn == nil {
			jitterFn = rand.Float64
		}
		// A factor in [1-jitter, 1+jitter].
		d *= 1 + b.Jitter*(2*jitterFn()-1)
	}
	return time.Duration(d)
}

// Reconnect decides whether a disconnect should be retried, and is the rule the
// specs spell out twice (Spec 04 §3.3, §6.3): a network drop retries; an
// explicit disconnect, a kick, or a takeover denial does not.
type ReconnectReason int

// Why a session ended.
const (
	// ReasonUserDisconnected is the user pressing Disconnect.
	ReasonUserDisconnected ReconnectReason = iota
	// ReasonNetwork is the connection failing without a decision behind it.
	ReasonNetwork
	// ReasonKicked is a new sender taking over.
	ReasonKicked
	// ReasonTakeoverRejected is the receiver refusing this sender.
	ReasonTakeoverRejected
	// ReasonTakeoverTimeout is the receiver never answering.
	ReasonTakeoverTimeout
	// ReasonAuthFailed is a refused PIN: retrying would just fail again.
	ReasonAuthFailed
	// ReasonRateLimited means too many attempts: the retry must wait longer.
	ReasonRateLimited
	// ReasonShutdown is the app quitting.
	ReasonShutdown
)

// ShouldReconnect reports whether a session that ended for this reason should be
// retried, and whether the retry must also be delayed beyond the backoff.
func ShouldReconnect(r ReconnectReason) bool {
	switch r {
	case ReasonNetwork:
		return true
	case ReasonRateLimited:
		// Worth retrying, but only after the authority's own window.
		return true
	default:
		return false
	}
}

// ReasonFromCode maps the refusal and kick codes the transports return onto a
// reason, so a caller does not have to switch on strings itself.
func ReasonFromCode(code string) ReconnectReason {
	switch code {
	case "kicked":
		return ReasonKicked
	case "takeover_rejected":
		return ReasonTakeoverRejected
	case "takeover_timeout":
		return ReasonTakeoverTimeout
	case "auth_failed", "challenge_expired":
		return ReasonAuthFailed
	case "rate_limited":
		return ReasonRateLimited
	default:
		return ReasonNetwork
	}
}

// latch is a tiny helper for the "first of many concurrent triggers wins"
// pattern the reconnect path needs.
type latch struct {
	mu   sync.Mutex
	done bool
}

// once runs fn if it has not run yet.
func (l *latch) once(fn func()) {
	l.mu.Lock()
	if l.done {
		l.mu.Unlock()
		return
	}
	l.done = true
	l.mu.Unlock()
	fn()
}

// reset re-arms the latch.
func (l *latch) reset() {
	l.mu.Lock()
	l.done = false
	l.mu.Unlock()
}
