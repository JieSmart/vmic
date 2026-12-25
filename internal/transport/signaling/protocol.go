// Package signaling is the message protocol the sender and receiver speak,
// whether they meet on the local network or through a relay (Spec 04 §2).
//
// One protocol, two carriers: the LAN receiver and vmic-relay both speak these
// messages, so a session that works one way works the other, and the security
// properties (the two-step challenge, the epoch, the revoked set) are defined
// once instead of per transport.
package signaling

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Message types (Spec 04 §2.1).
const (
	TypeHello            = "hello"
	TypeChallenge        = "challenge"
	TypeJoin             = "join"
	TypeJoined           = "joined"
	TypeError            = "error"
	TypeTakeoverRequest  = "takeover_request"
	TypeTakeoverDecision = "takeover_decision"
	TypeTakeoverBusy     = "takeover_busy"
	TypeTakeoverRejected = "takeover_rejected"
	TypeTakeoverTimeout  = "takeover_timeout"
	TypeOffer            = "offer"
	TypeAnswer           = "answer"
	TypeICECandidate     = "ice_candidate"
	TypeState            = "state"
	TypeKicked           = "kicked"
)

// Error codes (Spec 04 §2.1).
const (
	CodeAuthFailed       = "auth_failed"
	CodeRateLimited      = "rate_limited"
	CodeChallengeExpired = "challenge_expired"
	CodeRoomNotFound     = "room_not_found"
	CodeTakeoverBusy     = "takeover_busy"
	CodeTakeoverRejected = "takeover_rejected"
	CodeTakeoverTimeout  = "takeover_timeout"
	CodeKicked           = "kicked"
	CodeProtocol         = "protocol_error"
)

// Roles.
const (
	RoleSender   = "sender"
	RoleReceiver = "receiver"
)

// ChallengeTTL is how long a nonce stays valid (Spec 04 §2.1, 30s).
const ChallengeTTL = 30 * time.Second

// ChallengerGrace is the margin a sender adds to its own takeover wait: the
// authority denies at TakeoverTimeout, and the sender gives up 3 seconds later
// so a slow network reply can still arrive first (Spec 04 §3.2's 15s + 3s).
const ChallengerGrace = 3 * time.Second

// Envelope wraps every message, so a reader can dispatch before decoding the
// body and an unknown type is reported rather than misparsed.
type Envelope struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data,omitempty"`
}

// Hello opens a handshake.
type Hello struct {
	Room             string `json:"room"`
	Role             string `json:"role"`
	ClientInstanceID string `json:"client_instance_id"`
	DeviceName       string `json:"device_name"`
	Token            string `json:"token,omitempty"`
	// Version is the protocol version, so a future change can be refused with
	// a message rather than failing obscurely.
	Version int `json:"version,omitempty"`
}

// Challenge is the nonce the authority issues for one connection.
type Challenge struct {
	Nonce     string `json:"nonce"`
	ExpiresIn int    `json:"expires_in"`
}

// Join submits the challenge response.
type Join struct {
	Room    string `json:"room"`
	Role    string `json:"role"`
	PinHMAC string `json:"pin_hmac"`
	// PIN is the room's PIN in the clear. It has to be: the relay checks the
	// HMAC, and the HMAC key is the PIN, so verifying needs it. TLS protects
	// it in transit, and the relay is the party the PIN is being proven to.
	PIN string `json:"pin"`
	// DTLSFingerprint is the local SDP fingerprint, bound into the HMAC so an
	// on-path attacker cannot swap the SDP (Spec 04 §1, LAN wss).
	DTLSFingerprint string `json:"dtls_fp,omitempty"`
}

// ICEServer is one STUN or TURN server, as RTCConfiguration takes it.
type ICEServer struct {
	URLs       []string `json:"urls"`
	Username   string   `json:"username,omitempty"`
	Credential string   `json:"credential,omitempty"`
}

// Joined tells the client it is in, with its epoch and the ICE servers it may
// use (the relay's turn credentials are short-lived and handed out here only).
type Joined struct {
	Epoch      uint64      `json:"epoch"`
	ICEServers []ICEServer `json:"ice_servers,omitempty"`
	// PeerName is the other side's device name, when the authority knows it.
	PeerName string `json:"peer_name,omitempty"`
}

// Error is a refusal with a code the client can act on.
type Error struct {
	Code       string `json:"code"`
	Message    string `json:"message,omitempty"`
	RetryAfter int    `json:"retry_after_sec,omitempty"`
}

// TakeoverRequest asks the receiver whether a new sender may take over.
type TakeoverRequest struct {
	RequestID     string `json:"request_id"`
	Epoch         uint64 `json:"epoch"`
	NewSenderName string `json:"new_sender_name"`
	Source        string `json:"source"`
}

// TakeoverDecision is the receiver's answer.
type TakeoverDecision struct {
	RequestID string `json:"request_id"`
	Epoch     uint64 `json:"epoch"`
	Approved  bool   `json:"approved"`
	Reason    string `json:"reason,omitempty"`
	// CandidateID is the instance ID of the sender the decision is about,
	// which the relay needs to find the waiting connection to promote.
	CandidateID string `json:"candidate_id,omitempty"`
}

// SessionDescription carries SDP, tagged with the epoch it belongs to.
type SessionDescription struct {
	Epoch uint64 `json:"epoch"`
	SDP   string `json:"sdp"`
}

// ICECandidate carries one trickled candidate.
type ICECandidate struct {
	Epoch     uint64 `json:"epoch"`
	Candidate string `json:"candidate"`
}

// State is the small control state the two ends keep in step, sent over the
// DataChannel once media is up (Spec 04 §2.1).
type State struct {
	Epoch   uint64 `json:"epoch"`
	Muted   bool   `json:"muted"`
	RNNoise bool   `json:"rnnoise"`
	VAD     bool   `json:"vad"`
}

// Kicked tells a replaced sender to stop, and why.
type Kicked struct {
	Epoch  uint64 `json:"epoch"`
	Reason string `json:"reason"`
}

// Encode wraps a message in an envelope. It panics on an unencodable body,
// which is a programming error: every body here is a plain struct.
func Encode(typ string, body any) ([]byte, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("signaling: encode %s: %w", typ, err)
	}
	return json.Marshal(Envelope{Type: typ, Data: data})
}

// Decode splits an envelope and decodes its body into out.
func Decode(raw []byte, out any) (typ string, err error) {
	var env Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return "", fmt.Errorf("signaling: bad message: %w", err)
	}
	if env.Type == "" {
		return "", errors.New("signaling: message has no type")
	}
	if out != nil && len(env.Data) > 0 {
		if err := json.Unmarshal(env.Data, out); err != nil {
			return env.Type, fmt.Errorf("signaling: %s body: %w", env.Type, err)
		}
	}
	return env.Type, nil
}

// NewNonce makes a 32-byte challenge nonce as hex (Spec 04 §2.1).
func NewNonce() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("signaling: no entropy for a nonce: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// PINHMAC computes the join response (Spec 04 §2.1):
//
//	HMAC-SHA256(key=pin, msg=room+"|"+role+"|"+nonce+"|"+dtlsFP)
//
// The DTLS fingerprint is part of the signed text so that an attacker who can
// rewrite SDP in flight cannot also make the HMAC match: the fingerprint they
// would have to swap changes the MAC.
func PINHMAC(pin, room, role, nonce, dtlsFingerprint string) string {
	mac := hmac.New(sha256.New, []byte(pin))
	mac.Write([]byte(joinText(room, role, nonce, dtlsFingerprint)))
	return hex.EncodeToString(mac.Sum(nil))
}

func joinText(room, role, nonce, dtlsFingerprint string) string {
	return room + "|" + role + "|" + nonce + "|" + dtlsFingerprint
}

// VerifyPIN checks a join response in constant time. The comparison must not
// leak where it differs, which is why it is here rather than at each caller.
func VerifyPIN(pin, room, role, nonce, dtlsFingerprint, got string) bool {
	want := PINHMAC(pin, room, role, nonce, dtlsFingerprint)
	return subtle.ConstantTimeCompare([]byte(want), []byte(got)) == 1
}

// ChallengeRecord is a nonce issued to one connection, with when it lapses.
type ChallengeRecord struct {
	Nonce  string
	Issued time.Time
	// Used is set once a join has consumed the nonce, so it cannot be replayed.
	Used bool
}

// Expired reports whether the nonce has outlived ChallengeTTL.
func (c ChallengeRecord) Expired(now time.Time) bool {
	return now.Sub(c.Issued) > ChallengeTTL
}

// TurnCredential is a standard TURN REST credential (Spec 04 §4.2):
// username "<unix_ts_plus_3600>:<room>", password Base64(HMAC-SHA1(secret, user)).
type TurnCredential struct {
	Username string
	Password string
}

// TurnTTL is how long a TURN credential stays valid, 1 hour.
const TurnTTL = time.Hour

// ValidPIN checks the shape of a room PIN: exactly six digits, which is what the
// UI produces and the relay's rate limiter counts failures against.
func ValidPIN(pin string) bool {
	if len(pin) != 6 {
		return false
	}
	if _, err := strconv.Atoi(pin); err != nil {
		return false
	}
	return true
}

// SourceLine describes where a takeover request came from, for the dialog.
func SourceLine(network, addr string) string {
	if network == "" {
		return addr
	}
	return strings.TrimSpace(network + " " + addr)
}
