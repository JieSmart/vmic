package relay

import (
	"crypto/subtle"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"github.com/jiesmart/vmic/internal/transport/signaling"
)

// maxWSMessageBytes caps incoming WebSocket frames to 64 KiB (ample for full
// SDP + ICE candidates while preventing memory exhaustion from oversized frames).
const maxWSMessageBytes = 64 * 1024

// handleSignal is the WebSocket endpoint: hello, challenge, join, then
// forwarding (Spec 04 §2).
func (s *Server) handleSignal(w http.ResponseWriter, r *http.Request) {
	source := s.sourceAddress(r)

	// The per-IP connection limit, which is the first line against a scripted
	// client and needs no room state.
	if !s.admitIP(source) {
		http.Error(w, "too many connections", http.StatusTooManyRequests)
		return
	}

	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		s.releaseIP(source)
		return
	}
	c := &client{
		conn:   conn,
		source: source,
		send:   make(chan outbound, 64),
		closed: make(chan struct{}),
	}
	go c.writeLoop()
	c.readLoop(s)
}

// sourceAddress returns the per-IP limiter key. X-Forwarded-For is only
// honored when Config.TrustProxy is explicitly enabled (behind a reverse proxy)
// so internet clients cannot spoof it to bypass per-IP connection limits.
func (s *Server) sourceAddress(r *http.Request) string {
	if s.cfg.TrustProxy {
		if fwd := r.Header.Get("X-Forwarded-For"); fwd != "" {
			if i := strings.IndexByte(fwd, ','); i > 0 {
				return strings.TrimSpace(fwd[:i])
			}
			return strings.TrimSpace(fwd)
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// admitIP counts a connection against its address.
func (s *Server) admitIP(addr string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byIP[addr] >= s.connsPerIP {
		return false
	}
	s.byIP[addr]++
	return true
}

func (s *Server) releaseIP(addr string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byIP[addr] <= 1 {
		delete(s.byIP, addr)
		return
	}
	s.byIP[addr]--
}

// readLoop reads messages until the connection ends.
func (c *client) readLoop(s *Server) {
	defer func() {
		c.close()
		s.releaseIP(c.source)
		if c.room != nil {
			c.room.remove(c)
			// Always notify Authority on disconnect (both admitted peers AND
			// pending takeover candidates) so a dropped challenger clears pending.
			if c.instanceID != "" {
				c.room.auth.Leave(c.instanceID)
			}
		}
	}()

	c.conn.SetReadLimit(maxWSMessageBytes)
	_ = c.conn.SetReadDeadline(time.Now().Add(90 * time.Second))
	c.conn.SetPongHandler(func(string) error {
		return c.conn.SetReadDeadline(time.Now().Add(90 * time.Second))
	})

	for {
		_, raw, err := c.conn.ReadMessage()
		if err != nil {
			return
		}
		_ = c.conn.SetReadDeadline(time.Now().Add(90 * time.Second))
		s.handleMessage(c, raw)
	}
}

// handleMessage dispatches one decoded message.
func (s *Server) handleMessage(c *client, raw []byte) {
	var env signaling.Envelope
	if err := decodeEnvelope(raw, &env); err != nil {
		c.enqueue(signaling.TypeError, signaling.Error{Code: signaling.CodeProtocol, Message: err.Error()})
		return
	}
	switch env.Type {
	case signaling.TypeHello:
		s.handleHello(c, env)
	case signaling.TypeJoin:
		s.handleJoin(c, env)
	case signaling.TypeTakeoverDecision:
		s.handleDecision(c, env)
	case signaling.TypeOffer, signaling.TypeAnswer, signaling.TypeICECandidate, signaling.TypeState:
		s.forward(c, env)
	default:
		c.enqueue(signaling.TypeError, signaling.Error{
			Code:    signaling.CodeProtocol,
			Message: "unexpected message type " + env.Type,
		})
	}
}

// handleHello issues the challenge. The nonce is per connection and single-use,
// which is what makes the response a proof the client holds the PIN rather than
// a replay of someone else's (Spec 04 §2).
func (s *Server) handleHello(c *client, env signaling.Envelope) {
	var hello signaling.Hello
	if err := unmarshalBody(env.Data, &hello); err != nil {
		c.enqueue(signaling.TypeError, signaling.Error{Code: signaling.CodeProtocol, Message: err.Error()})
		return
	}
	if hello.Room == "" || (hello.Role != signaling.RoleSender && hello.Role != signaling.RoleReceiver) {
		c.enqueue(signaling.TypeError, signaling.Error{Code: signaling.CodeProtocol, Message: "hello needs a room and a role"})
		return
	}
	if s.cfg.RequireToken != "" && subtle.ConstantTimeCompare([]byte(hello.Token), []byte(s.cfg.RequireToken)) != 1 {
		c.enqueue(signaling.TypeError, signaling.Error{Code: signaling.CodeAuthFailed, Message: "bad relay token"})
		return
	}
	// Check the revoked set read-only without creating a room entry yet
	// (prevents unauthenticated room-flood memory DoS before PIN verification).
	if existing := s.findRoom(hello.Room); existing != nil {
		if _, revoked := existing.auth.Revoked(hello.ClientInstanceID); revoked {
			c.enqueue(signaling.TypeKicked, signaling.Kicked{Epoch: existing.auth.Epoch(), Reason: "replaced_by_new_sender"})
			return
		}
	}

	nonce, err := signaling.NewNonce()
	if err != nil {
		c.enqueue(signaling.TypeError, signaling.Error{Code: signaling.CodeProtocol, Message: err.Error()})
		return
	}
	c.roomName = hello.Room
	c.instanceID = hello.ClientInstanceID
	c.role = hello.Role
	c.name = hello.DeviceName
	c.challenge = &signaling.ChallengeRecord{Nonce: nonce, Issued: s.cfg.Now()}
	c.enqueue(signaling.TypeChallenge, signaling.Challenge{
		Nonce:     nonce,
		ExpiresIn: int(signaling.ChallengeTTL.Seconds()),
	})
}

// handleJoin verifies the challenge response and places the client.
func (s *Server) handleJoin(c *client, env signaling.Envelope) {
	var join signaling.Join
	if err := unmarshalBody(env.Data, &join); err != nil {
		c.enqueue(signaling.TypeError, signaling.Error{Code: signaling.CodeProtocol, Message: err.Error()})
		return
	}
	if c.roomName == "" || c.challenge == nil {
		c.enqueue(signaling.TypeError, signaling.Error{Code: signaling.CodeProtocol, Message: "join before hello"})
		return
	}
	if (join.Room != "" && join.Room != c.roomName) || (join.Role != "" && join.Role != c.role) {
		c.enqueue(signaling.TypeError, signaling.Error{Code: signaling.CodeProtocol, Message: "join room or role does not match hello"})
		return
	}
	if c.challenge.Used {
		c.enqueue(signaling.TypeError, signaling.Error{Code: signaling.CodeChallengeExpired})
		return
	}
	c.challenge.Used = true
	if c.challenge.Expired(s.cfg.Now()) {
		c.enqueue(signaling.TypeError, signaling.Error{Code: signaling.CodeChallengeExpired})
		return
	}

	// For senders, refuse unknown rooms without allocating a room struct.
	var room *room
	if c.role == signaling.RoleSender {
		room = s.findRoom(c.roomName)
		if room == nil {
			c.enqueue(signaling.TypeError, signaling.Error{Code: signaling.CodeRoomNotFound})
			return
		}
	} else {
		// Receiver creating or rejoining a room: validate PIN syntax before
		// allocating a brand-new room.
		room = s.findRoom(c.roomName)
		if room == nil {
			if !signaling.ValidPIN(join.PIN) {
				c.enqueue(signaling.TypeError, signaling.Error{Code: signaling.CodeAuthFailed})
				return
			}
			if !signaling.VerifyPIN(join.PIN, c.roomName, c.role, c.challenge.Nonce, join.DTLSFingerprint, join.PinHMAC) {
				c.enqueue(signaling.TypeError, signaling.Error{Code: signaling.CodeAuthFailed})
				return
			}
			room = s.roomFor(c.roomName)
		}
	}

	if !signaling.ValidPIN(join.PIN) {
		s.failJoin(room, c, signaling.CodeAuthFailed)
		return
	}
	// A locked room refuses even a correct PIN, so an attacker cannot tell
	// whether it guessed right while locked.
	if room.auth.LockedNow() {
		_, remaining := room.auth.Locked()
		c.enqueue(signaling.TypeError, signaling.Error{
			Code:       signaling.CodeRateLimited,
			RetryAfter: int(remaining.Seconds()) + 1,
		})
		return
	}
	pin, ok := room.pinFor(c.role, join.PIN)
	if !ok {
		c.enqueue(signaling.TypeError, signaling.Error{Code: signaling.CodeRoomNotFound})
		return
	}
	if !signaling.VerifyPIN(pin, room.name, c.role, c.challenge.Nonce, join.DTLSFingerprint, join.PinHMAC) {
		s.failJoin(room, c, signaling.CodeAuthFailed)
		return
	}

	c.room = room
	peer := signaling.Peer{
		InstanceID: c.instanceID,
		Role:       c.role,
		Name:       c.name,
		Source:     "Relay",
		Send: func(typ string, body any) {
			c.enqueue(typ, body)
		},
	}
	admitted, err := room.auth.Admit(peer)
	if err != nil {
		c.enqueue(signaling.TypeError, signaling.Error{Code: signaling.CodeProtocol, Message: err.Error()})
		return
	}
	switch {
	case admitted.Revoked:
		c.enqueue(signaling.TypeKicked, signaling.Kicked{Epoch: room.auth.Epoch(), Reason: "replaced_by_new_sender"})
		return
	case admitted.Busy:
		c.enqueue(signaling.TypeTakeoverBusy, signaling.Error{Code: signaling.CodeTakeoverBusy, RetryAfter: admitted.RetryAfter})
		return
	case admitted.Pending:
		// The candidate waits; the authority told the receiver, and the
		// decision comes back through handleDecision (or timeout via maintenanceLoop).
		room.add(c)
		return
	}

	c.admitted.Store(true)
	room.add(c)
	room.auth.RecordSuccess()
	c.enqueue(signaling.TypeJoined, signaling.Joined{
		Epoch:      admitted.Epoch,
		ICEServers: s.ICEServers(room.name),
		PeerName:   peerNameFor(room, c),
	})
}

// failJoin counts a bad PIN and locks the room at the limit.
func (s *Server) failJoin(room *room, c *client, code string) {
	locked := room.auth.RecordFailure()
	if locked {
		_, remaining := room.auth.Locked()
		c.enqueue(signaling.TypeError, signaling.Error{
			Code:       signaling.CodeRateLimited,
			RetryAfter: int(remaining.Seconds()) + 1,
		})
		return
	}
	c.enqueue(signaling.TypeError, signaling.Error{Code: code})
}

// handleDecision applies the receiver's takeover answer.
func (s *Server) handleDecision(c *client, env signaling.Envelope) {
	var decision signaling.TakeoverDecision
	if err := unmarshalBody(env.Data, &decision); err != nil {
		c.enqueue(signaling.TypeError, signaling.Error{Code: signaling.CodeProtocol, Message: err.Error()})
		return
	}
	// Only an admitted receiver may approve or deny a takeover in its room.
	if c.room == nil || !c.admitted.Load() || c.role != signaling.RoleReceiver {
		c.enqueue(signaling.TypeError, signaling.Error{Code: signaling.CodeProtocol, Message: "only an admitted receiver can decide takeovers"})
		return
	}
	epoch, promotedPeer, err := c.room.auth.DecidePeer(decision.RequestID, decision.Approved)
	if err != nil {
		c.enqueue(signaling.TypeError, signaling.Error{Code: signaling.CodeProtocol, Message: err.Error()})
		return
	}
	if promotedPeer == nil {
		return
	}
	// Resolve the promoted connection from the authority's own candidate ID
	// (does not depend on the receiver populating decision.CandidateID).
	if promoted := c.room.findPeer(promotedPeer.InstanceID); promoted != nil {
		promoted.admitted.Store(true)
		promoted.enqueue(signaling.TypeJoined, signaling.Joined{
			Epoch:      epoch,
			ICEServers: s.ICEServers(c.room.name),
			PeerName:   peerNameFor(c.room, promoted),
		})
	}
}

// forward relays SDP, ICE and state between the room's peers.
func (s *Server) forward(c *client, env signaling.Envelope) {
	if c.room == nil || !c.admitted.Load() {
		return
	}
	c.room.broadcast(c, env.Type, rawBody(env.Data))
}

// peerNameFor is the name of the room's other peer, for the joined message.
func peerNameFor(r *room, from *client) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	for peer := range r.peers {
		if peer != from && peer.admitted.Load() && peer.name != "" {
			return peer.name
		}
	}
	return ""
}

// enqueue hands a message to the writer, dropping it if the buffer is full.
func (c *client) enqueue(typ string, body any) {
	select {
	case c.send <- outbound{typ: typ, body: body}:
	case <-c.closed:
	default:
	}
}

// enqueueClose asks writeLoop to close the connection cleanly once any queued
// messages (such as TypeKicked) have been flushed.
func (c *client) enqueueClose() {
	select {
	case c.send <- outbound{closeAfter: true}:
	case <-c.closed:
	default:
		c.close()
	}
}

// writeLoop is the one writer on the connection.
func (c *client) writeLoop() {
	ping := time.NewTicker(30 * time.Second)
	defer ping.Stop()
	for {
		select {
		case msg := <-c.send:
			if msg.closeAfter {
				_ = c.conn.WriteControl(
					websocket.CloseMessage,
					websocket.FormatCloseMessage(websocket.CloseNormalClosure, "kicked"),
					time.Now().Add(2*time.Second),
				)
				c.close()
				return
			}
			raw, err := signaling.Encode(msg.typ, msg.body)
			if err != nil {
				continue
			}
			_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.conn.WriteMessage(websocket.TextMessage, raw); err != nil {
				c.close()
				return
			}
		case <-ping.C:
			if err := c.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(10*time.Second)); err != nil {
				c.close()
				return
			}
		case <-c.closed:
			return
		}
	}
}

// close ends the connection once.
func (c *client) close() {
	c.closeOnce.Do(func() {
		close(c.closed)
		_ = c.conn.Close()
	})
}
