package signaling

import (
	"errors"
	"fmt"
	"sync"
	"time"
)

// The authority is the single arbiter of who may send (Spec 04 §3.1): the
// relay's room goroutine in public mode, the receiver itself on the LAN. Both
// need exactly the same rules, so they are implemented once, here, and both
// drivers — a WebSocket server and an in-process receiver — call into it.
//
// What makes it a *single* authority is that every transition happens under one
// mutex and every message that reaches a client carries the epoch it was decided
// at. A message from an older epoch is dropped by whoever receives it, so a
// decision cannot be undone by one that raced it.

// ErrStaleEpoch is returned when a message carries an epoch the authority has
// already moved past.
var ErrStaleEpoch = errors.New("signaling: stale epoch")

// RevokedTTL is how long a replaced sender stays blocked (Spec 04 §3.2: 60s),
// which stops it from re-joining in a loop before its disconnect lands.
const RevokedTTL = 60 * time.Second

// TakeoverTimeout is how long the receiver has to answer a takeover request
// (Spec 04 §3.2: 15s).
const TakeoverTimeout = 15 * time.Second

// ChallengerWait is how long a sender waits for the authority's answer: the
// authority's own 15s plus a 3s margin, as the spec pairs them (Spec 04 §3.2).
const ChallengerWait = TakeoverTimeout + ChallengerGrace

// Peer is a connected client as the authority sees it.
type Peer struct {
	// InstanceID is the client's stable identifier, and the key of the revoked
	// set.
	InstanceID string
	// Role is RoleSender or RoleReceiver.
	Role string
	// Name is the device name shown in the takeover dialog.
	Name string
	// Source describes where it connected from, for the dialog.
	Source string
	// Send delivers one encoded message to the client; nil drops it.
	Send func(msgType string, body any)
}

// Authority is the room: who is connected, who is sending, which epoch is
// current, and what is pending.
type Authority struct {
	mu sync.Mutex

	now func() time.Time

	// epoch is the current session epoch, incremented on every session change
	// (Spec 04 §3.1).
	epoch uint64
	// sender is the connected sender, if any.
	sender *Peer
	// receiver is the connected receiver, if any. In LAN mode the authority
	// *is* the receiver, and this stays nil.
	receiver *Peer
	// pending is a takeover in flight.
	pending *pendingTakeover
	// revoked maps instance IDs to when their block lapses.
	revoked map[string]time.Time
	// rejections counts failed PIN attempts per room, for the rate limiter.
	failures int
	lockedAt time.Time

	// onChange is told when the session changes, so a driver can log or wake a
	// poller. Nil is fine.
	onChange func()

	// onKick is called when a sender is replaced and must be disconnected by
	// the driver.
	onKick func(p *Peer, reason string)

	// onPromote is called when a pending takeover candidate is automatically
	// promoted because the current sender disconnected. When set, the driver is
	// responsible for marking the peer admitted and sending TypeJoined (with ICE
	// servers); when nil, Leave sends a minimal TypeJoined directly.
	onPromote func(p *Peer, epoch uint64)
}

// pendingTakeover is a request the receiver has not answered.
type pendingTakeover struct {
	requestID string
	candidate *Peer
	// deadline is when the request times out.
	deadline time.Time
}

// NewAuthority returns an empty room. now defaults to time.Now.
func NewAuthority(now func() time.Time) *Authority {
	if now == nil {
		now = time.Now
	}
	return &Authority{
		now:     now,
		revoked: make(map[string]time.Time),
	}
}

// Epoch is the current session epoch.
func (a *Authority) Epoch() uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.epoch
}

// OnChange sets a callback for session changes.
func (a *Authority) OnChange(fn func()) {
	a.mu.Lock()
	a.onChange = fn
	a.mu.Unlock()
}

// OnKick sets a callback for a sender the authority replaced.
func (a *Authority) OnKick(fn func(p *Peer, reason string)) {
	a.mu.Lock()
	a.onKick = fn
	a.mu.Unlock()
}

// OnPromote sets a callback invoked when a pending candidate is auto-promoted
// on old sender disconnect.
func (a *Authority) OnPromote(fn func(p *Peer, epoch uint64)) {
	a.mu.Lock()
	a.onPromote = fn
	a.mu.Unlock()
}

// FailureCount is how many PIN attempts have failed since the last success.
func (a *Authority) FailureCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.failures
}

// LockedNow is a plain read of the lock, for a driver about to compare a PIN.
func (a *Authority) LockedNow() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.lockedAt.IsZero() {
		return false
	}
	if a.now().After(a.lockedAt.Add(rateLimitWindow)) {
		a.lockedAt = time.Time{}
		a.failures = 0
		return false
	}
	return true
}

// Locked reports whether failed attempts have locked the room, and until when.
func (a *Authority) Locked() (bool, time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.lockedAt.IsZero() {
		return false, 0
	}
	until := a.lockedAt.Add(rateLimitWindow)
	if a.now().After(until) {
		a.lockedAt = time.Time{}
		a.failures = 0
		return false, 0
	}
	return true, until.Sub(a.now())
}

// rateLimitWindow is how long a room stays locked after too many failures
// (Spec 04 §4.3: 5 wrong PINs lock for 60 seconds).
const rateLimitWindow = 60 * time.Second

// maxFailures is the count that locks.
const maxFailures = 5

// Admit is called when a client's PIN checked out (or, in LAN mode, when the
// receiver accepted it). It places the client by role and returns the epoch it
// joined at.
//
// It is the "Idle → Connected" and "Connected(A) + B" rows of Spec 04 §3.2 in one
// call: a sender joining an empty room becomes the sender; a sender joining a
// room with a sender opens a takeover; a receiver replaces any receiver (the
// receiver reconnecting after a drop is the common case).
func (a *Authority) Admit(p Peer) (Admitted, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if until, blocked := a.revokedUntilLocked(p.InstanceID); blocked {
		_ = until
		return Admitted{Revoked: true}, nil
	}

	switch p.Role {
	case RoleReceiver:
		a.receiver = &p
		a.epoch++
		a.sender = nil
		a.pending = nil
		a.notifyLocked()
		return Admitted{Epoch: a.epoch, Role: RoleReceiver}, nil

	case RoleSender:
		if a.sender == nil {
			peer := p
			a.sender = &peer
			a.epoch++
			a.notifyLocked()
			return Admitted{Epoch: a.epoch, Role: RoleSender}, nil
		}
		if a.sender.InstanceID == p.InstanceID {
			// The same sender reconnecting: it keeps its place, at a new epoch
			// so its old messages are stale, but without a takeover.
			a.epoch++
			peer := p
			a.sender = &peer
			a.notifyLocked()
			return Admitted{Epoch: a.epoch, Role: RoleSender, Reconnected: true}, nil
		}
		if a.pending != nil {
			// A third sender: tell it to wait, and do not disturb the pending
			// one (Spec 04 §3.2, takeover_busy).
			return Admitted{Busy: true, RetryAfter: 5}, nil
		}
		// A takeover is needed. The receiver is asked; when there is no
		// receiver (LAN mode, where the authority is the receiver), the caller
		// decides, and Pending is returned so it can ask its user.
		peer := p
		a.pending = &pendingTakeover{
			requestID: newRequestID(),
			candidate: &peer,
			deadline:  a.now().Add(TakeoverTimeout),
		}
		request := TakeoverRequest{
			RequestID:     a.pending.requestID,
			Epoch:         a.epoch,
			NewSenderName: p.Name,
			Source:        p.Source,
		}
		if a.receiver != nil {
			a.receiver.Send(TypeTakeoverRequest, request)
		}
		a.notifyLocked()
		return Admitted{Pending: true, Request: request, Epoch: a.epoch}, nil
	}
	return Admitted{}, fmt.Errorf("signaling: unknown role %q", p.Role)
}

// Admitted is what Admit decided.
type Admitted struct {
	// Epoch is the session the client joined at.
	Epoch uint64
	// Role echoes the role it joined as.
	Role string
	// Revoked means the client is in the revoked set: it was replaced and must
	// stay gone (Spec 04 §3.2).
	Revoked bool
	// Reconnected means an existing sender re-joined its own place.
	Reconnected bool
	// Busy means a takeover is already pending, so this client must retry.
	Busy      bool
	RetryAfter int
	// Pending means a takeover request was raised, and Request carries it.
	Pending bool
	Request TakeoverRequest
}

// Decide applies the receiver's answer to a pending request. It returns the
// epoch the session entered, and whether the candidate was admitted.
func (a *Authority) Decide(requestID string, approved bool) (uint64, bool, error) {
	epoch, promoted, err := a.DecidePeer(requestID, approved)
	return epoch, promoted != nil, err
}

// DecidePeer applies the receiver's answer to a pending request and returns
// the promoted candidate peer (non-nil when approved) so callers do not have to
// rely on a client-supplied CandidateID.
func (a *Authority) DecidePeer(requestID string, approved bool) (uint64, *Peer, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.pending == nil || a.pending.requestID != requestID {
		return a.epoch, nil, fmt.Errorf("signaling: no takeover request %q", requestID)
	}
	candidate := a.pending.candidate
	old := a.sender
	a.pending = nil

	if !approved {
		if candidate != nil && candidate.Send != nil {
			candidate.Send(TypeTakeoverRejected, Error{Code: CodeTakeoverRejected})
		}
		a.notifyLocked()
		return a.epoch, nil, nil
	}

	// Approved: block the old sender for a minute, tell it, and let the
	// candidate in at a new epoch (Spec 04 §3.2).
	if old != nil {
		a.revoked[old.InstanceID] = a.now().Add(RevokedTTL)
		if old.Send != nil {
			old.Send(TypeKicked, Kicked{Epoch: a.epoch + 1, Reason: "replaced_by_new_sender"})
		}
		if a.onKick != nil {
			a.onKick(old, "replaced_by_new_sender")
		}
	}
	var promoted *Peer
	if candidate != nil {
		peer := *candidate
		a.sender = &peer
		promoted = &peer
	}
	a.epoch++
	a.notifyLocked()
	return a.epoch, promoted, nil
}

// ExpireTakeover denies a pending request that has run out of time, which is
// what Spec 04 §3.2's "15s 超时自动拒绝" asks. It is safe to call often.
func (a *Authority) ExpireTakeover() (expired bool, requestID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pending == nil {
		return false, ""
	}
	if a.now().Before(a.pending.deadline) {
		return false, ""
	}
	candidate := a.pending.candidate
	requestID = a.pending.requestID
	a.pending = nil
	if candidate != nil && candidate.Send != nil {
		candidate.Send(TypeTakeoverTimeout, Error{Code: CodeTakeoverTimeout})
	}
	a.notifyLocked()
	return true, requestID
}

// PendingDeadline is when the pending takeover (if any) lapses.
func (a *Authority) PendingDeadline() (time.Time, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pending == nil {
		return time.Time{}, false
	}
	return a.pending.deadline, true
}

// PendingRequest is the takeover in flight, if any.
func (a *Authority) PendingRequest() (TakeoverRequest, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pending == nil {
		return TakeoverRequest{}, false
	}
	return TakeoverRequest{
		RequestID:     a.pending.requestID,
		Epoch:         a.epoch,
		NewSenderName: a.pending.candidate.Name,
		Source:        a.pending.candidate.Source,
	}, true
}

// Leave removes a client that disconnected.
//
// If it was the sender, a pending takeover is admitted at once: the receiver was
// about to be asked about a sender that no longer exists (Spec 04 §3.2,
// "等待期间 A 断线").
func (a *Authority) Leave(instanceID string) {
	a.mu.Lock()
	defer a.mu.Unlock()

	// If a pending takeover candidate disconnects before the receiver answers,
	// clear the pending slot so the room never wedges in takeover_busy.
	if a.pending != nil && a.pending.candidate != nil && a.pending.candidate.InstanceID == instanceID {
		a.pending = nil
		a.notifyLocked()
		return
	}

	if a.sender != nil && a.sender.InstanceID == instanceID {
		a.sender = nil
		if a.pending != nil {
			candidate := a.pending.candidate
			a.pending = nil
			a.epoch++
			if candidate != nil {
				peer := *candidate
				a.sender = &peer
				if a.onPromote != nil {
					a.onPromote(&peer, a.epoch)
				} else if peer.Send != nil {
					peer.Send(TypeJoined, Joined{Epoch: a.epoch, PeerName: a.receiverNameLocked()})
				}
				if a.onChange != nil {
					// Let a driver know a promoted sender must start its SDP.
					go a.onChange()
				}
			}
		}
		a.notifyLocked()
		return
	}
	if a.receiver != nil && a.receiver.InstanceID == instanceID {
		a.receiver = nil
		a.notifyLocked()
	}
}

// RecordFailure counts a wrong PIN, locking the room at the limit.
func (a *Authority) RecordFailure() (locked bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.lockedAt.IsZero() {
		a.failures++
		if a.failures >= maxFailures {
			a.lockedAt = a.now()
			return true
		}
	}
	return !a.lockedAt.IsZero()
}

// RecordSuccess clears the failure count.
func (a *Authority) RecordSuccess() {
	a.mu.Lock()
	a.failures = 0
	a.lockedAt = time.Time{}
	a.mu.Unlock()
}

// CheckEpoch reports whether an epoch is the current one: messages from older
// epochs are dropped, which is what makes the authority single (Spec 04 §3.1).
func (a *Authority) CheckEpoch(epoch uint64) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if epoch != a.epoch {
		return fmt.Errorf("%w: %d is not %d", ErrStaleEpoch, epoch, a.epoch)
	}
	return nil
}

// Revoked reports whether an instance is blocked, which a driver checks before
// issuing a challenge so a kicked sender cannot even start a handshake.
func (a *Authority) Revoked(instanceID string) (time.Time, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.revokedUntilLocked(instanceID)
}

// Snapshot is the room's state, for tests and diagnostics.
type Snapshot struct {
	Epoch        uint64
	SenderID     string
	SenderName   string
	ReceiverID   string
	ReceiverName string
	Pending      bool
	RevokedCount int
}

// Snapshot returns the current state.
func (a *Authority) Snapshot() Snapshot {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := Snapshot{Epoch: a.epoch, Pending: a.pending != nil}
	if a.sender != nil {
		s.SenderID, s.SenderName = a.sender.InstanceID, a.sender.Name
	}
	if a.receiver != nil {
		s.ReceiverID, s.ReceiverName = a.receiver.InstanceID, a.receiver.Name
	}
	now := a.now()
	for id, until := range a.revoked {
		if now.Before(until) {
			s.RevokedCount++
			_ = id
		}
	}
	return s
}

// revokedUntilLocked prunes and checks the revoked set.
func (a *Authority) revokedUntilLocked(instanceID string) (time.Time, bool) {
	now := a.now()
	for id, until := range a.revoked {
		if !now.Before(until) {
			delete(a.revoked, id)
		}
	}
	until, ok := a.revoked[instanceID]
	return until, ok
}

func (a *Authority) receiverNameLocked() string {
	if a.receiver != nil {
		return a.receiver.Name
	}
	return ""
}

func (a *Authority) notifyLocked() {
	if a.onChange != nil {
		go a.onChange()
	}
}

// newRequestID makes the identifier of one takeover request. It is random so a
// stale decision cannot match a fresh request.
func newRequestID() string {
	n, err := NewNonce()
	if err != nil {
		// A request ID that repeats would let an old decision apply to a new
		// request, so a failure to make entropy must not be papered over.
		panic(fmt.Sprintf("signaling: no entropy for a request ID: %v", err))
	}
	return n[:32]
}
