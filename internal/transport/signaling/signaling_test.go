package signaling

import (
	"sync"
	"testing"
	"time"
)

// --- protocol -------------------------------------------------------------

func TestEnvelopeRoundTrip(t *testing.T) {
	raw, err := Encode(TypeHello, Hello{Room: "studio-1", Role: RoleSender, ClientInstanceID: "abc", DeviceName: "Mac", Version: 1})
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	var got Hello
	typ, err := Decode(raw, &got)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if typ != TypeHello {
		t.Errorf("type %q", typ)
	}
	if got.Room != "studio-1" || got.Role != RoleSender || got.ClientInstanceID != "abc" || got.Version != 1 {
		t.Errorf("decoded %+v", got)
	}
}

func TestDecodeRejectsGarbageAndEmptyType(t *testing.T) {
	if _, err := Decode([]byte("not json"), nil); err == nil {
		t.Error("garbage decoded")
	}
	if _, err := Decode([]byte(`{"data":{}}`), nil); err == nil {
		t.Error("a message with no type decoded")
	}
	var h Hello
	if _, err := Decode([]byte(`{"type":"hello","data":"not an object"}`), &h); err == nil {
		t.Error("a body of the wrong shape decoded")
	}
}

// Spec 06 §1: the challenge response must accept the right PIN, reject the
// wrong one, and be bound to the fingerprint.
func TestPINHMACChallengeResponse(t *testing.T) {
	const (
		pin = "482910"
		room = "studio-1"
		role = RoleSender
	)
	nonce, err := NewNonce()
	if err != nil {
		t.Fatal(err)
	}
	if len(nonce) != 64 {
		t.Errorf("nonce is %d hex chars, want 64", len(nonce))
	}

	mac := PINHMAC(pin, room, role, nonce, "sha-256 AA:BB")
	if !VerifyPIN(pin, room, role, nonce, "sha-256 AA:BB", mac) {
		t.Error("the right PIN was rejected")
	}
	if VerifyPIN("000000", room, role, nonce, "sha-256 AA:BB", mac) {
		t.Error("a wrong PIN was accepted")
	}
	// The fingerprint is part of the signed text: swapping it invalidates the
	// MAC, which is what stops an on-path attacker rewriting the SDP.
	if VerifyPIN(pin, room, role, nonce, "sha-256 CC:DD", mac) {
		t.Error("a swapped DTLS fingerprint still matched")
	}
	// So is the room, the role and the nonce.
	if VerifyPIN(pin, "other-room", role, nonce, "sha-256 AA:BB", mac) {
		t.Error("another room matched")
	}
	if VerifyPIN(pin, room, RoleReceiver, nonce, "sha-256 AA:BB", mac) {
		t.Error("another role matched")
	}
	other, _ := NewNonce()
	if VerifyPIN(pin, room, role, other, "sha-256 AA:BB", mac) {
		t.Error("another nonce matched")
	}
}

func TestChallengeExpiry(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	c := ChallengeRecord{Nonce: "n", Issued: now}
	if c.Expired(now.Add(ChallengeTTL - time.Second)) {
		t.Error("expired before its TTL")
	}
	if !c.Expired(now.Add(ChallengeTTL + time.Second)) {
		t.Error("did not expire after its TTL")
	}
}

func TestValidPIN(t *testing.T) {
	for _, good := range []string{"000000", "482910", "999999"} {
		if !ValidPIN(good) {
			t.Errorf("%q rejected", good)
		}
	}
	for _, bad := range []string{"", "12345", "1234567", "12345a", "abcdef", "12 34 5"} {
		if ValidPIN(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

// --- authority ------------------------------------------------------------

// newTestAuthority returns an authority on a controllable clock.
func newTestAuthority() (*Authority, *fakeClock) {
	clk := &fakeClock{t: time.Unix(1_000_000, 0)}
	return NewAuthority(clk.Now), clk
}

type fakeClock struct{ t time.Time }

func (c *fakeClock) Now() time.Time          { return c.t }
func (c *fakeClock) Advance(d time.Duration) { c.t = c.t.Add(d) }

// collectingPeer is a Peer whose Send records what it was told.
type collectingPeer struct {
	Peer
	mu   sync.Mutex
	sent []sentMessage
}

type sentMessage struct {
	Type string
	Body any
}

func newPeer(id, role, name string) *collectingPeer {
	p := &collectingPeer{}
	p.InstanceID = id
	p.Role = role
	p.Name = name
	p.Source = "LAN 10.0.0.4"
	p.Send = func(typ string, body any) {
		p.mu.Lock()
		p.sent = append(p.sent, sentMessage{Type: typ, Body: body})
		p.mu.Unlock()
	}
	return p
}

func (p *collectingPeer) messages() []sentMessage {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]sentMessage(nil), p.sent...)
}

// The Idle → Connected row: the first sender is admitted, and the epoch moves.
func TestAuthorityAdmitsFirstSender(t *testing.T) {
	a, _ := newTestAuthority()
	before := a.Epoch()

	got, err := a.Admit(newPeer("A", RoleSender, "Mac").Peer)
	if err != nil {
		t.Fatal(err)
	}
	if got.Revoked || got.Pending || got.Busy {
		t.Fatalf("first sender got %+v", got)
	}
	if got.Epoch != before+1 {
		t.Errorf("epoch %d, want %d", got.Epoch, before+1)
	}
	if snap := a.Snapshot(); snap.SenderID != "A" {
		t.Errorf("sender %q", snap.SenderID)
	}
}

// Connected(A) + B: the receiver is asked, and the epoch does not move until it
// answers.
func TestAuthorityRaisesTakeoverForSecondSender(t *testing.T) {
	a, _ := newTestAuthority()
	recv := newPeer("R", RoleReceiver, "Mac Mini")
	a.Admit(recv.Peer)
	a.Admit(newPeer("A", RoleSender, "Old Mac").Peer)
	epoch := a.Epoch()

	got, err := a.Admit(newPeer("B", RoleSender, "New Mac").Peer)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Pending {
		t.Fatalf("second sender got %+v, want Pending", got)
	}
	if got.Request.NewSenderName != "New Mac" {
		t.Errorf("request names %q", got.Request.NewSenderName)
	}
	if a.Epoch() != epoch {
		t.Errorf("the epoch moved before the receiver answered")
	}
	// The receiver was told.
	msgs := recv.messages()
	if len(msgs) != 1 || msgs[0].Type != TypeTakeoverRequest {
		t.Fatalf("receiver got %+v", msgs)
	}
	req, ok := msgs[0].Body.(TakeoverRequest)
	if !ok || req.RequestID != got.Request.RequestID {
		t.Errorf("the receiver's request ID does not match: %+v", msgs[0].Body)
	}
}

// Spec 04 §3.2: a third sender while one is pending gets takeover_busy and does
// not disturb the pending one.
func TestAuthorityRejectsThirdSenderWhilePending(t *testing.T) {
	a, _ := newTestAuthority()
	a.Admit(newPeer("R", RoleReceiver, "Mac Mini").Peer)
	a.Admit(newPeer("A", RoleSender, "Old").Peer)
	first, _ := a.Admit(newPeer("B", RoleSender, "New").Peer)
	if !first.Pending {
		t.Fatal("no pending request")
	}

	third, err := a.Admit(newPeer("C", RoleSender, "Third").Peer)
	if err != nil {
		t.Fatal(err)
	}
	if !third.Busy || third.RetryAfter != 5 {
		t.Errorf("third sender got %+v, want Busy with retry_after 5", third)
	}
	// The pending request is unchanged.
	if req, ok := a.PendingRequest(); !ok || req.RequestID != first.Request.RequestID {
		t.Errorf("the pending request changed: %+v", req)
	}
}

// Approval: the old sender is kicked, put in the revoked set for 60s, and the
// candidate takes over at a new epoch.
func TestAuthorityApprovesTakeover(t *testing.T) {
	a, clk := newTestAuthority()
	a.Admit(newPeer("R", RoleReceiver, "Mac Mini").Peer)

	oldSender := newPeer("A", RoleSender, "Old")
	a.Admit(oldSender.Peer)
	candidate := newPeer("B", RoleSender, "New")
	got, _ := a.Admit(candidate.Peer)
	epochBefore := a.Epoch()

	epoch, admitted, err := a.Decide(got.Request.RequestID, true)
	if err != nil {
		t.Fatal(err)
	}
	if !admitted {
		t.Fatal("the takeover was not admitted")
	}
	if epoch != epochBefore+1 {
		t.Errorf("epoch %d, want %d", epoch, epochBefore+1)
	}

	// The old sender was told it was kicked.
	kicked := false
	for _, m := range oldSender.messages() {
		if m.Type == TypeKicked {
			kicked = true
		}
	}
	if !kicked {
		t.Error("the old sender was not told it was kicked")
	}

	// A reconnect from the old instance within the minute is refused as
	// revoked (Spec 04 §3.2's anti-loop rule).
	again, err := a.Admit(newPeer("A", RoleSender, "Old").Peer)
	if err != nil {
		t.Fatal(err)
	}
	if !again.Revoked {
		t.Error("the kicked sender could re-join immediately")
	}

	// After the minute it may try again, but must go through a takeover.
	clk.Advance(RevokedTTL + time.Second)
	later, err := a.Admit(newPeer("A", RoleSender, "Old").Peer)
	if err != nil {
		t.Fatal(err)
	}
	if later.Revoked {
		t.Error("still revoked a minute later")
	}
	if !later.Pending {
		t.Errorf("the return was not a takeover: %+v", later)
	}
}

// Rejection: the candidate is told, and nothing changes.
func TestAuthorityRejectsTakeover(t *testing.T) {
	a, _ := newTestAuthority()
	a.Admit(newPeer("R", RoleReceiver, "Mac Mini").Peer)
	a.Admit(newPeer("A", RoleSender, "Old").Peer)
	candidate := newPeer("B", RoleSender, "New")
	got, _ := a.Admit(candidate.Peer)
	epochBefore := a.Epoch()

	epoch, admitted, err := a.Decide(got.Request.RequestID, false)
	if err != nil {
		t.Fatal(err)
	}
	if admitted {
		t.Error("a rejected takeover was admitted")
	}
	if epoch != epochBefore {
		t.Errorf("the epoch moved on a rejection")
	}
	told := false
	for _, m := range candidate.messages() {
		if m.Type == TypeTakeoverRejected {
			told = true
		}
	}
	if !told {
		t.Error("the candidate was not told")
	}
	if snap := a.Snapshot(); snap.SenderID != "A" {
		t.Errorf("the sender changed to %q", snap.SenderID)
	}
}

// Spec 04 §3.2: a pending request times out after 15 seconds and is denied.
func TestAuthorityTakeoverTimesOut(t *testing.T) {
	a, clk := newTestAuthority()
	a.Admit(newPeer("R", RoleReceiver, "Mac Mini").Peer)
	a.Admit(newPeer("A", RoleSender, "Old").Peer)
	candidate := newPeer("B", RoleSender, "New")
	a.Admit(candidate.Peer)

	if expired, _ := a.ExpireTakeover(); expired {
		t.Fatal("expired before its deadline")
	}
	clk.Advance(TakeoverTimeout + time.Second)
	expired, id := a.ExpireTakeover()
	if !expired || id == "" {
		t.Fatalf("did not expire (%v, %q)", expired, id)
	}
	told := false
	for _, m := range candidate.messages() {
		if m.Type == TypeTakeoverTimeout {
			told = true
		}
	}
	if !told {
		t.Error("the candidate was not told it timed out")
	}
}

// Spec 04 §3.2: when the old sender drops while a takeover is pending, the
// candidate is admitted without waiting.
func TestAuthorityPromotesCandidateWhenOldSenderLeaves(t *testing.T) {
	a, _ := newTestAuthority()
	a.Admit(newPeer("R", RoleReceiver, "Mac Mini").Peer)
	a.Admit(newPeer("A", RoleSender, "Old").Peer)
	candidate := newPeer("B", RoleSender, "New")
	a.Admit(candidate.Peer)
	epochBefore := a.Epoch()

	a.Leave("A")

	if snap := a.Snapshot(); snap.SenderID != "B" {
		t.Fatalf("sender after the old one left: %q", snap.SenderID)
	}
	if snap := a.Snapshot(); snap.Pending {
		t.Error("the pending request was not cleared")
	}
	if a.Epoch() <= epochBefore {
		t.Errorf("the epoch did not move: %d", a.Epoch())
	}
	told := false
	for _, m := range candidate.messages() {
		if m.Type == TypeJoined {
			told = true
		}
	}
	if !told {
		t.Error("the promoted sender was not told it joined")
	}
}

// A wrong PIN five times locks the room for a minute.
func TestAuthorityRateLimitsWrongPINs(t *testing.T) {
	a, clk := newTestAuthority()
	for i := 0; i < maxFailures-1; i++ {
		if a.RecordFailure() {
			t.Fatalf("locked at attempt %d", i+1)
		}
	}
	if !a.RecordFailure() {
		t.Fatal("not locked at the limit")
	}
	if locked, _ := a.Locked(); !locked {
		t.Error("not reported as locked")
	}
	clk.Advance(rateLimitWindow + time.Second)
	if locked, _ := a.Locked(); locked {
		t.Error("still locked after the window")
	}
	// A success clears the count.
	a.RecordFailure()
	a.RecordSuccess()
	if got := a.FailureCount(); got != 0 {
		t.Errorf("%d failures after a success", got)
	}
}

func TestAuthorityStaleEpochIsRejected(t *testing.T) {
	a, _ := newTestAuthority()
	got, _ := a.Admit(newPeer("A", RoleSender, "Mac").Peer)
	if err := a.CheckEpoch(got.Epoch); err != nil {
		t.Errorf("the current epoch was refused: %v", err)
	}
	if err := a.CheckEpoch(got.Epoch - 1); err == nil {
		t.Error("a stale epoch was accepted")
	}
}

// The receiver reconnecting replaces the old one instead of raising a takeover.
func TestAuthorityReceiverReconnectReplaces(t *testing.T) {
	a, _ := newTestAuthority()
	a.Admit(newPeer("R1", RoleReceiver, "Old Receiver").Peer)
	a.Admit(newPeer("A", RoleSender, "Mac").Peer)

	got, err := a.Admit(newPeer("R2", RoleReceiver, "New Receiver").Peer)
	if err != nil {
		t.Fatal(err)
	}
	if got.Pending || got.Busy {
		t.Errorf("a receiver reconnect raised %+v", got)
	}
	if snap := a.Snapshot(); snap.ReceiverID != "R2" {
		t.Errorf("receiver %q", snap.ReceiverID)
	}
}

// A sender reconnecting with its own instance ID keeps its place rather than
// starting a takeover against itself.
func TestAuthoritySenderReconnectKeepsPlace(t *testing.T) {
	a, _ := newTestAuthority()
	a.Admit(newPeer("A", RoleSender, "Mac").Peer)
	epoch := a.Epoch()

	got, err := a.Admit(newPeer("A", RoleSender, "Mac").Peer)
	if err != nil {
		t.Fatal(err)
	}
	if got.Pending || got.Busy || got.Revoked {
		t.Errorf("a same-instance reconnect got %+v", got)
	}
	if !got.Reconnected {
		t.Error("not reported as a reconnect")
	}
	if got.Epoch <= epoch {
		t.Error("the epoch did not move, so the old connection's messages would still be fresh")
	}
}

func TestDecideUnknownRequestIsAnError(t *testing.T) {
	a, _ := newTestAuthority()
	if _, _, err := a.Decide("no-such-request", true); err == nil {
		t.Error("a decision for an unknown request was accepted")
	}
}

// The request IDs must be unique and long enough not to collide.
func TestRequestIDsAreDistinct(t *testing.T) {
	a, _ := newTestAuthority()
	a.Admit(newPeer("R", RoleReceiver, "R").Peer)
	a.Admit(newPeer("A", RoleSender, "A").Peer)
	seen := map[string]bool{}
	for i := 0; i < 20; i++ {
		p := newPeer(string(rune('A'+i)), RoleSender, "S")
		got, _ := a.Admit(p.Peer)
		if got.Pending {
			if seen[got.Request.RequestID] {
				t.Fatalf("request ID repeated: %q", got.Request.RequestID)
			}
			seen[got.Request.RequestID] = true
			a.Decide(got.Request.RequestID, true) // clear it for the next
		}
	}
	if len(seen) == 0 {
		t.Error("no requests were raised")
	}
}
