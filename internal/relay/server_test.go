package relay

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pion/logging"
	"github.com/pion/turn/v5"

	"github.com/jiesmart/vmic/internal/transport/signaling"
)

// The tests drive the relay over real WebSockets: the handshake, the takeover
// arbitration and the forwards all go through the same code the clients use,
// so a passing test is evidence about the wire, not about an internal call.

// testRelay is a running relay on a random port.
type testRelay struct {
	srv   *Server
	http  *httptest.Server
	clock *fakeClock
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newTestRelay(t *testing.T) *testRelay {
	t.Helper()
	clk := &fakeClock{t: time.Unix(1_000_000, 0)}
	srv, err := NewServer(Config{
		Secret:       "test-secret",
		PublicIP:     "203.0.113.5",
		TurnEnabled:  false, // TURN needs a real UDP port; its own test covers it
		RoomIdle:     time.Minute,
		Now:          clk.Now,
		Logf:         func(string, ...any) {}, // quiet during tests
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	httpSrv := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		httpSrv.Close()
		_ = srv.Close()
	})
	return &testRelay{srv: srv, http: httpSrv, clock: clk}
}

func (tr *testRelay) url() string {
	return "ws" + strings.TrimPrefix(tr.http.URL, "http") + "/signal"
}

// testClient is one connected client.
type testClient struct {
	t    *testing.T
	conn *websocket.Conn
	// inbox collects decoded messages the test has not read yet.
	mu    sync.Mutex
	inbox []received
}

type received struct {
	Type string
	Data json.RawMessage
}

// dial connects a client.
func (tr *testRelay) dial(t *testing.T) *testClient {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(tr.url(), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	c := &testClient{t: t, conn: conn}
	t.Cleanup(func() { conn.Close() })
	go c.read()
	return c
}

func (c *testClient) read() {
	for {
		_, raw, err := c.conn.ReadMessage()
		if err != nil {
			return
		}
		var env received
		if err := json.Unmarshal(raw, &env); err != nil {
			continue
		}
		c.mu.Lock()
		c.inbox = append(c.inbox, env)
		c.mu.Unlock()
	}
}

// send encodes and sends a message.
func (c *testClient) send(typ string, body any) {
	c.t.Helper()
	raw, err := signaling.Encode(typ, body)
	if err != nil {
		c.t.Fatalf("encode %s: %v", typ, err)
	}
	if err := c.conn.WriteMessage(websocket.TextMessage, raw); err != nil {
		c.t.Fatalf("send %s: %v", typ, err)
	}
}

// await waits for the first message of a type, decoding it into out.
func (c *testClient) await(typ string, out any) received {
	c.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		for i, m := range c.inbox {
			if m.Type == typ {
				c.inbox = append(c.inbox[:i], c.inbox[i+1:]...)
				c.mu.Unlock()
				if out != nil && len(m.Data) > 0 {
					if err := json.Unmarshal(m.Data, out); err != nil {
						c.t.Fatalf("decode %s: %v", typ, err)
					}
				}
				return m
			}
		}
		c.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	c.t.Fatalf("timed out waiting for %s", typ)
	return received{}
}

// helloJoin runs the two-step handshake with a good PIN.
func (c *testClient) helloJoin(room, role, instance, name, pin string) signaling.Joined {
	c.t.Helper()
	c.send(signaling.TypeHello, signaling.Hello{
		Room: room, Role: role, ClientInstanceID: instance, DeviceName: name, Version: 1,
	})
	var ch signaling.Challenge
	c.await(signaling.TypeChallenge, &ch)
	mac := signaling.PINHMAC(pin, room, role, ch.Nonce, "")
	c.send(signaling.TypeJoin, signaling.Join{Room: room, Role: role, PIN: pin, PinHMAC: mac})
	var joined signaling.Joined
	c.await(signaling.TypeJoined, &joined)
	return joined
}

// Spec 06 §1: hello → challenge → join accepts the right PIN.
func TestRelayHandshakeAcceptsRightPIN(t *testing.T) {
	tr := newTestRelay(t)
	recv := tr.dial(t)
	joined := recv.helloJoin("studio-1", signaling.RoleReceiver, "recv-1", "Mac Mini", "482910")
	if joined.Epoch == 0 {
		t.Error("no epoch assigned")
	}
}

// A wrong PIN is refused with auth_failed. The receiver creates the room, so a
// "wrong PIN" is a later client's; the receiver's own sets it.
func TestRelayHandshakeRejectsWrongPIN(t *testing.T) {
	tr := newTestRelay(t)
	recv := tr.dial(t)
	recv.helloJoin("r", signaling.RoleReceiver, "recv", "Mac", "482910")

	c := tr.dial(t)
	c.send(signaling.TypeHello, signaling.Hello{Room: "r", Role: signaling.RoleSender, ClientInstanceID: "x"})
	var ch signaling.Challenge
	c.await(signaling.TypeChallenge, &ch)
	mac := signaling.PINHMAC("000000", "r", signaling.RoleSender, ch.Nonce, "")
	c.send(signaling.TypeJoin, signaling.Join{Room: "r", Role: signaling.RoleSender, PIN: "000000", PinHMAC: mac})
	var e signaling.Error
	c.await(signaling.TypeError, &e)
	if e.Code != signaling.CodeAuthFailed {
		t.Errorf("code %q, want auth_failed", e.Code)
	}
}

// A sender joining a room no receiver created is told the room does not exist,
// rather than having its PIN become the room's.
func TestRelayRefusesUnknownRoom(t *testing.T) {
	tr := newTestRelay(t)
	c := tr.dial(t)
	c.send(signaling.TypeHello, signaling.Hello{Room: "nobody-home", Role: signaling.RoleSender, ClientInstanceID: "x"})
	var ch signaling.Challenge
	c.await(signaling.TypeChallenge, &ch)
	mac := signaling.PINHMAC("482910", "nobody-home", signaling.RoleSender, ch.Nonce, "")
	c.send(signaling.TypeJoin, signaling.Join{Room: "nobody-home", Role: signaling.RoleSender, PIN: "482910", PinHMAC: mac})
	var e signaling.Error
	c.await(signaling.TypeError, &e)
	if e.Code != signaling.CodeRoomNotFound {
		t.Errorf("code %q, want room_not_found", e.Code)
	}
}

// A nonce past its TTL is refused.
func TestRelayRejectsExpiredChallenge(t *testing.T) {
	tr := newTestRelay(t)
	c := tr.dial(t)
	c.send(signaling.TypeHello, signaling.Hello{Room: "r", Role: signaling.RoleReceiver, ClientInstanceID: "x"})
	var ch signaling.Challenge
	c.await(signaling.TypeChallenge, &ch)

	tr.clock.Advance(signaling.ChallengeTTL + time.Second)

	mac := signaling.PINHMAC("482910", "r", signaling.RoleReceiver, ch.Nonce, "")
	c.send(signaling.TypeJoin, signaling.Join{Room: "r", Role: signaling.RoleReceiver, PIN: "482910", PinHMAC: mac})
	var e signaling.Error
	c.await(signaling.TypeError, &e)
	if e.Code != signaling.CodeChallengeExpired {
		t.Errorf("code %q, want challenge_expired", e.Code)
	}
}

// Spec 06 §1: five wrong PINs lock the room, and the sixth is rate_limited.
func TestRelayRateLimits(t *testing.T) {
	tr := newTestRelay(t)
	recv := tr.dial(t)
	recv.helloJoin("locked", signaling.RoleReceiver, "recv", "Mac", "482910")

	for i := 0; i < 5; i++ { // maxFailures, for five wrong PINs
		c := tr.dial(t)
		c.send(signaling.TypeHello, signaling.Hello{Room: "locked", Role: signaling.RoleSender, ClientInstanceID: "x"})
		var ch signaling.Challenge
		c.await(signaling.TypeChallenge, &ch)
		mac := signaling.PINHMAC("000000", "locked", signaling.RoleSender, ch.Nonce, "")
		c.send(signaling.TypeJoin, signaling.Join{Room: "locked", Role: signaling.RoleSender, PIN: "000000", PinHMAC: mac})
		var e signaling.Error
		c.await(signaling.TypeError, &e)
	}
	// The room is locked now.
	room := tr.srv.roomFor("locked")
	if locked, _ := room.auth.Locked(); !locked {
		t.Fatal("the room did not lock")
	}
	c := tr.dial(t)
	c.send(signaling.TypeHello, signaling.Hello{Room: "locked", Role: signaling.RoleSender, ClientInstanceID: "y"})
	var ch signaling.Challenge
	c.await(signaling.TypeChallenge, &ch)
	mac := signaling.PINHMAC("482910", "locked", signaling.RoleSender, ch.Nonce, "")
	c.send(signaling.TypeJoin, signaling.Join{Room: "locked", Role: signaling.RoleSender, PIN: "482910", PinHMAC: mac})
	var e signaling.Error
	c.await(signaling.TypeError, &e)
	if e.Code != signaling.CodeRateLimited {
		t.Errorf("a good PIN got %q while the room was locked", e.Code)
	}
	if e.RetryAfter <= 0 {
		t.Error("no retry_after given")
	}
}

// Spec 06 §1 integration: SDP and ICE forward between the peers unchanged.
func TestRelayForwardsSDPAndICETransparently(t *testing.T) {
	tr := newTestRelay(t)
	recv := tr.dial(t)
	recv.helloJoin("studio-2", signaling.RoleReceiver, "recv", "Mac", "482910")
	send := tr.dial(t)
	joined := send.helloJoin("studio-2", signaling.RoleSender, "send", "Windows", "482910")

	// The sender offers; the receiver must get it verbatim.
	const sdp = "v=0\r\no=- 1 1 IN IP4 0.0.0.0\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111\r\n"
	send.send(signaling.TypeOffer, signaling.SessionDescription{Epoch: joined.Epoch, SDP: sdp})
	var got signaling.SessionDescription
	recv.await(signaling.TypeOffer, &got)
	if got.SDP != sdp {
		t.Errorf("SDP was altered:\n%q", got.SDP)
	}
	if got.Epoch != joined.Epoch {
		t.Errorf("epoch %d, want %d", got.Epoch, joined.Epoch)
	}

	// A candidate forwards the other way.
	const cand = "candidate:1 1 udp 2130706431 192.168.1.9 5000 typ host"
	send.send(signaling.TypeICECandidate, signaling.ICECandidate{Epoch: joined.Epoch, Candidate: cand})
	// Receiver does not need it yet; send one from the receiver instead.
	recv.send(signaling.TypeICECandidate, signaling.ICECandidate{Epoch: joined.Epoch, Candidate: cand})
	var gotCand signaling.ICECandidate
	send.await(signaling.TypeICECandidate, &gotCand)
	if gotCand.Candidate != cand {
		t.Errorf("candidate altered: %q", gotCand.Candidate)
	}
}

// Spec 06 §1: A+B+C concurrency. B prompts, C gets takeover_busy, and approving B
// kicks A.
func TestRelayTakeoverConcurrency(t *testing.T) {
	tr := newTestRelay(t)
	recv := tr.dial(t)
	recv.helloJoin("studio-3", signaling.RoleReceiver, "recv", "Mac Mini", "482910")

	a := tr.dial(t)
	a.helloJoin("studio-3", signaling.RoleSender, "sender-A", "Old Mac", "482910")

	// B asks.
	b := tr.dial(t)
	b.send(signaling.TypeHello, signaling.Hello{Room: "studio-3", Role: signaling.RoleSender, ClientInstanceID: "sender-B", DeviceName: "New Mac"})
	var chB signaling.Challenge
	b.await(signaling.TypeChallenge, &chB)
	macB := signaling.PINHMAC("482910", "studio-3", signaling.RoleSender, chB.Nonce, "")
	b.send(signaling.TypeJoin, signaling.Join{Room: "studio-3", Role: signaling.RoleSender, PIN: "482910", PinHMAC: macB})

	// The receiver is asked about B.
	var req signaling.TakeoverRequest
	recv.await(signaling.TypeTakeoverRequest, &req)
	if req.NewSenderName != "New Mac" {
		t.Errorf("request names %q", req.NewSenderName)
	}

	// C tries meanwhile: takeover_busy.
	c := tr.dial(t)
	c.send(signaling.TypeHello, signaling.Hello{Room: "studio-3", Role: signaling.RoleSender, ClientInstanceID: "sender-C", DeviceName: "Third Mac"})
	var chC signaling.Challenge
	c.await(signaling.TypeChallenge, &chC)
	macC := signaling.PINHMAC("482910", "studio-3", signaling.RoleSender, chC.Nonce, "")
	c.send(signaling.TypeJoin, signaling.Join{Room: "studio-3", Role: signaling.RoleSender, PIN: "482910", PinHMAC: macC})
	c.await(signaling.TypeTakeoverBusy, nil)

	// The receiver approves B.
	recv.send(signaling.TypeTakeoverDecision, signaling.TakeoverDecision{
		RequestID: req.RequestID, Approved: true, CandidateID: "sender-B",
	})

	// B is told it joined, A is told it was kicked, and A may not re-join for a
	// minute.
	b.await(signaling.TypeJoined, nil)
	a.await(signaling.TypeKicked, nil)

	again := tr.dial(t)
	again.send(signaling.TypeHello, signaling.Hello{Room: "studio-3", Role: signaling.RoleSender, ClientInstanceID: "sender-A", DeviceName: "Old Mac"})
	again.await(signaling.TypeKicked, nil)
}

// Spec 06 §1: a 15s takeover timeout denies the request on its own.
func TestRelayTakeoverTimesOut(t *testing.T) {
	tr := newTestRelay(t)
	recv := tr.dial(t)
	recv.helloJoin("studio-4", signaling.RoleReceiver, "recv", "Mac", "482910")
	a := tr.dial(t)
	a.helloJoin("studio-4", signaling.RoleSender, "sender-A", "Old", "482910")

	b := tr.dial(t)
	b.send(signaling.TypeHello, signaling.Hello{Room: "studio-4", Role: signaling.RoleSender, ClientInstanceID: "sender-B", DeviceName: "New"})
	var ch signaling.Challenge
	b.await(signaling.TypeChallenge, &ch)
	mac := signaling.PINHMAC("482910", "studio-4", signaling.RoleSender, ch.Nonce, "")
	b.send(signaling.TypeJoin, signaling.Join{Room: "studio-4", Role: signaling.RoleSender, PIN: "482910", PinHMAC: mac})
	recv.await(signaling.TypeTakeoverRequest, nil)

	tr.clock.Advance(signaling.TakeoverTimeout + time.Second)
	// The relay expires the request on its own expiry path.
	room := tr.srv.roomFor("studio-4")
	if expired, _ := room.auth.ExpireTakeover(); !expired {
		t.Fatal("the request did not expire")
	}
	// The pending state is gone, so A is still the sender.
	if snap := room.auth.Snapshot(); snap.SenderID != "sender-A" {
		t.Errorf("the sender changed to %q on a timeout", snap.SenderID)
	}
}

// The relay's TURN credentials are 1-hour REST credentials, and the password
// matches the shared secret.
func TestRelayTurnCredentials(t *testing.T) {
	tr := newTestRelay(t)
	cred := tr.srv.TurnCredential("studio-1")
	if !strings.HasSuffix(cred.Username, ":studio-1") {
		t.Errorf("username %q does not name the room", cred.Username)
	}
	ts := strings.SplitN(cred.Username, ":", 2)[0]
	when, err := parseUnix(ts)
	if err != nil {
		t.Fatalf("username timestamp: %v", err)
	}
	want := tr.clock.Now().Add(time.Hour).Unix()
	if when != want {
		t.Errorf("credential expires at %d, want %d", when, want)
	}
	if got := turnPassword("test-secret", cred.Username); got != cred.Password {
		t.Errorf("password does not match the secret scheme")
	}
	// A different secret gives a different password.
	if turnPassword("other-secret", cred.Username) == cred.Password {
		t.Error("the password does not depend on the secret")
	}
}

func parseUnix(s string) (int64, error) {
	var n int64
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, errNotANumber
		}
		n = n*10 + int64(r-'0')
	}
	return n, nil
}

var errNotANumber = &numberError{}

type numberError struct{}

func (*numberError) Error() string { return "not a number" }

// A token-protected relay refuses a client with the wrong token before any
// challenge.
func TestRelayRequiresToken(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_000_000, 0)}
	srv, err := NewServer(Config{Secret: "s", TurnEnabled: false, RequireToken: "letmein", Now: clk.Now, Logf: func(string, ...any) {}})
	if err != nil {
		t.Fatal(err)
	}
	httpSrv := httptest.NewServer(srv.Handler())
	defer httpSrv.Close()
	defer srv.Close()

	url := "ws" + strings.TrimPrefix(httpSrv.URL, "http") + "/signal"
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	c := &testClient{t: t, conn: conn}
	go c.read()
	c.send(signaling.TypeHello, signaling.Hello{Room: "r", Role: signaling.RoleSender, Token: "wrong"})

	var e signaling.Error
	c.await(signaling.TypeError, &e)
	if e.Code != signaling.CodeAuthFailed {
		t.Errorf("code %q", e.Code)
	}
}

// An unknown message type is refused rather than ignored.
func TestRelayRejectsUnknownType(t *testing.T) {
	tr := newTestRelay(t)
	c := tr.dial(t)
	c.send("nonsense", struct{}{})
	var e signaling.Error
	c.await(signaling.TypeError, &e)
	if e.Code != signaling.CodeProtocol {
		t.Errorf("code %q", e.Code)
	}
}

// A message the relay cannot decode does not take the connection down.
func TestRelaySurvivesGarbage(t *testing.T) {
	tr := newTestRelay(t)
	c := tr.dial(t)
	if err := c.conn.WriteMessage(websocket.TextMessage, []byte("this is not json")); err != nil {
		t.Fatal(err)
	}
	var e signaling.Error
	c.await(signaling.TypeError, &e)

	// And the connection still works.
	c.send(signaling.TypeHello, signaling.Hello{Room: "r", Role: signaling.RoleReceiver, ClientInstanceID: "x"})
	c.await(signaling.TypeChallenge, nil)
}

func TestHealthEndpoint(t *testing.T) {
	tr := newTestRelay(t)
	resp, err := tr.http.Client().Get(tr.http.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("healthz returned %d", resp.StatusCode)
	}
}

func TestTurnNeedsSecretAndPublicIP(t *testing.T) {
	if _, err := NewTurnServer(TurnConfig{PublicIP: "203.0.113.5"}); err == nil {
		t.Error("a TURN server with no secret was built")
	}
	if _, err := NewTurnServer(TurnConfig{Secret: "s"}); err == nil {
		t.Error("a TURN server with no public IP was built")
	}
}

func TestParseTurnURL(t *testing.T) {
	host, port, ok := ParseTurnURL("turn:203.0.113.5:3478?transport=udp")
	if !ok || host != "203.0.113.5" || port != 3478 {
		t.Errorf("got %q %d %v", host, port, ok)
	}
	if _, _, ok := ParseTurnURL("stun:example.com"); ok {
		t.Error("a stun: URL parsed as turn")
	}
}

// The ICE server list must never carry a malformed URL. A relay started with
// --no-turn and no --public-ip used to send "stun::3478" - the empty address
// concatenated with the port - which pion rejects, taking the whole
// configuration with it. With no address there is nothing useful to publish, so
// the list is empty.
func TestICEServersOmitMalformedURLs(t *testing.T) {
	noAddr, err := NewServer(Config{Secret: "s", TurnEnabled: false, Logf: func(string, ...any) {}})
	if err != nil {
		t.Fatal(err)
	}
	defer noAddr.Close()
	if got := noAddr.ICEServers("room"); len(got) != 0 {
		t.Errorf("a relay with no public address published %+v", got)
	}

	withAddr, err := NewServer(Config{Secret: "s", PublicIP: "203.0.113.5", TurnPort: 3478, TurnEnabled: false, Logf: func(string, ...any) {}})
	if err != nil {
		t.Fatal(err)
	}
	defer withAddr.Close()
	servers := withAddr.ICEServers("room")
	if len(servers) != 1 {
		t.Fatalf("%d servers without TURN, want the one STUN", len(servers))
	}
	if got := servers[0].URLs[0]; got != "stun:203.0.113.5:3478" {
		t.Errorf("stun URL %q", got)
	}
	for _, s := range servers {
		for _, u := range s.URLs {
			if strings.HasSuffix(u, ":") || strings.Contains(u, "::") {
				t.Errorf("malformed URL %q", u)
			}
		}
	}
}

// Real end-to-end TURN UDP allocation verifying that:
// 1) LongTermTURNRESTAuthHandler accepts "<unix_ts>:<room>" REST credentials minted by relay,
// 2) RelayAddressGeneratorPortRange allocates strictly within [PortMin, PortMax], and
// 3) Bad credentials are rejected.
func TestTurnRealRESTAllocationAndPortRange(t *testing.T) {
	const (
		portMin = 50100
		portMax = 50140
	)
	ts, err := NewTurnServer(TurnConfig{
		ListenAddr: "127.0.0.1:0",
		PublicIP:   "127.0.0.1",
		Secret:     "super-secret-key",
		PortMin:    portMin,
		PortMax:    portMax,
		Realm:      "vmic",
	})
	if err != nil {
		t.Fatalf("NewTurnServer: %v", err)
	}
	if err := ts.Start(); err != nil {
		t.Fatalf("TurnServer.Start: %v", err)
	}
	defer ts.Close()

	user, pass := ts.CredentialFor("studio-turn")
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket: %v", err)
	}
	defer conn.Close()

	client, err := turn.NewClient(&turn.ClientConfig{
		STUNServerAddr: ts.Addr(),
		TURNServerAddr: ts.Addr(),
		Conn:           conn,
		Username:       user,
		Password:       pass,
		Realm:          "vmic",
		LoggerFactory:  logging.NewDefaultLoggerFactory(),
	})
	if err != nil {
		t.Fatalf("turn.NewClient: %v", err)
	}
	defer client.Close()
	if err := client.Listen(); err != nil {
		t.Fatalf("client.Listen: %v", err)
	}
	relayed, err := client.Allocate()
	if err != nil {
		t.Fatalf("TURN Allocate with relay REST credentials failed: %v", err)
	}
	defer relayed.Close()

	udpAddr, ok := relayed.LocalAddr().(*net.UDPAddr)
	if !ok {
		t.Fatalf("unexpected relayed addr type %T", relayed.LocalAddr())
	}
	if udpAddr.Port < portMin || udpAddr.Port > portMax {
		t.Errorf("allocated relay port %d outside configured range [%d, %d]", udpAddr.Port, portMin, portMax)
	}

	// Wrong password must fail allocation.
	badConn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket: %v", err)
	}
	defer badConn.Close()
	badClient, err := turn.NewClient(&turn.ClientConfig{
		STUNServerAddr: ts.Addr(),
		TURNServerAddr: ts.Addr(),
		Conn:           badConn,
		Username:       user,
		Password:       "wrong-password",
		Realm:          "vmic",
		LoggerFactory:  logging.NewDefaultLoggerFactory(),
	})
	if err != nil {
		t.Fatalf("bad turn.NewClient: %v", err)
	}
	defer badClient.Close()
	if err := badClient.Listen(); err != nil {
		t.Fatalf("badClient.Listen: %v", err)
	}
	if _, err := badClient.Allocate(); err == nil {
		t.Error("TURN allocation succeeded with wrong password")
	}
}

// Receiver in production sends TakeoverDecision without CandidateID. Approving
// must still promote B, kick and close A, and allow B to forward SDP.
func TestRelayTakeoverWithoutCandidateIDAndKicksOldSender(t *testing.T) {
	tr := newTestRelay(t)
	recv := tr.dial(t)
	recv.helloJoin("studio-nocand", signaling.RoleReceiver, "recv", "Mac", "482910")
	a := tr.dial(t)
	a.helloJoin("studio-nocand", signaling.RoleSender, "sender-A", "Old", "482910")

	b := tr.dial(t)
	b.send(signaling.TypeHello, signaling.Hello{Room: "studio-nocand", Role: signaling.RoleSender, ClientInstanceID: "sender-B", DeviceName: "New"})
	var ch signaling.Challenge
	b.await(signaling.TypeChallenge, &ch)
	b.send(signaling.TypeJoin, signaling.Join{
		Room: "studio-nocand", Role: signaling.RoleSender, PIN: "482910",
		PinHMAC: signaling.PINHMAC("482910", "studio-nocand", signaling.RoleSender, ch.Nonce, ""),
	})

	var req signaling.TakeoverRequest
	recv.await(signaling.TypeTakeoverRequest, &req)

	// Empty CandidateID, matching session.Controller.AnswerTakeover.
	recv.send(signaling.TypeTakeoverDecision, signaling.TakeoverDecision{
		RequestID: req.RequestID, Approved: true,
	})

	var joinedB signaling.Joined
	b.await(signaling.TypeJoined, &joinedB)
	if joinedB.Epoch == 0 {
		t.Error("promoted sender got epoch 0")
	}
	a.await(signaling.TypeKicked, nil)

	// B can now forward SDP to receiver.
	b.send(signaling.TypeOffer, signaling.SessionDescription{Epoch: joinedB.Epoch, SDP: "v=0-from-B"})
	var got signaling.SessionDescription
	recv.await(signaling.TypeOffer, &got)
	if got.SDP != "v=0-from-B" {
		t.Errorf("got SDP %q, want v=0-from-B", got.SDP)
	}
}

// If old sender A drops while B is pending takeover, B is automatically
// promoted with full ICE servers and admitted so its SDP forwards cleanly.
func TestRelayTakeoverAutoPromotesWithICEServersOnOldSenderDrop(t *testing.T) {
	tr := newTestRelay(t)
	recv := tr.dial(t)
	recv.helloJoin("studio-auto", signaling.RoleReceiver, "recv", "Mac", "482910")
	a := tr.dial(t)
	a.helloJoin("studio-auto", signaling.RoleSender, "sender-A", "Old", "482910")

	b := tr.dial(t)
	b.send(signaling.TypeHello, signaling.Hello{Room: "studio-auto", Role: signaling.RoleSender, ClientInstanceID: "sender-B", DeviceName: "New"})
	var ch signaling.Challenge
	b.await(signaling.TypeChallenge, &ch)
	b.send(signaling.TypeJoin, signaling.Join{
		Room: "studio-auto", Role: signaling.RoleSender, PIN: "482910",
		PinHMAC: signaling.PINHMAC("482910", "studio-auto", signaling.RoleSender, ch.Nonce, ""),
	})
	recv.await(signaling.TypeTakeoverRequest, nil)

	// A drops before receiver answers.
	_ = a.conn.Close()

	var joinedB signaling.Joined
	b.await(signaling.TypeJoined, &joinedB)
	if len(joinedB.ICEServers) == 0 {
		t.Error("auto-promoted sender received no ICE servers")
	}
	b.send(signaling.TypeOffer, signaling.SessionDescription{Epoch: joinedB.Epoch, SDP: "v=0-auto-B"})
	var got signaling.SessionDescription
	recv.await(signaling.TypeOffer, &got)
	if got.SDP != "v=0-auto-B" {
		t.Errorf("got SDP %q, want v=0-auto-B", got.SDP)
	}
}

// If pending candidate B disconnects before a decision, the pending slot clears
// so C does not get stuck in takeover_busy.
func TestRelayPendingCandidateDisconnectClearsSlot(t *testing.T) {
	tr := newTestRelay(t)
	recv := tr.dial(t)
	recv.helloJoin("studio-clear", signaling.RoleReceiver, "recv", "Mac", "482910")
	a := tr.dial(t)
	a.helloJoin("studio-clear", signaling.RoleSender, "sender-A", "Old", "482910")

	b := tr.dial(t)
	b.send(signaling.TypeHello, signaling.Hello{Room: "studio-clear", Role: signaling.RoleSender, ClientInstanceID: "sender-B", DeviceName: "B"})
	var chB signaling.Challenge
	b.await(signaling.TypeChallenge, &chB)
	b.send(signaling.TypeJoin, signaling.Join{
		Room: "studio-clear", Role: signaling.RoleSender, PIN: "482910",
		PinHMAC: signaling.PINHMAC("482910", "studio-clear", signaling.RoleSender, chB.Nonce, ""),
	})
	recv.await(signaling.TypeTakeoverRequest, nil)

	// B disconnects; wait until server clears pending.
	_ = b.conn.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !tr.srv.roomFor("studio-clear").auth.Snapshot().Pending {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// C must trigger a fresh takeover request instead of takeover_busy.
	c := tr.dial(t)
	c.send(signaling.TypeHello, signaling.Hello{Room: "studio-clear", Role: signaling.RoleSender, ClientInstanceID: "sender-C", DeviceName: "C"})
	var chC signaling.Challenge
	c.await(signaling.TypeChallenge, &chC)
	c.send(signaling.TypeJoin, signaling.Join{
		Room: "studio-clear", Role: signaling.RoleSender, PIN: "482910",
		PinHMAC: signaling.PINHMAC("482910", "studio-clear", signaling.RoleSender, chC.Nonce, ""),
	})
	var reqC signaling.TakeoverRequest
	recv.await(signaling.TypeTakeoverRequest, &reqC)
	if reqC.NewSenderName != "C" {
		t.Errorf("got takeover for %q, want C", reqC.NewSenderName)
	}
}

// A non-receiver (e.g. sender A) must not be able to decide a takeover.
func TestRelayTakeoverDecisionRequiresAdmittedReceiver(t *testing.T) {
	tr := newTestRelay(t)
	recv := tr.dial(t)
	recv.helloJoin("studio-authz", signaling.RoleReceiver, "recv", "Mac", "482910")
	a := tr.dial(t)
	a.helloJoin("studio-authz", signaling.RoleSender, "sender-A", "Old", "482910")

	b := tr.dial(t)
	b.send(signaling.TypeHello, signaling.Hello{Room: "studio-authz", Role: signaling.RoleSender, ClientInstanceID: "sender-B", DeviceName: "B"})
	var chB signaling.Challenge
	b.await(signaling.TypeChallenge, &chB)
	b.send(signaling.TypeJoin, signaling.Join{
		Room: "studio-authz", Role: signaling.RoleSender, PIN: "482910",
		PinHMAC: signaling.PINHMAC("482910", "studio-authz", signaling.RoleSender, chB.Nonce, ""),
	})
	var req signaling.TakeoverRequest
	recv.await(signaling.TypeTakeoverRequest, &req)

	// Sender A tries to deny B's takeover.
	a.send(signaling.TypeTakeoverDecision, signaling.TakeoverDecision{RequestID: req.RequestID, Approved: false})
	var errMsg signaling.Error
	a.await(signaling.TypeError, &errMsg)
	if errMsg.Code != signaling.CodeProtocol {
		t.Errorf("code %q, want protocol_error", errMsg.Code)
	}
	if !tr.srv.roomFor("studio-authz").auth.Snapshot().Pending {
		t.Error("sender A cleared pending takeover")
	}
}

// Unauthenticated hello messages must not allocate room structs in memory.
func TestRelayHelloDoesNotAllocateRoomsBeforeAuth(t *testing.T) {
	tr := newTestRelay(t)
	c := tr.dial(t)
	c.send(signaling.TypeHello, signaling.Hello{Room: "ghost-room", Role: signaling.RoleSender, ClientInstanceID: "x"})
	c.await(signaling.TypeChallenge, nil)

	if tr.srv.findRoom("ghost-room") != nil {
		t.Error("room was allocated on unauthenticated hello")
	}
}

// X-Forwarded-For must be ignored unless TrustProxy is explicitly enabled.
func TestRelaySourceAddressTrustProxy(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/signal", nil)
	req.RemoteAddr = "198.51.100.10:54321"
	req.Header.Set("X-Forwarded-For", "1.2.3.4, 5.6.7.8")

	untrusted, _ := NewServer(Config{Secret: "s", TrustProxy: false})
	if got := untrusted.sourceAddress(req); got != "198.51.100.10" {
		t.Errorf("TrustProxy=false used %q, want RemoteAddr 198.51.100.10", got)
	}

	trusted, _ := NewServer(Config{Secret: "s", TrustProxy: true})
	if got := trusted.sourceAddress(req); got != "1.2.3.4" {
		t.Errorf("TrustProxy=true used %q, want XFF 1.2.3.4", got)
	}
}

// ServeTLSListener must release its TCP listener on Close so restarting on the
// same port succeeds without EADDRINUSE.
func TestRelayServeTLSListenerClosesPortCleanly(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()

	srv, err := NewServer(Config{Secret: "s", Logf: func(string, ...any) {}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ServeTLSListener(srv, ln, cert); err != nil {
		t.Fatal(err)
	}
	if err := srv.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Port must be immediately re-bindable.
	ln2, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("rebind %s after Close failed: %v", addr, err)
	}
	_ = ln2.Close()
}
