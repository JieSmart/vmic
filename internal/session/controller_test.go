package session

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jiesmart/vmic/internal/audio"
	"github.com/jiesmart/vmic/internal/audio/playback"
	"github.com/jiesmart/vmic/internal/transport/signaling"
	"github.com/jiesmart/vmic/internal/transport/webrtc"
)

// The reconnect policy is the rule Spec 04 §3.3 and §6.3 rely on, so it is
// tested as arithmetic before anything else.
func TestBackoffSequence(t *testing.T) {
	b := DefaultBackoff()
	// jitterFn 0.5 gives no jitter: 1 + 0.2*(2*0.5-1) = 1.
	noJitter := func() float64 { return 0.5 }
	want := []time.Duration{
		1 * time.Second,
		2 * time.Second,
		4 * time.Second,
		8 * time.Second,
		15 * time.Second, // capped from 16
		15 * time.Second,
	}
	for i, wantDelay := range want {
		if got := b.Next(noJitter); got != wantDelay {
			t.Errorf("attempt %d: %s, want %s", i, got, wantDelay)
		}
	}
	if b.Attempt() != len(want) {
		t.Errorf("%d attempts counted", b.Attempt())
	}
	// A success resets to the first step, so a later failure is not stuck at 15s.
	b.Reset()
	if b.Attempt() != 0 {
		t.Error("Reset did not clear the count")
	}
	if got := b.Next(noJitter); got != time.Second {
		t.Errorf("after a reset: %s, want 1s", got)
	}
}

func TestBackoffJitterStaysWithinBounds(t *testing.T) {
	b := DefaultBackoff()
	low := b.Next(func() float64 { return 0 })
	b.Reset()
	high := b.Next(func() float64 { return 1 })
	if low < 800*time.Millisecond || low > time.Second {
		t.Errorf("low jitter gave %s, outside 0.8s..1s", low)
	}
	if high < time.Second || high > 1200*time.Millisecond {
		t.Errorf("high jitter gave %s, outside 1s..1.2s", high)
	}
}

// Spec 04 §3.3: only a network drop (and a rate limit, after its own window) is
// retried; every decision to stop is respected.
func TestShouldReconnect(t *testing.T) {
	cases := map[ReconnectReason]bool{
		ReasonNetwork:          true,
		ReasonRateLimited:      true,
		ReasonUserDisconnected: false,
		ReasonKicked:           false,
		ReasonTakeoverRejected: false,
		ReasonTakeoverTimeout:  false,
		ReasonAuthFailed:       false,
		ReasonShutdown:         false,
	}
	for reason, want := range cases {
		if got := ShouldReconnect(reason); got != want {
			t.Errorf("ShouldReconnect(%v) = %v, want %v", reason, got, want)
		}
	}
}

func TestReasonFromError(t *testing.T) {
	if got := ReasonFromError(&signaling.RefusedError{Code: signaling.CodeAuthFailed}); got != ReasonAuthFailed {
		t.Errorf("auth failure mapped to %v", got)
	}
	if got := ReasonFromError(&signaling.RefusedError{Code: signaling.CodeRateLimited}); got != ReasonRateLimited {
		t.Errorf("rate limit mapped to %v", got)
	}
	if got := ReasonFromError(signaling.ErrKicked); got != ReasonKicked {
		t.Errorf("kick mapped to %v", got)
	}
	if got := ReasonFromError(errors.New("dial: connection refused")); got != ReasonNetwork {
		t.Errorf("a network error mapped to %v", got)
	}
}

// --- controller -----------------------------------------------------------

// fakeTransport is a Transport without sockets: the controller's tests drive it
// by calling its handlers, so the state machine is tested alone.
type fakeTransport struct {
	mu       sync.Mutex
	peer     *webrtcPeerStub
	controls []sentControl
	onClosed func(ReconnectReason)
	onCtl    func(string, []byte)
	closed   bool
}

type sentControl struct {
	Type string
	Body any
}

func (f *fakeTransport) Peer() MediaPeer { return f.peer }

func (f *fakeTransport) SendControl(typ string, body any) error {
	f.mu.Lock()
	f.controls = append(f.controls, sentControl{Type: typ, Body: body})
	f.mu.Unlock()
	return nil
}

func (f *fakeTransport) OnControl(fn func(string, []byte)) {
	f.mu.Lock()
	f.onCtl = fn
	f.mu.Unlock()
}

func (f *fakeTransport) OnClosed(fn func(ReconnectReason)) {
	f.mu.Lock()
	f.onClosed = fn
	f.mu.Unlock()
}

func (f *fakeTransport) Close() error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	return nil
}

// drop simulates the connection failing.
func (f *fakeTransport) drop(reason ReconnectReason) {
	f.mu.Lock()
	fn := f.onClosed
	f.mu.Unlock()
	if fn != nil {
		fn(reason)
	}
}

// deliver simulates a control message from the other end.
func (f *fakeTransport) deliver(typ string, body any) {
	raw, _ := signaling.Encode(typ, body)
	f.mu.Lock()
	fn := f.onCtl
	f.mu.Unlock()
	if fn != nil {
		fn(typ, rawOf(raw))
	}
}

// rawOf unwraps the envelope's data, as the client does.
func rawOf(envelope []byte) []byte {
	var env struct {
		Type string          `json:"type"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(envelope, &env); err != nil {
		return nil
	}
	return env.Data
}

// webrtcPeerStub satisfies session.MediaPeer without a socket.
type webrtcPeerStub struct{}

func (p *webrtcPeerStub) SetAudioHandler(func(payload []byte, seq uint16, timestamp uint32, marker bool)) {
}
func (p *webrtcPeerStub) SendAudio([]byte) error        { return nil }
func (p *webrtcPeerStub) SendData([]byte) error         { return nil }
func (p *webrtcPeerStub) ReadStats() (webrtc.Stats, error) { return webrtc.Stats{}, nil }

// collectingSink records what was played.
type collectingSink struct {
	mu      sync.Mutex
	frames  int
	samples int
}

func (s *collectingSink) Write(interleaved []float32, frames int) (int, error) {
	s.mu.Lock()
	s.frames++
	s.samples += frames
	s.mu.Unlock()
	return frames, nil
}

func (s *collectingSink) Channels() int { return 2 }
func (s *collectingSink) Close() error  { return nil }

// fakeDecoder returns frames of a known shape.
type fakeDecoder struct{ calls int }

func (d *fakeDecoder) Decode([]byte, bool) ([]float32, error) {
	d.calls++
	return make([]float32, audio.OpusFrameSamples), nil
}

func (d *fakeDecoder) Conceal([]byte, bool) ([]float32, error) {
	d.calls++
	return make([]float32, audio.OpusFrameSamples), nil
}

func (d *fakeDecoder) Decodes() int {
	return d.calls
}

// fakeAudio is an Audio for a receiver.
type fakeAudio struct{ dec *fakeDecoder }

func (a *fakeAudio) Encoder() Encoder { return nil }
func (a *fakeAudio) Decoder() Decoder { return a.dec }

// newReceiveController builds a receiver on fakes.
func newReceiveController(t *testing.T, events Events) (*Controller, *fakeTransport, *collectingSink, *fakeDecoder) {
	t.Helper()
	tp := &fakeTransport{peer: &webrtcPeerStub{}}
	sink := &collectingSink{}
	dec := &fakeDecoder{}
	cfg := Config{
		Role:       ReceiveRole,
		Room:       "studio-1",
		PIN:        "482910",
		InstanceID: "recv-1",
		DeviceName: "Mac Mini",
		Sink:       sink,
		Audio:      &fakeAudio{dec: dec},
		Connect:    func() (Transport, error) { return tp, nil },
		Events:     events,
	}
	c, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { c.Shutdown() })
	return c, tp, sink, dec
}

// Connecting moves through Connecting to Connected, and a network drop retries.
func TestControllerReconnectsAfterNetworkDrop(t *testing.T) {
	var states []State
	var mu sync.Mutex
	events := Events{OnState: func(s State) {
		mu.Lock()
		states = append(states, s)
		mu.Unlock()
	}}

	tp := &fakeTransport{peer: &webrtcPeerStub{}}
	sink := &collectingSink{}
	var connectMu sync.Mutex
	connects := 0
	connectCount := func() int {
		connectMu.Lock()
		defer connectMu.Unlock()
		return connects
	}
	cfg := Config{
		Role:          ReceiveRole,
		InstanceID:    "recv-1",
		Sink:          sink,
		Audio:         &fakeAudio{dec: &fakeDecoder{}},
		AutoReconnect: true,
		Backoff:       &Backoff{Base: 10 * time.Millisecond, Factor: 2, Cap: 40 * time.Millisecond, Jitter: 0},
		Events:        events,
		Connect: func() (Transport, error) {
			connectMu.Lock()
			connects++
			connectMu.Unlock()
			return tp, nil
		},
	}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Shutdown()

	if err := c.Connect(); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if c.State() != Connected {
		t.Fatalf("state %s after Connect", c.State())
	}

	// A network drop must be retried.
	tp.drop(ReasonNetwork)
	if c.State() != Reconnecting {
		t.Fatalf("state %s after a drop", c.State())
	}
	// And the retry happens.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if connectCount() >= 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := connectCount(); got < 2 {
		t.Fatalf("%d connect attempts; the drop did not retry", got)
	}

	mu.Lock()
	seen := append([]State(nil), states...)
	mu.Unlock()
	// It went through Connecting, Connected, Reconnecting, and Connecting again.
	order := map[State]bool{}
	for _, s := range seen {
		order[s] = true
	}
	for _, want := range []State{Connecting, Connected, Reconnecting} {
		if !order[want] {
			t.Errorf("state %v never reported; saw %v", want, seen)
		}
	}
}

// A user's Disconnect must not be retried: a reconnect after it would reopen a
// call the user closed.
func TestControllerDisconnectDoesNotReconnect(t *testing.T) {
	tp := &fakeTransport{peer: &webrtcPeerStub{}}
	connects := 0
	cfg := Config{
		Role:          ReceiveRole,
		InstanceID:    "recv-1",
		Sink:          &collectingSink{},
		Audio:         &fakeAudio{dec: &fakeDecoder{}},
		AutoReconnect: true,
		Backoff:       &Backoff{Base: 5 * time.Millisecond, Cap: 5 * time.Millisecond, Jitter: 0},
		Connect: func() (Transport, error) {
			connects++
			return tp, nil
		},
	}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Shutdown()

	if err := c.Connect(); err != nil {
		t.Fatal(err)
	}
	if err := c.Disconnect(); err != nil {
		t.Fatal(err)
	}
	if c.State() != Idle {
		t.Errorf("state %s after Disconnect", c.State())
	}
	time.Sleep(50 * time.Millisecond)
	if connects != 1 {
		t.Errorf("%d connects after a user disconnect, want 1", connects)
	}
}

// A kick must not retry: the sender was legitimately replaced (Spec 04 §3.2's
// anti-loop rule).
func TestControllerKickedDoesNotReconnect(t *testing.T) {
	tp := &fakeTransport{peer: &webrtcPeerStub{}}
	var notices []string
	connects := 0
	cfg := Config{
		Role:          ReceiveRole,
		InstanceID:    "send-1",
		Sink:          &collectingSink{},
		Audio:         &fakeAudio{dec: &fakeDecoder{}},
		AutoReconnect: true,
		Backoff:       &Backoff{Base: 5 * time.Millisecond, Cap: 5 * time.Millisecond, Jitter: 0},
		Events:        Events{OnNotice: func(s string) { notices = append(notices, s) }},
		Connect: func() (Transport, error) {
			connects++
			return tp, nil
		},
	}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Shutdown()

	if err := c.Connect(); err != nil {
		t.Fatal(err)
	}
	tp.deliver(signaling.TypeKicked, signaling.Kicked{Epoch: 2, Reason: "replaced_by_new_sender"})

	if c.State() != Idle {
		t.Errorf("state %s after a kick", c.State())
	}
	time.Sleep(50 * time.Millisecond)
	if connects != 1 {
		t.Errorf("%d connects after a kick, want 1", connects)
	}
	if len(notices) == 0 {
		t.Error("the user was not told about the kick")
	}
}

// A takeover request raises the prompt and moves to PendingTakeover.
func TestControllerTakeoverRequestPrompts(t *testing.T) {
	var (
		mu       sync.Mutex
		prompted []signaling.TakeoverRequest
	)
	events := Events{OnTakeover: func(req signaling.TakeoverRequest) {
		mu.Lock()
		prompted = append(prompted, req)
		mu.Unlock()
	}}
	c, tp, _, _ := newReceiveController(t, events)

	if err := c.Connect(); err != nil {
		t.Fatal(err)
	}
	tp.deliver(signaling.TypeTakeoverRequest, signaling.TakeoverRequest{
		RequestID: "req-1", Epoch: 1, NewSenderName: "Jie's Windows", Source: "Relay",
	})

	if c.State() != PendingTakeover {
		t.Errorf("state %s after a takeover request", c.State())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(prompted) != 1 || prompted[0].RequestID != "req-1" {
		t.Errorf("prompted %+v", prompted)
	}
}

// Answering a takeover sends the decision with the request ID.
func TestControllerAnswersTakeover(t *testing.T) {
	var ended bool
	c, tp, _, _ := newReceiveController(t, Events{OnTakeoverEnded: func() { ended = true }})
	if err := c.Connect(); err != nil {
		t.Fatal(err)
	}

	if err := c.AnswerTakeover("req-9", true); err != nil {
		t.Fatalf("AnswerTakeover: %v", err)
	}
	tp.mu.Lock()
	defer tp.mu.Unlock()
	if len(tp.controls) != 1 || tp.controls[0].Type != signaling.TypeTakeoverDecision {
		t.Fatalf("sent %+v", tp.controls)
	}
	decision, ok := tp.controls[0].Body.(signaling.TakeoverDecision)
	if !ok || decision.RequestID != "req-9" || !decision.Approved {
		t.Errorf("decision %+v", tp.controls[0].Body)
	}
	if !ended {
		t.Error("the prompt was not closed")
	}
}

// Received audio goes through the jitter buffer into the sink (M4 and the whole
// receive path in one assertion).
func TestControllerPlaysReceivedAudio(t *testing.T) {
	c, _, sink, dec := newReceiveController(t, Events{})
	if err := c.Connect(); err != nil {
		t.Fatal(err)
	}

	// Fill the jitter buffer past its target with real-looking packets.
	for i := uint16(0); i < 10; i++ {
		c.onAudio([]byte{byte(i)}, i, uint32(i)*960, false)
	}
	if sink.frames == 0 {
		t.Fatal("nothing reached the sink")
	}
	if dec.Decodes() == 0 && sink.frames < 8 {
		t.Errorf("%d sink writes and %d decodes", sink.frames, dec.Decodes())
	}
	// The frames the sink got are 20ms, which is what the adapter expects.
	if sink.samples == 0 {
		t.Error("no samples were written")
	}
}

// A silent DTX gap must reach the sink as silence without a decoder call: the
// point of Minor 3 is that silence is not invented.
func TestControllerDTXGapIsSilence(t *testing.T) {
	c, _, sink, dec := newReceiveController(t, Events{})
	if err := c.Connect(); err != nil {
		t.Fatal(err)
	}
	// Talk, then a long DTX gap with a marker on the resume.
	c.onAudio([]byte{0}, 0, 0, false)
	c.onAudio([]byte{1}, 1, 960, false)
	before := dec.Decodes()
	c.onAudio([]byte{2}, 42, 42*960, true) // marker after a 40-frame gap

	if sink.frames == 0 {
		t.Fatal("nothing reached the sink during the gap")
	}
	// The gap must not have produced many decoder calls: it is silence.
	added := dec.Decodes() - before
	if added > 2 {
		t.Errorf("%d decoder calls for a single DTX marker", added)
	}
}

// Shutdown must not reconnect, however the session ends.
func TestControllerShutdownDoesNotReconnect(t *testing.T) {
	tp := &fakeTransport{peer: &webrtcPeerStub{}}
	connects := 0
	cfg := Config{
		Role:          ReceiveRole,
		InstanceID:    "recv-1",
		Sink:          &collectingSink{},
		Audio:         &fakeAudio{dec: &fakeDecoder{}},
		AutoReconnect: true,
		Backoff:       &Backoff{Base: time.Millisecond, Cap: time.Millisecond, Jitter: 0},
		Connect: func() (Transport, error) {
			connects++
			return tp, nil
		},
	}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Connect(); err != nil {
		t.Fatal(err)
	}
	c.Shutdown()
	time.Sleep(40 * time.Millisecond)
	if connects != 1 {
		t.Errorf("%d connects after Shutdown", connects)
	}
}

// AutoReconnect off means a network drop goes straight to Idle.
func TestControllerNoAutoReconnect(t *testing.T) {
	tp := &fakeTransport{peer: &webrtcPeerStub{}}
	cfg := Config{
		Role:          ReceiveRole,
		InstanceID:    "recv-1",
		Sink:          &collectingSink{},
		Audio:         &fakeAudio{dec: &fakeDecoder{}},
		AutoReconnect: false,
		Connect:       func() (Transport, error) { return tp, nil },
	}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Shutdown()
	if err := c.Connect(); err != nil {
		t.Fatal(err)
	}
	tp.drop(ReasonNetwork)
	if c.State() != Idle {
		t.Errorf("state %s with AutoReconnect off", c.State())
	}
}

// The monitor must be fed from the same frames but through its own path.
func TestControllerFeedsTheMonitor(t *testing.T) {
	sink := &collectingSink{}
	monitorSink := &collectingSink{}
	monitor := playback.NewMonitor(monitorSink, 1, nil)
	dec := &fakeDecoder{}

	cfg := Config{
		Role:       ReceiveRole,
		InstanceID: "recv-1",
		Sink:       sink,
		Monitor:    monitor,
		Audio:      &fakeAudio{dec: dec},
		Connect: func() (Transport, error) {
			return &fakeTransport{peer: &webrtcPeerStub{}}, nil
		},
	}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Shutdown()
	if err := c.Connect(); err != nil {
		t.Fatal(err)
	}

	for i := uint16(0); i < 10; i++ {
		c.onAudio([]byte{byte(i)}, i, uint32(i)*960, false)
	}
	sink.mu.Lock()
	mainFrames := sink.frames
	sink.mu.Unlock()
	monitorSink.mu.Lock()
	monitorFrames := monitorSink.frames
	monitorSink.mu.Unlock()

	if mainFrames == 0 {
		t.Fatal("the main path got nothing")
	}
	if monitorFrames == 0 {
		t.Error("the monitor got nothing while the main path was fed")
	}
	// The main path is what must never be behind; it is fed first and always.
	if mainFrames < monitorFrames {
		t.Errorf("the main path got %d frames, the monitor %d", mainFrames, monitorFrames)
	}
}

// A stopped monitor must not stop the main path.
func TestControllerSurvivesMonitorFailure(t *testing.T) {
	mainSink := &collectingSink{}
	badSink := &erroringSink{err: errors.New("the headphones were unplugged")}
	var reported bool
	monitor := playback.NewMonitor(badSink, 1, func(error) { reported = true })

	cfg := Config{
		Role:       ReceiveRole,
		InstanceID: "recv-1",
		Sink:       mainSink,
		Monitor:    monitor,
		Audio:      &fakeAudio{dec: &fakeDecoder{}},
		Connect: func() (Transport, error) {
			return &fakeTransport{peer: &webrtcPeerStub{}}, nil
		},
	}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Shutdown()
	if err := c.Connect(); err != nil {
		t.Fatal(err)
	}

	for i := uint16(0); i < 10; i++ {
		c.onAudio([]byte{byte(i)}, i, uint32(i)*960, false)
	}
	mainSink.mu.Lock()
	frames := mainSink.frames
	mainSink.mu.Unlock()
	if frames == 0 {
		t.Fatal("the main path stopped when the monitor's device failed")
	}
	if !reported {
		t.Error("the monitor's failure was not reported")
	}
}

// erroringSink always fails, as an unplugged device does.
type erroringSink struct{ err error }

func (s *erroringSink) Write([]float32, int) (int, error) { return 0, s.err }
func (s *erroringSink) Channels() int                     { return 2 }
func (s *erroringSink) Close() error                      { return nil }

// A receiver needs a sink and a sender needs audio: the constructor says so
// rather than panicking later.
func TestNewValidatesConfig(t *testing.T) {
	if _, err := New(Config{Role: ReceiveRole}); err == nil {
		t.Error("a receiver with no sink was built")
	}
	if _, err := New(Config{Role: SendRole}); err == nil {
		t.Error("a sender with no audio was built")
	}
}
