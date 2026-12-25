package relay

import (
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/pion/logging"
	"github.com/pion/turn/v5"
)

// TurnConfig is the bundled STUN/TURN server's settings (Spec 04 §4.2 and §4.1).
type TurnConfig struct {
	// Port is the UDP listener, shared by STUN and TURN.
	Port int
	// ListenAddr overrides ":"+Port when set (e.g. "127.0.0.1:0" in tests).
	ListenAddr string
	// PublicIP is the address relayed candidates carry, which behind NAT is
	// the host's public one.
	PublicIP string
	// Secret signs the short-lived credentials.
	Secret string
	// PortMin and PortMax bound the relay ports TURN allocates.
	PortMin, PortMax int
	// Realm is the TURN realm, "vmic" by default.
	Realm string
	// Now overrides the clock, for tests of credential expiry.
	Now func() time.Time
}

// TurnServer is pion/turn, running beside the signaling endpoint.
type TurnServer struct {
	cfg    TurnConfig
	server *turn.Server
	conn   net.PacketConn
}

// NewTurnServer prepares the server without binding; Start binds it, so a
// caller learns about a busy port from one place.
func NewTurnServer(cfg TurnConfig) (*TurnServer, error) {
	if cfg.Port == 0 && cfg.ListenAddr == "" {
		cfg.Port = 3478
	}
	if cfg.PortMin == 0 {
		cfg.PortMin = 49152
	}
	if cfg.PortMax == 0 {
		cfg.PortMax = 49252
	}
	if cfg.PortMin < 1 || cfg.PortMax > 65535 || cfg.PortMin > cfg.PortMax {
		return nil, fmt.Errorf("relay: invalid TURN port range %d-%d", cfg.PortMin, cfg.PortMax)
	}
	if cfg.Realm == "" {
		cfg.Realm = "vmic"
	}
	if cfg.Secret == "" {
		// A TURN server with no secret would accept credentials minted by
		// anyone, which is an open relay; refuse to start instead.
		return nil, fmt.Errorf("relay: a TURN secret is required")
	}
	if cfg.PublicIP == "" {
		return nil, fmt.Errorf("relay: a public IP is required for TURN candidates")
	}
	if net.ParseIP(cfg.PublicIP) == nil {
		return nil, fmt.Errorf("relay: invalid TURN public IP %q", cfg.PublicIP)
	}
	return &TurnServer{cfg: cfg}, nil
}

// Start binds the UDP listener and starts serving.
func (t *TurnServer) Start() error {
	listenAddr := t.cfg.ListenAddr
	if listenAddr == "" {
		listenAddr = ":" + strconv.Itoa(t.cfg.Port)
	}
	conn, err := net.ListenPacket("udp4", listenAddr)
	if err != nil {
		return fmt.Errorf("relay: TURN listen on udp/%s: %w", listenAddr, err)
	}

	// Allocate relay ports strictly within [PortMin, PortMax] so Docker port
	// publishing and host firewall rules match actual TURN allocations.
	relayGen := &turn.RelayAddressGeneratorPortRange{
		RelayAddress: net.ParseIP(t.cfg.PublicIP),
		MinPort:      uint16(t.cfg.PortMin),
		MaxPort:      uint16(t.cfg.PortMax),
		Address:      "0.0.0.0",
	}

	loggerFactory := logging.NewDefaultLoggerFactory()
	server, err := turn.NewServer(turn.ServerConfig{
		Realm:         t.cfg.Realm,
		LoggerFactory: loggerFactory,
		// TURN REST API auth handler: validates "<unix_expiry>:<room>" usernames
		// minted by TurnCredential / CredentialFor with Base64(HMAC-SHA1(secret, user)).
		AuthHandler: turn.LongTermTURNRESTAuthHandler(t.cfg.Secret, loggerFactory.NewLogger("turn")),
		PacketConnConfigs: []turn.PacketConnConfig{{
			PacketConn:            conn,
			RelayAddressGenerator: relayGen,
			PermissionHandler: func(clientAddr net.Addr, peerIP net.IP) bool {
				return true
			},
		}},
	})
	if err != nil {
		conn.Close()
		return fmt.Errorf("relay: start TURN: %w", err)
	}
	t.server, t.conn = server, conn
	return nil
}

// Close stops the server and its listener.
func (t *TurnServer) Close() error {
	var firstErr error
	if t.server != nil {
		if err := t.server.Close(); err != nil {
			firstErr = err
		}
		t.server = nil
	}
	if t.conn != nil {
		if err := t.conn.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		t.conn = nil
	}
	return firstErr
}

// Addr is where the TURN server listens, once started.
func (t *TurnServer) Addr() string {
	if t.conn == nil {
		return ""
	}
	return t.conn.LocalAddr().String()
}

// CredentialFor returns the username and password for a room, for callers that
// mint their own ICE server list. It mirrors turn.GenerateLongTermTURNRESTCredentials
// but on the relay's clock, so tests can move time.
func (t *TurnServer) CredentialFor(room string) (username, password string) {
	username = strconv.FormatInt(t.now().Add(signalingTTL()).Unix(), 10) + ":" + room
	password = turnPassword(t.cfg.Secret, username)
	return username, password
}

func (t *TurnServer) now() time.Time {
	if t.cfg.Now != nil {
		return t.cfg.Now()
	}
	return time.Now()
}

// signalingTTL is the credential lifetime, one hour (Spec 04 §4.2).
func signalingTTL() time.Duration { return time.Hour }

// ParseTurnURL reads "turn:host:port?transport=udp" into its parts, which the
// client needs to build the ICEServer.
func ParseTurnURL(raw string) (host string, port int, ok bool) {
	const prefix = "turn:"
	if len(raw) <= len(prefix) || raw[:len(prefix)] != prefix {
		return "", 0, false
	}
	rest := raw[len(prefix):]
	if i := indexByte(rest, '?'); i >= 0 {
		rest = rest[:i]
	}
	host, portStr, err := net.SplitHostPort(rest)
	if err != nil {
		return rest, 3478, true
	}
	p, err := strconv.Atoi(portStr)
	if err != nil {
		return host, 3478, true
	}
	return host, p, true
}

func indexByte(s string, b byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == b {
			return i
		}
	}
	return -1
}
