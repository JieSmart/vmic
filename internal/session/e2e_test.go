package session

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jiesmart/vmic/internal/audio"
	"github.com/jiesmart/vmic/internal/audio/dsp"
	"github.com/jiesmart/vmic/internal/relay"
	"github.com/jiesmart/vmic/internal/transport/signaling"
	"github.com/jiesmart/vmic/internal/transport/webrtc"
)

// This is the end-to-end test the spec's integration row asks for: a real relay,
// two real WebRTC peers, real Opus, and the real session state machines on both
// ends - a sender's controller encoding a tone and a receiver's controller
// decoding it into a sink. Nothing here is faked but the microphone and the sound
// card.
func TestEndToEndThroughRelay(t *testing.T) {
	testDSPRoot(t)
	if ok, reason := dsp.OpusStatus(); !ok {
		t.Skipf("libopus is not staged: %s", reason)
	}

	const (
		room = "end-to-end"
		pin  = "482910"
	)

	// The relay, on a random port.
	srv, err := relay.NewServer(relay.Config{
		Secret:      "e2e-secret",
		TurnEnabled: false,
		Logf:        func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("relay: %v", err)
	}
	httpSrv := httptest.NewServer(srv.Handler())
	defer httpSrv.Close()
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(httpSrv.URL, "http") + "/signal"

	// The receiver: a real sink that records, a real Opus decoder.
	sink := &recordingSink{}
	recvDecoder, err := dsp.NewDecoder()
	if err != nil {
		t.Fatalf("receiver decoder: %v", err)
	}
	defer recvDecoder.Close()

	recvEvents := Events{}
	recv, err := New(Config{
		Role:          ReceiveRole,
		Room:          room,
		PIN:           pin,
		InstanceID:    "e2e-receiver",
		DeviceName:    "Test Receiver",
		Sink:          sink,
		Audio:         &decoderAudio{dec: recvDecoder},
		AutoReconnect: false,
		Events:        recvEvents,
		Connect: func() (Transport, error) {
			return dialRelay(wsURL, room, pin, ReceiveRole, "e2e-receiver", "Test Receiver")
		},
	})
	if err != nil {
		t.Fatalf("receiver: %v", err)
	}
	defer recv.Shutdown()

	// The sender: a real Opus encoder.
	enc, err := dsp.NewEncoder(dsp.EncoderOptions{BitrateBPS: 48000, FEC: true})
	if err != nil {
		t.Fatalf("sender encoder: %v", err)
	}
	defer enc.Close()

	var mu sync.Mutex
	var peerNames []string
	send, err := New(Config{
		Role:          SendRole,
		Room:          room,
		PIN:           pin,
		InstanceID:    "e2e-sender",
		DeviceName:    "Test Sender",
		Audio:         &encoderAudio{enc: enc},
		AutoReconnect: false,
		Events: Events{OnPeer: func(name string) {
			mu.Lock()
			peerNames = append(peerNames, name)
			mu.Unlock()
		}},
		Connect: func() (Transport, error) {
			return dialRelay(wsURL, room, pin, SendRole, "e2e-sender", "Test Sender")
		},
	})
	if err != nil {
		t.Fatalf("sender: %v", err)
	}
	defer send.Shutdown()

	// The receiver joins first: it is the room's creator.
	if err := recv.Connect(); err != nil {
		t.Fatalf("receiver connect: %v", err)
	}
	if recv.State() != Connected {
		t.Fatalf("receiver state %s", recv.State())
	}

	if err := send.Connect(); err != nil {
		t.Fatalf("sender connect: %v", err)
	}
	if send.State() != Connected {
		t.Fatalf("sender state %s", send.State())
	}

	// Let ICE and DTLS finish. A peer reports Connected only once media can
	// flow, and sending before that drops packets into a transport that is not
	// up yet: under -race the negotiation takes longer, which is exactly the
	// case a fixed sleep gets wrong.
	waitPeerConnected(t, send)

	// Send a second of audio as 20ms frames of a tone.
	frames := make([]float32, audio.OpusFrameSamples)
	for i := range frames {
		// A 440Hz tone, as the spec's own DSP test uses.
		frames[i] = float32(0.3 * sinTone(i))
	}
	for i := 0; i < 50; i++ {
		if err := send.SendAudio(frames); err != nil {
			t.Fatalf("send frame %d: %v", i, err)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// The receiver must have played something: the whole chain works.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		sink.mu.Lock()
		played := sink.frames
		sink.mu.Unlock()
		if played > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	sink.mu.Lock()
	played := sink.frames
	samples := sink.samples
	sink.mu.Unlock()
	if played == 0 {
		t.Fatal("no audio reached the receiver's sink")
	}
	if samples == 0 {
		t.Error("the sink got frames of no samples")
	}
	t.Logf("receiver played %d frames (%d samples) from 50 sent", played, samples)

	// The jitter buffer's own numbers must show real packets arriving.
	if buf := recv.Jitter(); buf != nil {
		stats := buf.Stats()
		if stats.Received == 0 {
			t.Error("the jitter buffer received nothing")
		}
		t.Logf("jitter: received=%d delivered=%d concealed=%d silence=%d",
			stats.Received, stats.Delivered, stats.Concealed, stats.SilenceSlots)
	}
}

// waitPeerConnected waits until the session's peer can carry media.
func waitPeerConnected(t *testing.T, c *Controller) {
	t.Helper()
	if c.cfg.Role != SendRole {
		return
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		tp := c.transport
		c.mu.Unlock()
		if tp == nil {
			t.Fatal("the session has no transport")
		}
		if p, ok := tp.Peer().(*webrtc.Peer); ok && p.ConnectionState() == webrtc.Connected {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the sender's peer never connected")
}

// dialRelay connects a session to the relay: real WebSocket, real handshake,
// real WebRTC.
func dialRelay(url, room, pin string, role Role, instance, name string) (Transport, error) {
	peer, err := webrtc.NewPeer(webrtc.Config{}, role == SendRole)
	if err != nil {
		return nil, err
	}
	client, err := signaling.Dial(signaling.ClientOptions{URL: url})
	if err != nil {
		_ = peer.Close()
		return nil, err
	}
	joined, err := client.Handshake(signaling.Hello{
		Room:             room,
		Role:             roleName(role),
		ClientInstanceID: instance,
		DeviceName:       name,
		Version:          1,
	}, pin, peer.LocalFingerprint())
	if err != nil {
		_ = peer.Close()
		_ = client.Close()
		return nil, err
	}

	t := &testTransport{peer: peer, sig: client, epoch: joined.Epoch}
	client.OnMessage(func(typ string, data json.RawMessage) {
		// Media plumbing applies to the peer; everything else goes to the
		// session.
		switch typ {
		case signaling.TypeICECandidate:
			var cand signaling.ICECandidate
			if err := json.Unmarshal(data, &cand); err == nil {
				_ = peer.AddICECandidate(cand.Candidate)
			}
		default:
			t.deliver(typ, data)
		}
	})
	client.FinishHandshake()

	// The offer/answer, as internal/app runs it.
	if role == SendRole {
		offer, err := peer.CreateOffer()
		if err != nil {
			return nil, err
		}
		if err := client.Send(signaling.TypeOffer, signaling.SessionDescription{Epoch: joined.Epoch, SDP: offer}); err != nil {
			return nil, err
		}
		answer, err := awaitSDP(client, signaling.TypeAnswer, 10*time.Second)
		if err != nil {
			return nil, err
		}
		if err := peer.AcceptAnswer(answer); err != nil {
			return nil, err
		}
	} else {
		// A receiver answers the offer when it arrives, without blocking the
		// join: the sender may not have joined yet.
		go func() {
			offer, err := awaitSDP(client, signaling.TypeOffer, 20*time.Second)
			if err != nil {
				return
			}
			answer, err := peer.CreateAnswer(offer)
			if err != nil {
				return
			}
			_ = client.Send(signaling.TypeAnswer, signaling.SessionDescription{Epoch: joined.Epoch, SDP: answer})
		}()
	}
	return t, nil
}

// awaitSDP waits for one SDP message.
//
// The channel is buffered and the listener sends without blocking, so a message
// that arrives while the caller is still setting up is kept rather than lost.
func awaitSDP(c *signaling.Client, want string, timeout time.Duration) (string, error) {
	out := make(chan string, 4)
	c.OnMessage(func(typ string, data json.RawMessage) {
		if typ != want {
			return
		}
		var sd signaling.SessionDescription
		if err := json.Unmarshal(data, &sd); err == nil {
			select {
			case out <- sd.SDP:
			default:
			}
		}
	})
	select {
	case sdp := <-out:
		return sdp, nil
	case <-time.After(timeout):
		return "", errTimeout
	case <-c.Done():
		return "", errClosed
	}
}

var (
	errTimeout = &timeoutError{}
	errClosed  = &closedError{}
)

type timeoutError struct{}

func (*timeoutError) Error() string { return "timed out waiting for SDP" }

type closedError struct{}

func (*closedError) Error() string { return "the connection closed" }

// testTransport is a session.Transport over a real client and peer.
type testTransport struct {
	peer     *webrtc.Peer
	sig      *signaling.Client
	epoch    uint64
	mu       sync.Mutex
	onCtl    func(string, []byte)
	onClosed func(ReconnectReason)
	closed   bool
}

func (t *testTransport) Peer() MediaPeer { return t.peer }

func (t *testTransport) SendControl(typ string, body any) error {
	return t.sig.Send(typ, body)
}

func (t *testTransport) OnControl(fn func(string, []byte)) {
	t.mu.Lock()
	t.onCtl = fn
	t.mu.Unlock()
}

func (t *testTransport) OnClosed(fn func(ReconnectReason)) {
	t.mu.Lock()
	t.onClosed = fn
	t.mu.Unlock()
	t.sig.OnClose(func(error) { t.fire(ReasonNetwork) })
}

func (t *testTransport) deliver(typ string, data []byte) {
	t.mu.Lock()
	fn := t.onCtl
	t.mu.Unlock()
	if fn != nil {
		fn(typ, data)
	}
}

func (t *testTransport) fire(r ReconnectReason) {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.closed = true
	fn := t.onClosed
	t.mu.Unlock()
	if fn != nil {
		fn(r)
	}
}

func (t *testTransport) Close() error {
	_ = t.peer.Close()
	return t.sig.Close()
}

// roleName maps a role for the protocol.
func roleName(r Role) string {
	if r == SendRole {
		return signaling.RoleSender
	}
	return signaling.RoleReceiver
}

// recordingSink records what it played.
type recordingSink struct {
	mu      sync.Mutex
	frames  int
	samples int
}

func (s *recordingSink) Write(interleaved []float32, frames int) (int, error) {
	s.mu.Lock()
	s.frames++
	s.samples += frames
	s.mu.Unlock()
	return frames, nil
}

func (s *recordingSink) Channels() int { return 2 }
func (s *recordingSink) Close() error  { return nil }

// encoderAudio is a sender's audio side.
type encoderAudio struct{ enc *dsp.Encoder }

func (a *encoderAudio) Encoder() Encoder { return a.enc }
func (a *encoderAudio) Decoder() Decoder { return nil }

// decoderAudio is a receiver's audio side.
type decoderAudio struct{ dec *dsp.Decoder }

func (a *decoderAudio) Encoder() Encoder { return nil }
func (a *decoderAudio) Decoder() Decoder { return a.dec }

// sinTone is one sample of a 440Hz tone at 48kHz.
func sinTone(i int) float64 {
	// A sine by its Taylor series is enough for a test signal; the encoder does
	// not care about the exact shape.
	phase := 2 * 3.141592653589793 * 440 * float64(i) / 48000
	// Wrap to [-pi, pi] so the series converges.
	for phase > 3.141592653589793 {
		phase -= 2 * 3.141592653589793
	}
	x, x2 := phase, phase*phase
	return x - x*x2/6 + x*x2*x2/120 - x*x2*x2*x2/5040
}

// testDSPRoot points the codec at the repository's staged libraries.
func testDSPRoot(t *testing.T) {
	t.Helper()
	if dsp.ResourceRoot() != "" {
		return
	}
	// internal/session is two directories below the repository root.
	dsp.SetResourceRoot("../../resources")
}
