package signaling

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// Client speaks the protocol to an authority: the relay over the internet, or a
// receiver on the LAN over a self-signed wss:// (Spec 04 §1.1–1.3).
//
// The two carriers differ only in how the connection is established - a URL, a
// TLS configuration, whether the fingerprint is pinned - so the handshake and
// everything after it are the same code.
type Client struct {
	conn *websocket.Conn

	mu     sync.Mutex
	closed bool

	// listeners hear every message once the handshake is done.
	//
	// A slice, not one slot: the transport routes descriptions and candidates
	// while the session consumes control state, and a single-slot handler would
	// let one of them silently replace the other.
	listeners []func(msgType string, data json.RawMessage)
	// onClose is called once when the connection ends.
	onClose func(error)

	// handshake queues the messages that arrive while the handshake runs, so
	// the read loop can own the socket and the handshake can still wait.
	handshake chan rawMessage

	closeOnce sync.Once
	done      chan struct{}
}

// ClientOptions configure a connection.
type ClientOptions struct {
	// URL is ws:// or wss://; wss:// is required for anything but loopback.
	URL string
	// TLSConfig carries the pinned certificate for a LAN receiver.
	TLSConfig *tls.Config
	// Timeout bounds the dial, 10s by default.
	Timeout time.Duration
	// OnMessage hears every message after the handshake.
	OnMessage func(msgType string, data json.RawMessage)
	// OnClose hears the end of the connection, once.
	OnClose func(error)
}

// Dial connects.
func Dial(opts ClientOptions) (*Client, error) {
	if opts.Timeout == 0 {
		opts.Timeout = 10 * time.Second
	}
	dialer := &websocket.Dialer{
		HandshakeTimeout: opts.Timeout,
		TLSClientConfig:  opts.TLSConfig,
	}
	conn, resp, err := dialer.Dial(opts.URL, nil)
	if err != nil {
		if resp != nil {
			// The relay answers 429 when its per-IP limit is reached; a caller
			// can tell that apart from a network failure.
			if resp.StatusCode == http.StatusTooManyRequests {
				return nil, fmt.Errorf("signaling: too many connections from this address")
			}
			return nil, fmt.Errorf("signaling: dial %s: %w (HTTP %d)", opts.URL, err, resp.StatusCode)
		}
		return nil, fmt.Errorf("signaling: dial %s: %w", opts.URL, err)
	}
	c := &Client{
		conn:    conn,
		onClose: opts.OnClose,
		done:    make(chan struct{}),
	}
	if opts.OnMessage != nil {
		c.listeners = append(c.listeners, opts.OnMessage)
	}
	go c.readLoop()
	return c, nil
}

// Handshake runs hello → challenge → join, returning the epoch the authority
// admitted the client at.
//
// The DTLS fingerprint is passed in so it can be bound into the PIN HMAC: the
// fingerprint is part of the signed text, which is what makes the LAN wss
// path resistant to an on-path attacker rewriting the SDP (Spec 04 §1).
func (c *Client) Handshake(h Hello, pin, dtlsFingerprint string) (Joined, error) {
	if err := c.Send(TypeHello, h); err != nil {
		return Joined{}, err
	}
	typ, data, err := c.next(ChallengeTTL)
	if err != nil {
		return Joined{}, err
	}
	if typ == TypeError {
		var e Error
		_ = json.Unmarshal(data, &e)
		return Joined{}, fmt.Errorf("signaling: refused: %s", e.Code)
	}
	if typ == TypeKicked {
		return Joined{}, ErrKicked
	}
	if typ != TypeChallenge {
		return Joined{}, fmt.Errorf("signaling: expected a challenge, got %s", typ)
	}
	var ch Challenge
	if err := json.Unmarshal(data, &ch); err != nil {
		return Joined{}, fmt.Errorf("signaling: bad challenge: %w", err)
	}

	mac := PINHMAC(pin, h.Room, h.Role, ch.Nonce, dtlsFingerprint)
	if err := c.Send(TypeJoin, Join{
		Room: h.Room, Role: h.Role, PIN: pin, PinHMAC: mac, DTLSFingerprint: dtlsFingerprint,
	}); err != nil {
		return Joined{}, err
	}

	typ, data, err = c.next(ChallengerWait)
	if err != nil {
		return Joined{}, err
	}
	switch typ {
	case TypeJoined:
		var joined Joined
		if err := json.Unmarshal(data, &joined); err != nil {
			return Joined{}, fmt.Errorf("signaling: bad joined: %w", err)
		}
		return joined, nil
	case TypeError:
		var e Error
		_ = json.Unmarshal(data, &e)
		return Joined{}, &RefusedError{Code: e.Code, RetryAfter: e.RetryAfter}
	case TypeTakeoverBusy:
		var e Error
		_ = json.Unmarshal(data, &e)
		return Joined{}, &RefusedError{Code: CodeTakeoverBusy, RetryAfter: e.RetryAfter}
	case TypeKicked:
		return Joined{}, ErrKicked
	default:
		return Joined{}, fmt.Errorf("signaling: expected joined, got %s", typ)
	}
}

// ErrKicked is returned when the authority has banned this instance.
var ErrKicked = errors.New("signaling: this device was replaced by a new sender")

// RefusedError carries the authority's refusal code, which the UI turns into a
// message rather than a raw error.
type RefusedError struct {
	Code       string
	RetryAfter int
}

func (e *RefusedError) Error() string {
	if e.RetryAfter > 0 {
		return fmt.Sprintf("signaling: refused: %s (retry in %ds)", e.Code, e.RetryAfter)
	}
	return "signaling: refused: " + e.Code
}

// Send encodes and sends one message.
func (c *Client) Send(typ string, body any) error {
	raw, err := Encode(typ, body)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return ErrClosedClient
	}
	if err := c.conn.WriteMessage(websocket.TextMessage, raw); err != nil {
		return fmt.Errorf("signaling: send %s: %w", typ, err)
	}
	return nil
}

// ErrClosedClient is returned by Send after the connection ended.
var ErrClosedClient = errors.New("signaling: the connection is closed")

// next waits for the next message, bounded.
func (c *Client) next(timeout time.Duration) (string, json.RawMessage, error) {
	// The read loop owns reading; the handshake therefore uses a small queue
	// that the loop fills until this returns.
	c.mu.Lock()
	if c.handshake == nil {
		c.handshake = make(chan rawMessage, 8)
	}
	ch := c.handshake
	c.mu.Unlock()

	select {
	case m, ok := <-ch:
		if !ok {
			return "", nil, ErrClosedClient
		}
		return m.typ, m.data, nil
	case <-time.After(timeout):
		return "", nil, fmt.Errorf("signaling: no answer within %s", timeout)
	case <-c.done:
		return "", nil, ErrClosedClient
	}
}

type rawMessage struct {
	typ  string
	data json.RawMessage
}

// readLoop reads until the connection ends, routing the handshake's messages to
// the handshake and everything else to OnMessage.
func (c *Client) readLoop() {
	defer func() {
		c.closeOnce.Do(func() {
			close(c.done)
			c.mu.Lock()
			closed := c.closed
			c.closed = true
			handshake := c.handshake
			c.handshake = nil
			c.mu.Unlock()
			if handshake != nil {
				close(handshake)
			}
			if c.onClose != nil && !closed {
				c.onClose(nil)
			}
		})
	}()

	for {
		_, raw, err := c.conn.ReadMessage()
		if err != nil {
			return
		}
		var env Envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			continue
		}

		c.mu.Lock()
		handshake := c.handshake
		done := c.closed
		c.mu.Unlock()
		if done {
			return
		}
		if handshake != nil {
			// During the handshake every message goes to it; when the
			// handshake has finished, the channel is nil and messages flow to
			// OnMessage below.
			select {
			case handshake <- rawMessage{typ: env.Type, data: env.Data}:
				continue
			default:
				// The handshake buffer is full, which means the handshake is
				// not consuming; fall through to the handler.
			}
		}
		c.mu.Lock()
		listeners := append([]func(string, json.RawMessage){}, c.listeners...)
		c.mu.Unlock()
		for _, fn := range listeners {
			fn(env.Type, env.Data)
		}
	}
}

// FinishHandshake closes the handshake queue, so later messages reach
// OnMessage. It is called by the session once joined.
func (c *Client) FinishHandshake() {
	c.mu.Lock()
	c.handshake = nil
	c.mu.Unlock()
}

// OnMessage adds a listener for messages after the handshake.
//
// Listeners are additive: the transport routes descriptions and candidates while
// the session consumes control state, so both must be able to hear the
// connection.
func (c *Client) OnMessage(fn func(msgType string, data json.RawMessage)) {
	if fn == nil {
		return
	}
	c.mu.Lock()
	c.listeners = append(c.listeners, fn)
	c.mu.Unlock()
}

// OnClose replaces the close handler.
func (c *Client) OnClose(fn func(error)) {
	c.mu.Lock()
	c.onClose = fn
	c.mu.Unlock()
}

// Close ends the connection.
func (c *Client) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.mu.Unlock()
	err := c.conn.Close()
	c.closeOnce.Do(func() {
		close(c.done)
		c.mu.Lock()
		c.closed = true
		c.mu.Unlock()
	})
	return err
}

// Done is closed when the connection ends.
func (c *Client) Done() <-chan struct{} { return c.done }

// PinnedTLSConfig builds a TLS configuration that accepts exactly one
// certificate: the LAN receiver's self-signed one (Spec 04 §1.1). Without the
// pin the self-signed certificate would either be refused or, worse, accepted
// blindly.
func PinnedTLSConfig(der []byte) *tls.Config {
	pool := x509.NewCertPool()
	cert, err := x509.ParseCertificate(der)
	if err == nil {
		pool.AddCert(cert)
	}
	return &tls.Config{
		RootCAs: pool,
		// The certificate is self-signed with no name, so the server name is not
		// checked: the pin is the identity.
		InsecureSkipVerify: true, //nolint:gosec // the pin replaces hostname checking
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) == 0 {
				return errors.New("signaling: the peer presented no certificate")
			}
			if err != nil {
				return fmt.Errorf("signaling: the pinned certificate did not parse: %w", err)
			}
			if string(rawCerts[0]) != string(der) {
				return errors.New("signaling: the peer's certificate is not the pinned one")
			}
			return nil
		},
	}
}

// RewriteToWSS turns an IP:port pair into a wss:// URL, which is what the LAN
// path connects to.
func RewriteToWSS(addr string) (string, error) {
	if addr == "" {
		return "", errors.New("signaling: no address")
	}
	if _, err := url.Parse("wss://" + addr + "/signal"); err != nil {
		return "", fmt.Errorf("signaling: %q is not an address: %w", addr, err)
	}
	return "wss://" + addr + "/signal", nil
}
