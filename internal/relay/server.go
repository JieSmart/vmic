// Package relay is vmic-relay: the self-hosted backend that carries signaling
// between two clients that cannot reach each other directly, and hands out TURN
// credentials for the media path (Spec 04 §4).
//
// The design follows from one constraint: the relay must not be able to listen.
// Audio is DTLS-SRTP end to end, so the relay forwards opaque WebRTC traffic and
// reads only the signaling messages it has to arbitrate. Its authority over the
// session is a room state machine, not access to the audio.
package relay

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"github.com/jiesmart/vmic/internal/transport/signaling"
)

// Config is how the relay runs.
type Config struct {
	// Addr is the listen address, as ":8443".
	Addr string
	// Secret signs TURN credentials. A credential minted here is worthless to
	// anyone who does not know it, which is what stops the TURN server being
	// used as an open relay (Spec 04 §4.2).
	Secret string
	// PublicIP is the address clients should reach the TURN server on, which
	// behind NAT is not the one it binds.
	PublicIP string
	// TurnPort is the TURN listener, 3478 by default.
	TurnPort int
	// RelayPortMin and RelayPortMax bound the UDP ports TURN allocates.
	RelayPortMin, RelayPortMax int
	// TurnEnabled turns the bundled TURN server on. A relay behind a
	// terminating proxy may want signaling only.
	TurnEnabled bool
	// RoomIdle is how long an empty room survives, 5 minutes by default
	// (Spec 04 §4.3).
	RoomIdle time.Duration
	// RequireToken, when set, makes the relay refuse clients whose token does
	// not match. Empty means no token is required.
	RequireToken string
	// TrustProxy allows X-Forwarded-For to determine the per-IP rate-limiter key.
	// Leave false when exposed directly to the internet so clients cannot spoof it.
	TrustProxy bool
	// Now overrides the clock, for tests.
	Now func() time.Time
	// Logf receives operational messages; nil uses the standard logger.
	Logf func(format string, args ...any)
}

func (c Config) withDefaults() Config {
	if c.Addr == "" {
		c.Addr = ":8443"
	}
	if c.TurnPort == 0 {
		c.TurnPort = 3478
	}
	if c.RelayPortMin == 0 {
		c.RelayPortMin = 49152
	}
	if c.RelayPortMax == 0 {
		c.RelayPortMax = 49252
	}
	if c.RoomIdle == 0 {
		c.RoomIdle = 5 * time.Minute
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Logf == nil {
		c.Logf = log.Printf
	}
	return c
}

// Server is the relay's HTTP and WebSocket front end.
type Server struct {
	cfg Config

	mu    sync.Mutex
	rooms map[string]*room
	// byIP counts connections per source address, for the limiter.
	byIP map[string]int
	// connsPerIP is how many connections one address may hold open.
	connsPerIP int
	// turn is the bundled TURN server, nil when disabled.
	turn *TurnServer

	// httpSrv and ln track the active listener so Close() shuts them down cleanly.
	httpSrv *http.Server
	ln      net.Listener

	stopOnce sync.Once
	stopCh   chan struct{}
	bgOnce   sync.Once

	upgrader websocket.Upgrader
}

// room is one named room and its authority.
type room struct {
	name string
	auth *signaling.Authority
	now  func() time.Time
	mu   sync.Mutex
	// pin is the room's PIN, set by the receiver that created the room.
	pin string
	// peers are the room's connections.
	peers map[*client]struct{}
	// lastActive is when it last had a peer.
	lastActive time.Time
}

// client is one WebSocket connection.
type client struct {
	conn       *websocket.Conn
	room       *room
	roomName   string
	instanceID string
	role       string
	name       string
	source     string

	// send is the write side; a single goroutine drains it so two writers
	// never interleave frames on one connection.
	send chan outbound
	// closeOnce guards the close path, which can be reached from the reader,
	// the writer and a kick.
	closeOnce sync.Once
	closed    chan struct{}

	// challenge is the nonce issued to this connection.
	challenge *signaling.ChallengeRecord
	// admitted is true once the client is in the room. Atomic so readLoop,
	// broadcast, OnKick, and OnPromote never race.
	admitted atomic.Bool
}

type outbound struct {
	typ        string
	body       any
	closeAfter bool
}

// NewServer builds a relay, starting its TURN server when configured.
func NewServer(cfg Config) (*Server, error) {
	cfg = cfg.withDefaults()
	s := &Server{
		cfg:        cfg,
		rooms:      make(map[string]*room),
		byIP:       make(map[string]int),
		connsPerIP: 8,
		stopCh:     make(chan struct{}),
		upgrader: websocket.Upgrader{
			ReadBufferSize:  4096,
			WriteBufferSize: 4096,
			// Origin is not checked: the client is a desktop app, not a
			// browser, and the PIN is what authenticates.
			CheckOrigin: func(*http.Request) bool { return true },
		},
	}

	if cfg.TurnEnabled {
		turn, err := NewTurnServer(TurnConfig{
			Port:     cfg.TurnPort,
			PublicIP: cfg.PublicIP,
			Secret:   cfg.Secret,
			PortMin:  cfg.RelayPortMin,
			PortMax:  cfg.RelayPortMax,
			Realm:    "vmic",
			Now:      cfg.Now,
		})
		if err != nil {
			return nil, err
		}
		s.turn = turn
	}
	return s, nil
}

// Addr is the address the relay is configured to listen on.
func (s *Server) Addr() string { return s.cfg.Addr }

// Handler returns the HTTP handler, so the relay can be served (and tested)
// without binding a port.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/signal", s.handleSignal)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	return mux
}

func (s *Server) newHTTPServer(tlsCfg *tls.Config) *http.Server {
	return &http.Server{
		Addr:              s.cfg.Addr,
		Handler:           s.Handler(),
		TLSConfig:         tlsCfg,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}

func (s *Server) startBackground() {
	s.bgOnce.Do(func() {
		go s.maintenanceLoop()
	})
}

// Serve binds Addr and serves until Close is called or the listener fails.
func (s *Server) Serve() error {
	if s.turn != nil {
		if err := s.turn.Start(); err != nil {
			return err
		}
		s.cfg.Logf("relay: TURN listening on udp/%d, relays %d-%d",
			s.cfg.TurnPort, s.cfg.RelayPortMin, s.cfg.RelayPortMax)
	}
	ln, err := net.Listen("tcp", s.cfg.Addr)
	if err != nil {
		if s.turn != nil {
			_ = s.turn.Close()
		}
		return err
	}
	srv := s.newHTTPServer(nil)
	s.mu.Lock()
	s.httpSrv = srv
	s.ln = ln
	s.mu.Unlock()
	s.startBackground()
	s.cfg.Logf("relay: signaling listening on %s", ln.Addr())
	err = srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// ServeTLS is Serve with TLS termination, for a relay that is not behind a
// proxy and can present its own certificate.
func (s *Server) ServeTLS(certFile, keyFile string) error {
	if s.turn != nil {
		if err := s.turn.Start(); err != nil {
			return err
		}
		s.cfg.Logf("relay: TURN listening on udp/%d, relays %d-%d",
			s.cfg.TurnPort, s.cfg.RelayPortMin, s.cfg.RelayPortMax)
	}
	ln, err := net.Listen("tcp", s.cfg.Addr)
	if err != nil {
		if s.turn != nil {
			_ = s.turn.Close()
		}
		return err
	}
	srv := s.newHTTPServer(nil)
	s.mu.Lock()
	s.httpSrv = srv
	s.ln = ln
	s.mu.Unlock()
	s.startBackground()
	s.cfg.Logf("relay: signaling (TLS) listening on %s", ln.Addr())
	err = srv.ServeTLS(ln, certFile, keyFile)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// ServeTLSListener serves the signaling endpoint on an already-bound listener
// with the given certificate.
//
// Taking the listener is what lets the LAN receiver report a bound port (or a
// failure) before it starts, and lets a test use a random port.
func ServeTLSListener(s *Server, ln net.Listener, cert tls.Certificate) (*Server, error) {
	if s.turn != nil {
		if err := s.turn.Start(); err != nil {
			return nil, err
		}
	}
	srv := s.newHTTPServer(&tls.Config{Certificates: []tls.Certificate{cert}})
	s.mu.Lock()
	s.httpSrv = srv
	s.ln = ln
	s.mu.Unlock()
	s.startBackground()
	go func() {
		if err := srv.ServeTLS(ln, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.cfg.Logf("relay: signaling stopped: %v", err)
		}
	}()
	s.cfg.Logf("relay: signaling (TLS) listening on %s", ln.Addr())
	return s, nil
}

// Close stops background tasks, shuts down the HTTP server & listener, closes
// every WebSocket connection, and stops the TURN server.
func (s *Server) Close() error {
	s.stopOnce.Do(func() {
		close(s.stopCh)
	})

	s.mu.Lock()
	srv := s.httpSrv
	ln := s.ln
	s.httpSrv = nil
	s.ln = nil
	rooms := make([]*room, 0, len(s.rooms))
	for _, r := range s.rooms {
		rooms = append(rooms, r)
	}
	s.mu.Unlock()

	var firstErr error
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := srv.Shutdown(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
			firstErr = err
		}
		cancel()
	}
	if ln != nil {
		_ = ln.Close()
	}
	for _, r := range rooms {
		r.closeAll()
	}
	if s.turn != nil {
		if err := s.turn.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// TurnCredential mints a short-lived TURN credential for a room
// (Spec 04 §4.2): the standard TURN REST scheme, so any TURN server sharing the
// secret would accept it too.
func (s *Server) TurnCredential(room string) signaling.TurnCredential {
	user := fmt.Sprintf("%d:%s", s.cfg.Now().Add(signaling.TurnTTL).Unix(), room)
	return signaling.TurnCredential{Username: user, Password: turnPassword(s.cfg.Secret, user)}
}

// turnPassword is Base64(HMAC-SHA1(secret, username)), the scheme coturn and
// pion/turn both implement.
func turnPassword(secret, username string) string {
	mac := hmac.New(sha1.New, []byte(secret))
	mac.Write([]byte(username))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// ICEServers is what a client is told to use: the relay's TURN, with a
// credential for its room, and a public STUN for direct candidates.
func (s *Server) ICEServers(room string) []signaling.ICEServer {
	if s.cfg.PublicIP == "" {
		return nil
	}
	port := itoa(s.cfg.TurnPort)
	servers := []signaling.ICEServer{{URLs: []string{"stun:" + s.cfg.PublicIP + ":" + port}}}
	if s.turn != nil {
		cred := s.TurnCredential(room)
		servers = append(servers, signaling.ICEServer{
			URLs:       []string{"turn:" + s.cfg.PublicIP + ":" + port + "?transport=udp"},
			Username:   cred.Username,
			Credential: cred.Password,
		})
	}
	return servers
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// findRoom looks up an existing room without allocating one (prevents
// unauthenticated room-creation DoS on hello).
func (s *Server) findRoom(name string) *room {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rooms[name]
}

// roomFor returns the room, creating it and wiring authority kick/promotion
// callbacks if needed.
func (s *Server) roomFor(name string) *room {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rooms[name]
	if !ok {
		r = &room{
			name:       name,
			auth:       signaling.NewAuthority(s.cfg.Now),
			now:        s.cfg.Now,
			peers:      make(map[*client]struct{}),
			lastActive: s.cfg.Now(),
		}
		// Immediately de-admit and close any sender kicked by takeover so it
		// cannot keep injecting SDP/ICE into the room.
		r.auth.OnKick(func(p *signaling.Peer, reason string) {
			if p == nil {
				return
			}
			if kicked := r.findPeer(p.InstanceID); kicked != nil {
				kicked.admitted.Store(false)
				// Enqueue a sentinel close after the TypeKicked frame already
				// queued by Authority.DecidePeer has been flushed to the wire.
				kicked.enqueueClose()
			}
		})
		// When an active sender disconnects during a pending takeover, mark the
		// auto-promoted candidate admitted and send full ICE/TURN credentials.
		r.auth.OnPromote(func(p *signaling.Peer, epoch uint64) {
			if p == nil {
				return
			}
			if promoted := r.findPeer(p.InstanceID); promoted != nil {
				promoted.admitted.Store(true)
				promoted.enqueue(signaling.TypeJoined, signaling.Joined{
					Epoch:      epoch,
					ICEServers: s.ICEServers(r.name),
					PeerName:   peerNameFor(r, promoted),
				})
			}
		})
		s.rooms[name] = r
	}
	return r
}

// maintenanceLoop periodically expires timed-out takeover requests (1s cadence)
// and reaps empty rooms past RoomIdle (30s cadence) until Close().
func (s *Server) maintenanceLoop() {
	expireTick := time.NewTicker(1 * time.Second)
	reapTick := time.NewTicker(30 * time.Second)
	defer expireTick.Stop()
	defer reapTick.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-expireTick.C:
			s.expirePendingTakeovers()
		case <-reapTick.C:
			s.reapIdleRooms()
		}
	}
}

// expirePendingTakeovers triggers 15s takeover timeouts across active rooms.
func (s *Server) expirePendingTakeovers() {
	s.mu.Lock()
	rooms := make([]*room, 0, len(s.rooms))
	for _, r := range s.rooms {
		rooms = append(rooms, r)
	}
	s.mu.Unlock()
	for _, r := range rooms {
		if expired, reqID := r.auth.ExpireTakeover(); expired {
			s.cfg.Logf("relay: room %q takeover %s timed out", r.name, reqID)
		}
	}
}

// reapIdleRooms drops rooms that have sat empty past RoomIdle (Spec 04 §4.3).
func (s *Server) reapIdleRooms() {
	now := s.cfg.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, r := range s.rooms {
		r.mu.Lock()
		empty := len(r.peers) == 0 && now.Sub(r.lastActive) > s.cfg.RoomIdle
		r.mu.Unlock()
		if empty {
			delete(s.rooms, name)
			s.cfg.Logf("relay: room %q reaped after idling", name)
		}
	}
}

// pinFor returns the PIN a joining client must prove knowledge of.
func (r *room) pinFor(role, offered string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if role == signaling.RoleReceiver {
		if r.pin == "" {
			r.pin = offered
			return offered, true
		}
		return r.pin, true
	}
	if r.pin == "" {
		return "", false
	}
	return r.pin, true
}

func (r *room) findPeer(instanceID string) *client {
	r.mu.Lock()
	defer r.mu.Unlock()
	for c := range r.peers {
		if c.instanceID == instanceID {
			return c
		}
	}
	return nil
}

// roomPeers counts the room's connections, for the tests' assertions.
func (r *room) peerCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.peers)
}

func (r *room) add(c *client) {
	r.mu.Lock()
	r.peers[c] = struct{}{}
	r.lastActive = r.now()
	r.mu.Unlock()
}

func (r *room) remove(c *client) {
	r.mu.Lock()
	delete(r.peers, c)
	r.lastActive = r.now()
	r.mu.Unlock()
}

func (r *room) closeAll() {
	r.mu.Lock()
	peers := make([]*client, 0, len(r.peers))
	for c := range r.peers {
		peers = append(peers, c)
	}
	r.mu.Unlock()
	for _, c := range peers {
		c.close()
	}
}

// broadcast sends to every other admitted peer in the room.
func (r *room) broadcast(from *client, typ string, body any) {
	r.mu.Lock()
	peers := make([]*client, 0, len(r.peers))
	for c := range r.peers {
		if c != from && c.admitted.Load() {
			peers = append(peers, c)
		}
	}
	r.mu.Unlock()
	for _, c := range peers {
		c.enqueue(typ, body)
	}
}
