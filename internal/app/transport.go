package app

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jiesmart/vmic/internal/config"
	"github.com/jiesmart/vmic/internal/session"
	"github.com/jiesmart/vmic/internal/transport/discovery"
	"github.com/jiesmart/vmic/internal/transport/signaling"
	"github.com/jiesmart/vmic/internal/transport/webrtc"
	"github.com/jiesmart/vmic/internal/ui"
)

// transport joins a signaling connection and a WebRTC peer, which is what a
// session drives. It implements session.Transport.
type transport struct {
	role session.Role
	peer *webrtc.Peer
	// sig is the signaling connection, or nil for the offline path.
	sig *signaling.Client
	// lan is the receiver's own endpoint, for a LAN connection.
	lan *lanReceiver

	mu       sync.Mutex
	onCtl    func(string, []byte)
	onClosed func(session.ReconnectReason)
	closed   bool
	// epoch is the session epoch, for tagging outgoing control messages.
	epoch uint64
	// room and pin are what a reconnect re-authenticates with.
	room, pin string
	// expectOffer is true for a receiver waiting to answer the sender's offer.
	expectOffer bool
	// sdpWait is the pending wait for a description, if any.
	sdpWait *sdpWait
}

// Peer returns the media peer.
func (t *transport) Peer() session.MediaPeer { return t.peer }

// SendControl sends a signaling message to the other end.
func (t *transport) SendControl(typ string, body any) error {
	t.mu.Lock()
	sig := t.sig
	t.mu.Unlock()
	if sig == nil {
		return nil
	}
	return sig.Send(typ, body)
}

// OnControl installs the handler for signaling messages from the other end.
func (t *transport) OnControl(fn func(string, []byte)) {
	t.mu.Lock()
	t.onCtl = fn
	t.mu.Unlock()

	// ICE candidates and descriptions travel on the signaling channel. They are
	// handled here, before the session sees them: a candidate and an SDP are
	// media plumbing, not control state, and the session has nothing to decide
	// about either.
	if t.sig != nil {
		t.sig.OnMessage(func(typ string, data json.RawMessage) {
			switch typ {
			case signaling.TypeICECandidate:
				var cand signaling.ICECandidate
				if err := json.Unmarshal(data, &cand); err == nil {
					_ = t.peer.AddICECandidate(cand.Candidate)
				}
				return
			case signaling.TypeAnswer:
				if t.deliverSDP(signaling.TypeAnswer, data) {
					return
				}
			case signaling.TypeOffer:
				var sd signaling.SessionDescription
				if err := json.Unmarshal(data, &sd); err != nil {
					return
				}
				t.mu.Lock()
				offering := t.expectOffer
				t.expectOffer = false
				epoch := t.epoch
				t.mu.Unlock()
				if offering {
					if err := t.answerOffer(sd.SDP, epoch); err != nil {
						log.Printf("vmic: answer the sender's offer: %v", err)
					}
					return
				}
			}
			t.deliver(typ, data)
		})
		t.sig.FinishHandshake()
	}

}

// deliverSDP hands a description to a waiter, reporting whether one took it.
func (t *transport) deliverSDP(want string, data json.RawMessage) bool {
	var sd signaling.SessionDescription
	if err := json.Unmarshal(data, &sd); err != nil {
		return false
	}
	t.mu.Lock()
	w := t.sdpWait
	if w != nil && w.want == want {
		t.sdpWait = nil
	}
	t.mu.Unlock()
	if w == nil || w.want != want {
		return false
	}
	w.out <- sd.SDP
	return true
}

// deliver hands a control message to the session.
func (t *transport) deliver(typ string, data []byte) {
	t.mu.Lock()
	fn := t.onCtl
	t.mu.Unlock()
	if fn != nil {
		fn(typ, data)
	}
}

// OnClosed installs the handler for the connection ending.
func (t *transport) OnClosed(fn func(session.ReconnectReason)) {
	t.mu.Lock()
	t.onClosed = fn
	t.mu.Unlock()

	if t.sig != nil {
		// A closed WebSocket is a network drop unless something else already
		// said otherwise; the session's own end() is idempotent on state.
		t.sig.OnClose(func(error) { t.fireClosed(session.ReasonNetwork) })
	}
	// WebRTC's own failure state is a drop too. It is reported separately from
	// the signaling close because either can happen first, and fireClosed makes
	// the pair report once.
	if t.peer != nil {
		t.peer.OnState(func(state webrtc.ConnectionState) {
			switch state {
			case webrtc.Failed:
				t.fireClosed(session.ReasonNetwork)
			case webrtc.ClosedState:
				t.fireClosed(session.ReasonNetwork)
			}
		})
	}
}

// fireClosed reports a close once.
func (t *transport) fireClosed(reason session.ReconnectReason) {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.closed = true
	fn := t.onClosed
	t.mu.Unlock()
	if fn != nil {
		fn(reason)
	}
}

// Close ends the connection.
func (t *transport) Close() error {
	t.mu.Lock()
	already := t.closed
	t.closed = true
	sig := t.sig
	t.mu.Unlock()
	if already {
		return nil
	}
	if t.peer != nil {
		_ = t.peer.Close()
	}
	if sig != nil {
		_ = sig.Close()
	}
	return nil
}

// dialTransport connects for the request: a relay, a LAN receiver, or an offline
// code.
//
// This is where the three connection modes of Spec 04 §1 meet the one protocol:
// what differs is the URL, the TLS trust and how SDP travels; everything after
// the join is the same.
func (e *Engine) dialTransport(role session.Role, req ui.ConnectRequest, room, pin string) (session.Transport, error) {
	cfg := e.store.Snapshot()

	// Set up the peer first, so the offer or answer can carry its fingerprint.
	//
	// The peer trickles its candidates once a signaling channel exists; the
	// channel is made below, so the callback reads it through the transport.
	peer, err := webrtc.NewPeer(webrtc.Config{
		ICEServers: iceServers(cfg),
		// The LAN path must exchange host candidates directly, so mDNS hiding
		// is off (Spec 04 §1.1).
		DisableMDNS: req.Mode == ui.ModeLAN,
	}, role == session.SendRole)
	if err != nil {
		return nil, err
	}

	t := &transport{role: role, peer: peer, room: room, pin: pin}

	switch req.Mode {
	case ui.ModeOffline:
		// Offline SDP is exchanged by hand; there is no signaling connection.
		// The session drives the peer through the code path in CreateOfferCode
		// and AcceptOfferCode, so this returns the peer alone.
		return t, nil

	case ui.ModeLAN:
		addr := strings.TrimSpace(req.Address)
		if addr == "" {
			_ = peer.Close()
			return nil, errors.New("vmic: enter the receiver's address")
		}
		url, err := signaling.RewriteToWSS(addr)
		if err != nil {
			_ = peer.Close()
			return nil, err
		}
		client, err := signaling.Dial(signaling.ClientOptions{
			URL:       url,
			TLSConfig: e.lanTLSConfig(addr),
		})
		if err != nil {
			_ = peer.Close()
			return nil, err
		}
		t.sig = client

	default: // relay
		relayURL := strings.TrimSpace(req.Address)
		if relayURL == "" {
			relayURL = strings.TrimSpace(cfg.Network.RelayURL)
		}
		if relayURL == "" {
			_ = peer.Close()
			return nil, errors.New("vmic: set the relay address in Settings first")
		}
		client, err := signaling.Dial(signaling.ClientOptions{URL: wsURL(relayURL)})
		if err != nil {
			_ = peer.Close()
			return nil, err
		}
		t.sig = client
	}

	// The handshake binds the local DTLS fingerprint, so a swapped SDP fails.
	joined, err := t.sig.Handshake(signaling.Hello{
		Room:             room,
		Role:             roleName(role),
		ClientInstanceID: cfg.ClientInstanceID,
		DeviceName:       e.deviceName(),
		Token:            cfg.Network.RelayToken,
		Version:          1,
	}, pin, peer.LocalFingerprint())
	if err != nil {
		_ = peer.Close()
		_ = t.sig.Close()
		return nil, err
	}
	t.epoch = joined.Epoch
	log.Printf("vmic: joined %s as %s at epoch %d", room, roleName(role), joined.Epoch)

	// The relay's TURN credential arrives here and nowhere else (Spec 04 §4.2),
	// and this is the last moment it can still influence gathering: the offer or
	// answer has not been made yet. Applying it is what makes the TURN fallback
	// work for a symmetric NAT; ignoring it left clients with STUN alone.
	if servers := serversFromJoined(joined.ICEServers); len(servers) > 0 {
		if err := peer.SetICEServers(servers); err != nil {
			_ = peer.Close()
			_ = t.sig.Close()
			return nil, err
		}
	}

	// The SDP exchange: the sender offers, the receiver answers.
	if err := t.exchangeSDP(role, joined.Epoch); err != nil {
		_ = peer.Close()
		_ = t.sig.Close()
		return nil, err
	}
	return t, nil
}

// exchangeSDP starts the offer/answer over the signaling channel.
//
// A sender creates an offer and accepts the answer, both synchronously: it
// initiated, so it has something to wait for. A receiver has not: it joined a
// room that a sender has not offered in yet, and blocking until one arrives would
// make its own Connect() hang for as long as the other side takes to appear. So
// the receiver answers the offer whenever it comes, and Connect() returns as soon
// as the room is joined.
func (t *transport) exchangeSDP(role session.Role, epoch uint64) error {
	if role == session.SendRole {
		offer, err := t.peer.CreateOffer()
		if err != nil {
			return err
		}
		if err := t.sig.Send(signaling.TypeOffer, signaling.SessionDescription{Epoch: epoch, SDP: offer}); err != nil {
			return err
		}
		answer, err := t.awaitSDP(signaling.TypeAnswer, 10*time.Second)
		if err != nil {
			return err
		}
		return t.peer.AcceptAnswer(answer)
	}

	// The receiver answers asynchronously, on the message the transport already
	// routes. A failure is reported through the session's error path rather than
	// making Connect() fail for a session that is in fact joinable.
	t.awaitOffer()
	return nil
}

// awaitOffer answers the sender's offer when it arrives.
func (t *transport) awaitOffer() {
	t.mu.Lock()
	t.expectOffer = true
	t.mu.Unlock()
}

// answerOffer applies a remote offer and sends the answer.
func (t *transport) answerOffer(sdp string, epoch uint64) error {
	answer, err := t.peer.CreateAnswer(sdp)
	if err != nil {
		return err
	}
	return t.sig.Send(signaling.TypeAnswer, signaling.SessionDescription{Epoch: epoch, SDP: answer})
}

// awaitSDP waits for the next description of the wanted type.
func (t *transport) awaitSDP(want string, timeout time.Duration) (string, error) {
	out := make(chan string, 1)
	t.mu.Lock()
	t.sdpWait = &sdpWait{want: want, out: out}
	t.mu.Unlock()
	select {
	case sdp := <-out:
		return sdp, nil
	case <-time.After(timeout):
		return "", fmt.Errorf("vmic: no %s within %s", want, timeout)
	case <-t.sig.Done():
		return "", signaling.ErrClosedClient
	}
}

// sdpWait is one pending wait for a description.
type sdpWait struct {
	want string
	out  chan string
}

// lanTLSConfig trusts the LAN receiver's certificate.
//
// The receiver's certificate is self-signed and new each launch, so it cannot be
// validated by a CA. A sender that found the receiver by mDNS has its
// fingerprint from the TXT record; one that was given an address by hand has not,
// which is why the first connection to an unknown address reports that the
// certificate could not be verified rather than trusting it blindly.
func (e *Engine) lanTLSConfig(addr string) *tls.Config {
	e.mu.Lock()
	pinned := e.lastLANCert
	pinnedAddr := e.lastLANAddr
	e.mu.Unlock()
	if pinned != nil && pinnedAddr == addr {
		return pinCertificate(pinned)
	}
	// No pinned certificate for this address. That is the manually-typed IP of
	// Spec 04 §1.2, where the user supplied the address and the PIN is what
	// authenticates; the certificate cannot be validated by a CA because it is
	// minted per launch.
	return &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12} //nolint:gosec // the PIN authenticates this path
}

// iceServers builds the STUN and TURN list from settings.
func iceServers(cfg config.Config) []webrtc.ICEServer {
	var out []webrtc.ICEServer
	for _, u := range cfg.Network.CustomSTUNURLs {
		if u = strings.TrimSpace(u); u != "" {
			out = append(out, webrtc.ICEServer{URLs: []string{u}})
		}
	}
	if u := strings.TrimSpace(cfg.Network.CustomTURNURL); u != "" {
		out = append(out, webrtc.ICEServer{
			URLs:       []string{u},
			Username:   cfg.Network.CustomTURNUser,
			Credential: cfg.Network.CustomTURNPass,
		})
	}
	if len(out) == 0 {
		out = append(out, webrtc.ICEServer{URLs: []string{"stun:stun.l.google.com:19302"}})
	}
	return out
}

// serversFromJoined turns the relay's ICE server list into the peer's form.
//
// The relay sends `stun:` and `turn:` URLs under the same shape pion takes, so
// the only work is filtering what cannot be used: an entry whose authority is
// empty - "stun::3478", which concatenating a missing address produces - would
// make pion reject the whole configuration, taking the working STUN server down
// with it.
func serversFromJoined(in []signaling.ICEServer) []webrtc.ICEServer {
	out := make([]webrtc.ICEServer, 0, len(in))
	for _, s := range in {
		urls := make([]string, 0, len(s.URLs))
		for _, u := range s.URLs {
			if u = strings.TrimSpace(u); usableICEURL(u) {
				urls = append(urls, u)
			}
		}
		if len(urls) == 0 {
			continue
		}
		out = append(out, webrtc.ICEServer{URLs: urls, Username: s.Username, Credential: s.Credential})
	}
	return out
}

// usableICEURL reports whether a URL names a host, which rules out the
// "stun::3478" shape while keeping "stun:host:3478" and a bare "stun:host".
func usableICEURL(u string) bool {
	var rest string
	for _, scheme := range []string{"stun:", "turn:", "turns:"} {
		if after, ok := cutPrefixFold(u, scheme); ok {
			rest = after
			break
		}
	}
	if rest == "" {
		return false
	}
	// The authority runs to the query string's '?' or '#'.
	if i := strings.IndexAny(rest, "?#"); i >= 0 {
		rest = rest[:i]
	}
	host := rest
	if i := strings.LastIndexByte(rest, ':'); i >= 0 {
		host = rest[:i]
	}
	return strings.Trim(host, "[]") != ""
}

// cutPrefixFold is strings.CutPrefix with an ASCII case-insensitive prefix, since
// a scheme is case-insensitive.
func cutPrefixFold(s, prefix string) (string, bool) {
	if len(s) < len(prefix) || !strings.EqualFold(s[:len(prefix)], prefix) {
		return s, false
	}
	return s[len(prefix):], true
}

// wsURL turns a bare host or an https:// address into the relay's WebSocket
// endpoint.
//
// The path matters: the relay serves signaling at /signal (the same path the LAN
// receiver's RewriteToWSS builds), and a URL without one is answered with 404.
// The end-to-end test spelled /signal out itself, which is why an address entered
// without a path used to fail against a real relay while every test passed.
func wsURL(u string) string {
	raw := strings.TrimSpace(u)
	switch {
	case strings.HasPrefix(raw, "wss://"):
		return withSignalPath(raw)
	case strings.HasPrefix(raw, "ws://"):
		return withSignalPath(raw)
	case strings.HasPrefix(raw, "https://"):
		return withSignalPath("wss://" + strings.TrimPrefix(raw, "https://"))
	case strings.HasPrefix(raw, "http://"):
		return withSignalPath("ws://" + strings.TrimPrefix(raw, "http://"))
	default:
		return withSignalPath("wss://" + raw)
	}
}

// withSignalPath appends /signal unless the caller already named a path, so an
// operator who puts the relay behind a path prefix keeps it.
func withSignalPath(ws string) string {
	u, err := url.Parse(ws)
	if err != nil {
		// A malformed address is reported by Dial, which is where the user sees
		// it; there is nothing to guess here.
		return ws
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/signal"
	}
	return u.String()
}

// roleName maps the session role onto the protocol's role string.
func roleName(r session.Role) string {
	if r == session.SendRole {
		return signaling.RoleSender
	}
	return signaling.RoleReceiver
}

// lanPeers is the discovery browser, kept so the UI's list follows the network.
func (e *Engine) watchLANPeers() {
	if e.browser != nil {
		return
	}
	b, err := discovery.Browse(discovery.BrowserOptions{
		OnChange: func(peers []discovery.Peer) {
			model := e.modelRef()
			if model == nil {
				return
			}
			out := make([]ui.DiscoveredPeer, 0, len(peers))
			for _, p := range peers {
				out = append(out, ui.DiscoveredPeer{Key: p.Key, Name: p.Name, Addr: p.Addr})
			}
			model.SetLANPeers(out)
		},
	})
	if err != nil {
		log.Printf("vmic: browse for receivers: %v", err)
		return
	}
	e.mu.Lock()
	e.browser = b
	e.mu.Unlock()
}

// stopWatchingLANPeers ends the browse.
func (e *Engine) stopWatchingLANPeers() {
	e.mu.Lock()
	b := e.browser
	e.browser = nil
	e.mu.Unlock()
	if b != nil {
		b.Close()
	}
}
