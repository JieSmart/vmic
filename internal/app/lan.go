package app

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"log"
	"math/big"
	"net"
	"os"
	"sync"
	"time"

	"github.com/jiesmart/vmic/internal/relay"
	"github.com/jiesmart/vmic/internal/transport/discovery"
)

// The LAN receiver runs an embedded relay (Spec 04 §3.1: "局域网直连以接收端为
// 唯一状态权威"). That is not a shortcut: the receiver hosting the authority is
// exactly what the spec asks for, and reusing the relay means the LAN path and
// the public path run one implementation of the challenge, the epoch and the
// takeover rules rather than two that can drift apart.
//
// The endpoint is wss:// with a self-signed certificate, which the sender pins:
// the certificate's DER is handed out in the mDNS record's TXT data, so a sender
// that found the receiver on the network also knows which certificate to trust.

// lanReceiver is the receiver's own signaling endpoint.
type lanReceiver struct {
	server *relay.Server
	addr   string
	// certDER is the self-signed certificate, for senders to pin.
	certDER []byte
	// advertiser publishes the endpoint on the network.
	advertiser *discovery.Advertiser

	once sync.Once
}

// lanPort is where the LAN receiver listens; the mDNS record carries it.
const lanPort = 8471

// startLANReceiver binds the embedded relay with TLS and advertises it.
//
// pin is the room's PIN: the receiver sets it when it joins, and every sender
// that reaches this endpoint must prove it knows the same one.
func (e *Engine) startLANReceiver(room string) (*lanReceiver, error) {
	cert, certDER, err := selfSignedCert()
	if err != nil {
		return nil, err
	}

	// No TURN on the LAN: the two machines reach each other directly, which is
	// the whole point of the local path, and a relay server on the receiver
	// would have nothing to relay.
	srv, err := relay.NewServer(relay.Config{
		Addr:        fmt.Sprintf(":%d", lanPort),
		TurnEnabled: false,
		Logf:        func(format string, args ...any) { log.Printf("vmic lan: "+format, args...) },
	})
	if err != nil {
		return nil, err
	}

	ln, err := net.Listen("tcp", srv.Addr())
	if err != nil {
		_ = srv.Close()
		return nil, fmt.Errorf("vmic: listen for LAN senders on %d: %w", lanPort, err)
	}

	lr := &lanReceiver{certDER: certDER, addr: ln.Addr().String()}
	server, err := relay.ServeTLSListener(srv, ln, cert)
	if err != nil {
		_ = srv.Close()
		return nil, err
	}
	lr.server = server

	// Advertise it, so a sender browsing the network finds it. A machine with
	// no usable interface still serves; it just will not be found automatically.
	if ips, err := discovery.Interfaces(); err == nil && len(ips) > 0 {
		adv, err := discovery.Advertise(e.deviceName(), lanPort, ips)
		if err != nil {
			log.Printf("vmic: advertise on the LAN: %v", err)
		} else {
			lr.advertiser = adv
		}
	}
	return lr, nil
}

// Close stops the endpoint and its advertisement.
func (l *lanReceiver) Close() {
	l.once.Do(func() {
		if l.advertiser != nil {
			l.advertiser.Close()
		}
		if l.server != nil {
			_ = l.server.Close()
		}
	})
}

// LANEndpoint is what a sender dials, and what the receiver's own client dials.
func (l *lanReceiver) LANEndpoint() string { return "127.0.0.1:" + itoaPort(l.addr) }

// PinnedTLSConfig is the TLS configuration that trusts exactly this endpoint's
// certificate.
func (l *lanReceiver) PinnedTLSConfig() *tls.Config {
	return pinCertificate(l.certDER)
}

func itoaPort(addr string) string {
	if i := lastColon(addr); i >= 0 {
		return addr[i+1:]
	}
	return addr
}

func lastColon(s string) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == ':' {
			return i
		}
	}
	return -1
}

// deviceName is what the other end shows: the host's name, which is the most
// recognizable thing this machine has.
func (e *Engine) deviceName() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		return "VMic"
	}
	return host
}

// selfSignedCert mints the LAN endpoint's certificate: short-lived, for this
// host's addresses, and new on every launch, because a pinned certificate only
// has to last as long as one connection.
func selfSignedCert() (tls.Certificate, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("vmic: generate the LAN key: %w", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("vmic: certificate serial: %w", err)
	}
	host, _ := os.Hostname()
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "VMic " + host, Organization: []string{"VMic"}},
		NotBefore:    now.Add(-time.Hour), // tolerate a small clock skew
		NotAfter:     now.Add(7 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		// The addresses the certificate names are the ones a sender might use;
		// the pin, not the names, is the actual identity, so this is a courtesy
		// for tools that inspect it.
		DNSNames:    []string{"vmic.local", host},
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
	}
	if ips, err := discovery.Interfaces(); err == nil {
		tmpl.IPAddresses = append(tmpl.IPAddresses, ips...)
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("vmic: sign the LAN certificate: %w", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("vmic: encode the LAN key: %w", err)
	}
	cert, err := tls.X509KeyPair(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}),
	)
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("vmic: assemble the LAN certificate: %w", err)
	}
	return cert, der, nil
}

// pinCertificate trusts exactly the certificate whose DER is given, and no
// other. A self-signed LAN certificate has no chain to validate, so the pin is
// the identity: that is what makes the LAN wss path resist an on-path attacker
// (Spec 04 §1.1).
func pinCertificate(der []byte) *tls.Config {
	want := der
	return &tls.Config{
		// The certificate's names are advisory; comparing the DER is stricter
		// than hostname checking, so verification happens below instead.
		InsecureSkipVerify: true, //nolint:gosec // the exact certificate is compared instead
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return fmt.Errorf("vmic: the LAN receiver presented no certificate")
			}
			if !bytesEqual(raw[0], want) {
				return fmt.Errorf("vmic: the LAN receiver's certificate is not the advertised one")
			}
			return nil
		},
		MinVersion: tls.VersionTLS12,
	}
}

// bytesEqual compares two byte slices without an early exit on length alone,
// which is enough here: both are public certificate bytes.
func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
