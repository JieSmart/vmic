package signaling

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// The client tests run against a minimal in-process authority: a WebSocket
// server that issues a challenge and checks the HMAC with the real protocol
// functions. That tests the client's half of the contract against the same
// functions the relay uses, without importing the relay (which imports this).
func newAuthorityServer(t *testing.T, pin string) (*httptest.Server, *Authority) {
	t.Helper()
	auth := NewAuthority(nil)
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()

		var nonce string
		var peer *Peer
		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				if peer != nil {
					auth.Leave(peer.InstanceID)
				}
				return
			}
			var env Envelope
			if err := json.Unmarshal(raw, &env); err != nil {
				continue
			}
			switch env.Type {
			case TypeHello:
				var h Hello
				_ = json.Unmarshal(env.Data, &h)
				nonce, _ = NewNonce()
				rec := ChallengeRecord{Nonce: nonce, Issued: time.Now()}
				_ = rec
				out, _ := Encode(TypeChallenge, Challenge{Nonce: nonce, ExpiresIn: 30})
				_ = conn.WriteMessage(websocket.TextMessage, out)

			case TypeJoin:
				var j Join
				_ = json.Unmarshal(env.Data, &j)
				if !VerifyPIN(pin, j.Room, j.Role, nonce, j.DTLSFingerprint, j.PinHMAC) {
					out, _ := Encode(TypeError, Error{Code: CodeAuthFailed})
					_ = conn.WriteMessage(websocket.TextMessage, out)
					continue
				}
				peer = &Peer{
					InstanceID: "server-side",
					Role:       j.Role,
					Send: func(typ string, body any) {
						out, _ := Encode(typ, body)
						_ = conn.WriteMessage(websocket.TextMessage, out)
					},
				}
				admitted, err := auth.Admit(*peer)
				if err != nil {
					continue
				}
				if admitted.Busy {
					out, _ := Encode(TypeTakeoverBusy, Error{Code: CodeTakeoverBusy, RetryAfter: 5})
					_ = conn.WriteMessage(websocket.TextMessage, out)
					continue
				}
				out, _ := Encode(TypeJoined, Joined{Epoch: admitted.Epoch})
				_ = conn.WriteMessage(websocket.TextMessage, out)

			case TypeOffer, TypeAnswer, TypeICECandidate, TypeState:
				// Echo it back, so the test can prove forwarding.
				if peer != nil {
					// Forward the body untouched, as the relay does.
					peer.Send(env.Type, json.RawMessage(env.Data))
				}
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv, auth
}

func serverURL(srv *httptest.Server) string {
	return "ws" + strings.TrimPrefix(srv.URL, "http") + "/"
}

// The client completes the handshake against a real server.
func TestClientHandshake(t *testing.T) {
	srv, _ := newAuthorityServer(t, "482910")
	c, err := Dial(ClientOptions{URL: serverURL(srv)})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer c.Close()

	joined, err := c.Handshake(Hello{
		Room: "studio-1", Role: RoleSender, ClientInstanceID: "client-1", DeviceName: "Mac", Version: 1,
	}, "482910", "sha-256 AA:BB")
	if err != nil {
		t.Fatalf("Handshake: %v", err)
	}
	if joined.Epoch == 0 {
		t.Error("no epoch")
	}
}

// A wrong PIN comes back as a RefusedError with the authority's code.
func TestClientHandshakeRefused(t *testing.T) {
	srv, _ := newAuthorityServer(t, "482910")
	c, err := Dial(ClientOptions{URL: serverURL(srv)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	_, err = c.Handshake(Hello{Room: "r", Role: RoleSender, ClientInstanceID: "x"}, "000000", "")
	var refused *RefusedError
	if err == nil {
		t.Fatal("the wrong PIN was accepted")
	}
	if !asRefused(err, &refused) || refused.Code != CodeAuthFailed {
		t.Errorf("error %v, want auth_failed", err)
	}
}

func asRefused(err error, out **RefusedError) bool {
	if r, ok := err.(*RefusedError); ok {
		*out = r
		return true
	}
	return false
}

// The fingerprint is part of the HMAC: a client that signs with one fingerprint
// and presents another is refused, which is the MITM guard.
func TestClientFingerprintIsBound(t *testing.T) {
	// Build the HMAC by hand the way the client does, then verify with a
	// different fingerprint: exactly the on-path swap an attacker would make.
	nonce, _ := NewNonce()
	mac := PINHMAC("482910", "r", RoleSender, nonce, "sha-256 ORIGINAL")
	if VerifyPIN("482910", "r", RoleSender, nonce, "sha-256 SWAPPED", mac) {
		t.Fatal("a swapped fingerprint verified")
	}
	if !VerifyPIN("482910", "r", RoleSender, nonce, "sha-256 ORIGINAL", mac) {
		t.Error("the original fingerprint did not verify")
	}
}

// Messages after the handshake reach OnMessage, and offers forward.
func TestClientRelaysAfterHandshake(t *testing.T) {
	srv, _ := newAuthorityServer(t, "482910")
	var (
		mu   sync.Mutex
		seen []string
	)
	got := make(chan string, 4)

	c, err := Dial(ClientOptions{
		URL: serverURL(srv),
		OnMessage: func(typ string, data json.RawMessage) {
			mu.Lock()
			seen = append(seen, typ)
			mu.Unlock()
			select {
			case got <- typ:
			default:
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	if _, err := c.Handshake(Hello{Room: "r", Role: RoleSender, ClientInstanceID: "x"}, "482910", ""); err != nil {
		t.Fatalf("Handshake: %v", err)
	}
	c.FinishHandshake()

	if err := c.Send(TypeOffer, SessionDescription{Epoch: 1, SDP: "v=0\r\n"}); err != nil {
		t.Fatalf("Send offer: %v", err)
	}
	select {
	case typ := <-got:
		if typ != TypeOffer {
			t.Errorf("got %s, want offer", typ)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the forwarded offer never arrived")
	}
}

// Close ends the connection and reports it once.
func TestClientCloseReportsOnce(t *testing.T) {
	srv, _ := newAuthorityServer(t, "482910")
	var (
		mu     sync.Mutex
		closes int
	)
	c, err := Dial(ClientOptions{
		URL:     serverURL(srv),
		OnClose: func(error) { mu.Lock(); closes++; mu.Unlock() },
	})
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	select {
	case <-c.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("Done never closed")
	}
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if closes > 1 {
		t.Errorf("OnClose ran %d times", closes)
	}
	if err := c.Send(TypeState, State{}); err != ErrClosedClient {
		t.Errorf("Send after Close: %v", err)
	}
}

func TestPinnedTLSRejectsAnotherCertificate(t *testing.T) {
	// A pin that names certificate A must refuse certificate B, which is the
	// whole point of pinning a self-signed LAN certificate.
	cfgA := PinnedTLSConfig([]byte{0x01, 0x02, 0x03})
	if cfgA.VerifyPeerCertificate == nil {
		t.Fatal("no verifier")
	}
	err := cfgA.VerifyPeerCertificate([][]byte{{0x09, 0x09}}, nil)
	if err == nil {
		t.Error("a different certificate was accepted")
	}
	err = cfgA.VerifyPeerCertificate(nil, nil)
	if err == nil {
		t.Error("no certificate at all was accepted")
	}
}

func TestRewriteToWSS(t *testing.T) {
	got, err := RewriteToWSS("192.168.1.20:8471")
	if err != nil {
		t.Fatal(err)
	}
	if got != "wss://192.168.1.20:8471/signal" {
		t.Errorf("got %q", got)
	}
	if _, err := RewriteToWSS(""); err == nil {
		t.Error("an empty address was rewritten")
	}
}
