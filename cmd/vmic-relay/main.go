// Command vmic-relay is the self-hosted backend: one binary that serves the
// WebSocket signaling endpoint and the bundled STUN/TURN server
// (Spec 04 §4.1).
package main

import (
	"crypto/tls"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jiesmart/vmic/internal/relay"
)

func main() {
	var (
		listen      = flag.String("listen", ":8443", "address for the signaling WebSocket endpoint")
		turnPort    = flag.Int("turn-port", 3478, "UDP port for STUN and TURN")
		publicIP    = flag.String("public-ip", "", "public IP that relayed candidates carry (required with TURN)")
		relayMin    = flag.Int("relay-port-min", 49152, "lowest UDP relay port")
		relayMax    = flag.Int("relay-port-max", 49252, "highest UDP relay port")
		secret      = flag.String("secret", "", "shared secret that signs TURN credentials (required)")
		token       = flag.String("token", "", "optional access token clients must present")
		noTurn      = flag.Bool("no-turn", false, "serve signaling only")
		trustProxy  = flag.Bool("trust-proxy", false, "honor X-Forwarded-For for per-IP limits (only behind a trusted proxy)")
		roomIdleSec = flag.Int("room-idle", 300, "seconds an empty room survives")
		tlsCert     = flag.String("tls-cert", "", "TLS certificate; leave empty behind a TLS proxy")
		tlsKey      = flag.String("tls-key", "", "TLS key; leave empty behind a TLS proxy")
		healthcheck = flag.Bool("healthcheck", false, "probe local /healthz and exit 0 if healthy (for Docker distroless)")
	)
	flag.Parse()

	if *healthcheck {
		if err := runHealthcheck(*listen, *tlsCert != "" && *tlsKey != ""); err != nil {
			log.Printf("vmic-relay: healthcheck failed: %v", err)
			os.Exit(1)
		}
		return
	}

	if *secret == "" {
		// Without a secret there is nothing to sign credentials with, and a TURN
		// server anyone can mint credentials for is an open relay. Refusing is
		// the only safe answer.
		log.Fatal("vmic-relay: --secret is required")
	}
	if !*noTurn && *publicIP == "" {
		log.Fatal("vmic-relay: --public-ip is required unless --no-turn is set")
	}

	cfg := relay.Config{
		Addr:         *listen,
		Secret:       *secret,
		PublicIP:     *publicIP,
		TurnPort:     *turnPort,
		RelayPortMin: *relayMin,
		RelayPortMax: *relayMax,
		TurnEnabled:  !*noTurn,
		RequireToken: *token,
		TrustProxy:   *trustProxy,
		RoomIdle:     secondsToDuration(*roomIdleSec),
	}
	srv, err := relay.NewServer(cfg)
	if err != nil {
		log.Fatalf("vmic-relay: %v", err)
	}
	defer srv.Close()

	// Graceful shutdown: srv.Close() drains HTTP, closes TURN allocations, and
	// stops background goroutines so Serve/ServeTLS returns nil cleanly.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sig
		log.Print("vmic-relay: stopping")
		if err := srv.Close(); err != nil {
			log.Printf("vmic-relay: shutdown error: %v", err)
		}
	}()

	if *tlsCert != "" && *tlsKey != "" {
		if err := srv.ServeTLS(*tlsCert, *tlsKey); err != nil {
			log.Fatalf("vmic-relay: %v", err)
		}
		return
	}
	if err := srv.Serve(); err != nil {
		log.Fatalf("vmic-relay: %v", err)
	}
}

// runHealthcheck probes the local signaling server's /healthz endpoint.
func runHealthcheck(listenAddr string, useTLS bool) error {
	host, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return fmt.Errorf("parse listen address %q: %w", listenAddr, err)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	scheme := "http"
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if useTLS {
		scheme = "https"
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	client := &http.Client{Timeout: 3 * time.Second, Transport: transport}
	url := fmt.Sprintf("%s://%s/healthz", scheme, net.JoinHostPort(host, port))
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s returned status %d", url, resp.StatusCode)
	}
	return nil
}

// secondsToDuration converts the flag to a duration, treating a non-positive
// value as "use the default".
func secondsToDuration(s int) time.Duration {
	if s <= 0 {
		return 0
	}
	return time.Duration(s) * time.Second
}
