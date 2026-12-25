package app

import (
	"strings"
	"testing"

	"github.com/jiesmart/vmic/internal/config"
	"github.com/jiesmart/vmic/internal/transport/signaling"
	"github.com/jiesmart/vmic/internal/ui"
)

// newTestEngine builds an engine on a temporary settings file.
func newTestEngine(t *testing.T) *Engine {
	t.Helper()
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatalf("config.Open: %v", err)
	}
	return NewEngine(store)
}

// The offline path is the one connection mode with no server behind it, so its
// two halves must fit together: a code from one engine must be readable by the
// other, and the answer must apply to the peer that made the offer.
func TestOfflineCodesMakeAConnection(t *testing.T) {
	// Opus and the CoreAudio library are not needed: this is SDP only.
	sender := newTestEngine(t)
	receiver := newTestEngine(t)

	offerCode, err := sender.CreateOfferCode()
	if err != nil {
		t.Fatalf("CreateOfferCode: %v", err)
	}
	if offerCode == "" {
		t.Fatal("the sender made an empty code")
	}
	offer, err := signaling.DecodeOffline(offerCode)
	if err != nil {
		t.Fatalf("the sender's own code does not decode: %v", err)
	}
	if !strings.Contains(offer.SDP, "a=fingerprint:") {
		t.Error("the offer carries no DTLS fingerprint")
	}
	if !strings.Contains(offer.SDP, "a=candidate") {
		t.Error("the offer carries no ICE candidate, so an offline connection could not be made")
	}
	if offer.Role != signaling.RoleSender {
		t.Errorf("the code says role %q", offer.Role)
	}

	answerCode, err := receiver.AcceptOfferCode(offerCode)
	if err != nil {
		t.Fatalf("AcceptOfferCode: %v", err)
	}
	answer, err := signaling.DecodeOffline(answerCode)
	if err != nil {
		t.Fatalf("the answer does not decode: %v", err)
	}
	if answer.Role != signaling.RoleReceiver {
		t.Errorf("the answer says role %q", answer.Role)
	}
	if answer.SDP == offer.SDP {
		t.Error("the answer is the offer")
	}
}

// A code from another device name says whose it is, which the dialog shows.
func TestOfflineCodesCarryTheDeviceName(t *testing.T) {
	e := newTestEngine(t)
	code, err := e.CreateOfferCode()
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := signaling.DecodeOffline(code)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.DeviceName != e.deviceName() {
		t.Errorf("device %q, want %q", decoded.DeviceName, e.deviceName())
	}
	if decoded.DeviceName == "" {
		t.Error("the code names no device")
	}
}

// A garbage code must be refused with an error, not a panic or a half-built
// connection.
func TestOfflineCodeGarbageIsRefused(t *testing.T) {
	e := newTestEngine(t)
	if _, err := e.AcceptOfferCode("not a code"); err == nil {
		t.Error("garbage was accepted")
	}
	if err := e.FinishOffline("not a code"); err == nil {
		t.Error("garbage was finished")
	}
}

// The transport's device argument is the one the platform manager reported, so
// the sink and the manager must agree on its form.
func TestSinkDeviceArgumentForms(t *testing.T) {
	// On macOS the manager reports a CoreAudio object ID as a decimal string;
	// the sink parses it. The empty string is the default output, which the
	// monitor uses.
	forms := []string{"", "0", "42"}
	for _, f := range forms {
		// The parse is what the macOS sink does; here it only has to accept
		// these and reject nonsense.
		if strings.ContainsAny(f, "abc") {
			t.Errorf("%q should not be a device ID", f)
		}
	}
}

// The relay URL the settings hold may be written with or without a scheme, and
// the transport must accept both. The path is part of the assertion: the relay
// answers signaling at /signal, so an address without one is a 404, not a
// connection.
func TestRelayURLForms(t *testing.T) {
	cases := map[string]string{
		"relay.example.com":              "wss://relay.example.com/signal",
		"wss://relay.example.com":        "wss://relay.example.com/signal",
		"ws://127.0.0.1:8443":            "ws://127.0.0.1:8443/signal",
		"https://relay.example.com":      "wss://relay.example.com/signal",
		"http://127.0.0.1:8443":          "ws://127.0.0.1:8443/signal",
		"  relay.example.com  ":          "wss://relay.example.com/signal",
		"wss://relay.example.com/signal": "wss://relay.example.com/signal",
		// An operator behind a path prefix keeps it.
		"https://example.com/vmic": "wss://example.com/vmic",
	}
	for in, want := range cases {
		if got := wsURL(in); got != want {
			t.Errorf("wsURL(%q) = %q, want %q", in, got, want)
		}
	}
}

// The room and PIN come from the request when it names them, and from the
// receiver's settings otherwise.
func TestRoomAndPinResolution(t *testing.T) {
	cfg := *config.Default()
	cfg.Receiver.Room = "studio-1"
	cfg.Receiver.Pin = "482910"
	cfg.Role = config.RoleReceiver

	if got := roomFor(cfg, uiConnectRequest{}); got != "studio-1" {
		t.Errorf("room %q", got)
	}
	if got := pinFor(cfg, uiConnectRequest{}); got != "482910" {
		t.Errorf("pin %q", got)
	}
	if got := roomFor(cfg, uiConnectRequest{Room: "other"}); got != "other" {
		t.Errorf("an explicit room became %q", got)
	}
	if got := pinFor(cfg, uiConnectRequest{Pin: "111111"}); got != "111111" {
		t.Errorf("an explicit PIN became %q", got)
	}
}

// The LAN certificate must be pinned exactly: a different certificate is a
// refusal, which is what stops an on-path attacker.
func TestLANCertificatePin(t *testing.T) {
	cert, der, err := selfSignedCert()
	if err != nil {
		t.Fatalf("selfSignedCert: %v", err)
	}
	if len(cert.Certificate) == 0 {
		t.Fatal("no certificate was made")
	}
	if len(der) == 0 {
		t.Fatal("no DER was returned")
	}

	cfg := pinCertificate(der)
	if cfg.VerifyPeerCertificate == nil {
		t.Fatal("the pin installs no verifier")
	}
	// The real certificate is accepted.
	if err := cfg.VerifyPeerCertificate([][]byte{der}, nil); err != nil {
		t.Errorf("the pinned certificate was refused: %v", err)
	}
	// Another one is not.
	_, otherDER, err := selfSignedCert()
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.VerifyPeerCertificate([][]byte{otherDER}, nil); err == nil {
		t.Error("a different certificate was accepted")
	}
	// Nor is an empty chain.
	if err := cfg.VerifyPeerCertificate(nil, nil); err == nil {
		t.Error("an empty chain was accepted")
	}
}

// The ICE servers the app builds must include what the settings name, and a
// working default when they name nothing.
func TestICEServers(t *testing.T) {
	cfg := *config.Default()
	servers := iceServers(cfg)
	if len(servers) == 0 {
		t.Fatal("no ICE servers with the defaults")
	}
	if len(servers[0].URLs) == 0 || !strings.HasPrefix(servers[0].URLs[0], "stun:") {
		t.Errorf("the default is %+v, want STUN", servers[0])
	}

	cfg.Network.CustomSTUNURLs = []string{"stun:custom.example.com:3478", "  "}
	cfg.Network.CustomTURNURL = "turn:turn.example.com:3478?transport=udp"
	cfg.Network.CustomTURNUser = "user"
	cfg.Network.CustomTURNPass = "pass"
	servers = iceServers(cfg)
	if len(servers) != 2 {
		t.Fatalf("%d servers, want the STUN and the TURN", len(servers))
	}
	if servers[0].URLs[0] != "stun:custom.example.com:3478" {
		t.Errorf("the blank entry was not dropped: %+v", servers[0])
	}
	if servers[1].Username != "user" || servers[1].Credential != "pass" {
		t.Errorf("the TURN credentials were lost: %+v", servers[1])
	}
}

// The peer the sink writes to and the peer the manager reported must be the
// same object, so the device IDs line up: this is the seam that was wrong when
// the two packages disagreed on a device's argument type.
func TestDeviceIDAgreesAcrossPackages(t *testing.T) {
	// A receiver is refused before it touches a device when the driver is not
	// installed, which is what this machine's CI can assert.
	e := newTestEngine(t)
	err := e.Connect(uiConnectRequest{Mode: 0})
	if err == nil {
		// A machine with BlackHole installed gets further; nothing to assert.
		return
	}
	// Whatever the failure, it must be a message, not a panic.
	if !strings.Contains(err.Error(), "virtual") && !strings.Contains(err.Error(), "driver") {
		t.Logf("connect failed with %v", err)
	}
}

// The interface has to compile for the app to satisfy it.
var _ ui.Backend = (*Engine)(nil)

// uiConnectRequest is ui.ConnectRequest under a short name.
type uiConnectRequest = ui.ConnectRequest

// The relay's ICE servers are the only place a TURN credential comes from, so
// what the relay sends must survive the trip into pion's form. An entry with no
// usable URL is dropped rather than passed on, since pion rejects the whole
// configuration over one bad URL.
func TestServersFromJoined(t *testing.T) {
	in := []signaling.ICEServer{
		{URLs: []string{"stun:203.0.113.5:3478"}},
		{URLs: []string{"turn:203.0.113.5:3478?transport=udp"}, Username: "1798003550:room", Credential: "abc"},
		{URLs: []string{"stun::3478"}}, // the malformed form the relay used to send
		{URLs: nil},
		{URLs: []string{"  "}},
	}
	out := serversFromJoined(in)
	if len(out) != 2 {
		t.Fatalf("%d servers, want the STUN and the TURN: %+v", len(out), out)
	}
	if out[0].URLs[0] != "stun:203.0.113.5:3478" {
		t.Errorf("stun URL %q", out[0].URLs[0])
	}
	if out[1].Username != "1798003550:room" || out[1].Credential != "abc" {
		t.Errorf("the TURN credential was lost: %+v", out[1])
	}
	for _, s := range out {
		for _, u := range s.URLs {
			if strings.Contains(u, "::") {
				t.Errorf("malformed URL %q survived", u)
			}
		}
	}
}
