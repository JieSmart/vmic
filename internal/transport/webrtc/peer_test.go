package webrtc

import (
	"strings"
	"sync"
	"testing"
	"time"
)

// Spec 06 §1 "WebRTC 集成": two peers in one process complete a negotiation, an
// Opus packet written on one end comes out the other, the DataChannel carries
// control messages, and the stats report real numbers.
//
// A loopback test is a real test here: pion puts up genuine DTLS-SRTP and ICE
// over the host's own interfaces, so a passing run exercises the same code the
// wire path does, minus the network.
func TestLoopbackCarriesAudioAndControl(t *testing.T) {
	var (
		mu       sync.Mutex
		received [][]byte
		seqs     []uint16
		control  [][]byte
	)

	onAudio := func(payload []byte, seq uint16, _ uint32, _ bool) {
		mu.Lock()
		received = append(received, append([]byte(nil), payload...))
		seqs = append(seqs, seq)
		mu.Unlock()
	}
	onData := func(b []byte) {
		mu.Lock()
		control = append(control, append([]byte(nil), b...))
		mu.Unlock()
	}

	// The receiver answers; the sender offers.
	receiver, err := NewPeer(Config{OnAudio: onAudio, OnData: onData}, false)
	if err != nil {
		t.Fatalf("receiver: %v", err)
	}
	defer receiver.Close()

	offerer, err := NewPeer(Config{}, true)
	if err != nil {
		t.Fatalf("offerer: %v", err)
	}
	defer offerer.Close()

	offer, err := offerer.CreateOffer()
	if err != nil {
		t.Fatalf("offer: %v", err)
	}
	answer, err := receiver.CreateAnswer(offer)
	if err != nil {
		t.Fatalf("answer: %v", err)
	}
	if err := offerer.AcceptAnswer(answer); err != nil {
		t.Fatalf("accept: %v", err)
	}

	// Wait for the connection: both sides have to finish ICE and DTLS.
	waitConnected(t, offerer)

	// Prime the stats baseline so BitrateKbps reflects the delta of packets sent below.
	if _, err := receiver.ReadStats(); err != nil {
		t.Fatalf("baseline stats: %v", err)
	}

	// Send a few packets with distinctive payloads.
	payloads := [][]byte{{0x01, 0x02, 0x03}, {0x04, 0x05}, {0x06, 0x07, 0x08, 0x09}}
	for _, p := range payloads {
		if err := offerer.SendAudio(p); err != nil {
			t.Fatalf("send audio: %v", err)
		}
		time.Sleep(20 * time.Millisecond) // let the RTP path deliver
	}

	// And a control message.
	const hello = `{"type":"state","data":{"muted":true}}`
	if err := offerer.SendData([]byte(hello)); err != nil {
		t.Fatalf("send data: %v", err)
	}

	// Check what arrived, allowing the media path a moment.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		gotAudio, gotControl := len(received), len(control)
		mu.Unlock()
		if gotAudio >= len(payloads) && gotControl >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(received) < len(payloads) {
		t.Fatalf("%d audio packets arrived, want %d", len(received), len(payloads))
	}
	// The payloads arrive intact and in order.
	for i, want := range payloads {
		if string(received[i]) != string(want) {
			t.Errorf("packet %d is %v, want %v", i, received[i], want)
		}
	}
	// The sequence numbers advance by one, which the jitter buffer relies on.
	for i := 1; i < len(seqs) && i < len(payloads); i++ {
		if seqs[i] != seqs[i-1]+1 {
			t.Errorf("seq %d is %d, previous %d", i, seqs[i], seqs[i-1])
		}
	}
	if len(control) != 1 || string(control[0]) != hello {
		t.Errorf("control channel delivered %q", control)
	}

	// Stats are non-zero once packets have flowed: Spec 06 §1 asks for that.
	stats, err := receiver.ReadStats()
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if stats.RTTMs == 0 && stats.BitrateKbps == 0 && stats.JitterMs == 0 {
		t.Errorf("stats are all zero after traffic: %+v", stats)
	}
}

// waitConnected waits for the peer's connection state to reach connected.
func waitConnected(t *testing.T, p *Peer) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if p.pc.ConnectionState() == peerConnectionConnected {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("the peers did not connect; state %v", p.pc.ConnectionState())
}

// Offline Full SDP: the same negotiation carried by two strings, with gathering
// complete before either side hands its description over (Spec 04 §1.4).
func TestOfflineFullSDP(t *testing.T) {
	offerer, err := NewPeer(Config{}, true)
	if err != nil {
		t.Fatal(err)
	}
	defer offerer.Close()

	offer, err := offerer.CreateOffer()
	if err != nil {
		t.Fatal(err)
	}
	// Waiting for gathering to complete is what the offline path needs; on a
	// loopback the candidates are already there, so this returns at once and
	// the offer is complete.
	select {
	case <-gatheringComplete(offerer):
	case <-time.After(4 * time.Second):
		t.Fatal("ICE gathering did not complete within 4s")
	}
	fullOffer := offerer.pc.LocalDescription().SDP
	if extractFingerprint(fullOffer) == "" {
		t.Fatal("the gathered offer has no DTLS fingerprint")
	}
	_ = offer

	receiver, err := NewPeer(Config{}, false)
	if err != nil {
		t.Fatal(err)
	}
	defer receiver.Close()
	answer, err := receiver.CreateAnswer(fullOffer)
	if err != nil {
		t.Fatalf("answer from a full offer: %v", err)
	}
	if err := offerer.AcceptAnswer(answer); err != nil {
		t.Fatalf("accept: %v", err)
	}
}

// The DTLS fingerprint must be extracted exactly, since the PIN HMAC covers it.
func TestFingerprintExtraction(t *testing.T) {
	const sdp = "v=0\r\no=- 1 1 IN IP4 0.0.0.0\r\na=fingerprint:sha-256 AB:CD:EF:01\r\na=setup:actpass\r\n"
	if got := extractFingerprint(sdp); got != "sha-256 AB:CD:EF:01" {
		t.Errorf("fingerprint %q", got)
	}
	if got := extractFingerprint("no fingerprint here"); got != "" {
		t.Errorf("a missing fingerprint gave %q", got)
	}
}

// LocalFingerprint must answer before any SDP exists, because the join that
// binds it happens before the offer is made. It must also agree with the SDP
// afterwards: the certificate is what pion signs with, so a disagreement would
// mean the HMAC covered one fingerprint while the media used another.
func TestLocalFingerprintExistsBeforeTheOffer(t *testing.T) {
	p, err := NewPeer(Config{}, true)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	before := p.LocalFingerprint()
	if before == "" {
		t.Fatal("no fingerprint before the offer, so the join's HMAC would cover an empty string")
	}
	if !strings.HasPrefix(before, "sha-256 ") {
		t.Errorf("fingerprint %q is not an algorithm and a value", before)
	}

	offer, err := p.CreateOffer()
	if err != nil {
		t.Fatal(err)
	}
	if fromSDP := extractFingerprint(offer); fromSDP != before {
		t.Errorf("the SDP says %q but the certificate says %q", fromSDP, before)
	}
}

func TestSendAfterCloseReportsClosed(t *testing.T) {
	p, err := NewPeer(Config{}, true)
	if err != nil {
		t.Fatal(err)
	}
	p.Close()
	if err := p.SendData([]byte("x")); err != ErrClosed {
		t.Errorf("SendData after Close: %v", err)
	}
	if err := p.SendAudio([]byte{1}); err != ErrClosed {
		t.Errorf("SendAudio after Close: %v", err)
	}
}
