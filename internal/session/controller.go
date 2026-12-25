package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jiesmart/vmic/internal/audio"
	"github.com/jiesmart/vmic/internal/audio/jitter"
	"github.com/jiesmart/vmic/internal/audio/playback"
	"github.com/jiesmart/vmic/internal/transport/signaling"
	"github.com/jiesmart/vmic/internal/transport/webrtc"
)

// Role is which end this session is.
type Role int

// The two roles.
const (
	SendRole Role = iota
	ReceiveRole
)

// Events is what the controller reports to its owner (the app), which turns
// them into UI state and logs.
//
// Every field is optional: a test passes the ones it asserts on, the app passes
// the ones that update the window.
type Events struct {
	// OnState hears every state change.
	OnState func(State)
	// OnPeer is called with the other end's name once known.
	OnPeer func(name string)
	// OnStats hears the network numbers, about once a second.
	OnStats func(rttMS int, lossPct float64, kbps int)
	// OnLevel hears the meter, called often: the app coalesces it.
	OnLevel func(peak, db float64)
	// OnError hears a failure worth showing.
	OnError func(msg string)
	// OnNotice hears something the user should know but that is not a failure,
	// as being replaced by a new sender.
	OnNotice func(msg string)
	// OnTakeover asks the UI to confirm a takeover, for a receiver.
	OnTakeover func(signaling.TakeoverRequest)
	// OnTakeoverEnded tells the UI to close its dialog.
	OnTakeoverEnded func()
}

// Config is what a controller needs to run.
type Config struct {
	// Role is which end.
	Role Role
	// Room and PIN authenticate the connection.
	Room, PIN string
	// DeviceName is what the other end shows.
	DeviceName string
	// InstanceID is this install's stable identity, which the revoked set keys
	// on.
	InstanceID string

	// Connect joins a transport: it returns the signaling client, already
	// joined. The mode decides which transport, and is the caller's choice.
	Connect func() (Transport, error)

	// Sink is where received audio goes: the virtual sound card.
	Sink playback.Sink
	// Monitor is the ear monitor, or nil.
	Monitor *playback.Monitor

	// Audio is the codec pair, shared with the capture side for a sender and
	// standalone for a receiver.
	Audio Audio

	// Backoff is the retry policy; nil uses the default.
	Backoff *Backoff
	// AutoReconnect is whether a dropped connection retries.
	AutoReconnect bool
	// Events is where state goes.
	Events Events
}

// Transport is a joined signaling connection plus the peer that carries media.
//
// The concrete implementation lives in internal/app, which owns the WebSocket
// and WebRTC peers; the session only needs this, so its tests can supply a
// fake.
type Transport interface {
	// Peer is the media peer: the WebRTC connection, or a stand-in.
	Peer() MediaPeer
	// SendControl sends a signaling message to the other end.
	SendControl(typ string, body any) error
	// OnControl hears signaling messages from the other end.
	OnControl(fn func(typ string, data []byte))
	// OnClosed hears the connection ending, with the reason it ended.
	OnClosed(fn func(reason ReconnectReason))
	// Close ends it.
	Close() error
}

// MediaPeer is the media side a transport exposes. It is an interface so the
// state machine can be tested without a socket: the WebRTC peer implements it,
// and a test's stub does too.
type MediaPeer interface {
	// SendAudio sends one encoded Opus packet.
	SendAudio(payload []byte) error
	// SendData sends one control message.
	SendData(b []byte) error
	// ReadStats samples the connection.
	ReadStats() (webrtc.Stats, error)
	// SetAudioHandler installs the inbound audio handler.
	SetAudioHandler(fn func(payload []byte, seq uint16, timestamp uint32, marker bool))
}

// Audio is the codec side the session drives, so the tests can substitute
// something that records instead of encoding.
type Audio interface {
	// Encoder is the sender's encoder, nil for a receiver.
	Encoder() Encoder
	// Decoder is the receiver's decoder, nil for a sender.
	Decoder() Decoder
}

// Encoder is one Opus encoder.
type Encoder interface {
	Encode(pcm []float32) ([]byte, error)
}

// Decoder is one Opus decoder.
type Decoder interface {
	Decode(packet []byte, fec bool) ([]float32, error)
	Conceal(next []byte, fec bool) ([]float32, error)
}

// Controller is one session: its state, its transport, and the audio path.
type Controller struct {
	cfg Config

	mu    sync.Mutex
	state State
	// epoch is the authority's session epoch, which every control message must
	// match.
	epoch uint64
	peer  string
	// transport is the live connection, nil when idle.
	transport Transport
	// epoch is the authority's session epoch, which every control message must
	// match.
	// closing is true once the user asked to stop or the app is shutting down,
	// which suppresses reconnection.
	closing bool
	// attempts is the backoff policy for this session.
	backoff *Backoff
	// timer is the pending reconnect, cancelled on an explicit stop.
	timer *time.Timer
	// pendingReq is the takeover request this sender is waiting on, and when it
	// gives up (the spec's 18s).
	pendingReq string
	pendingUntil time.Time
	pendingTimer *time.Timer

	// receive is the jitter buffer, made for a receiver.
	receive *jitter.Buffer
	// player and monitor are the receive side's outputs.
	player *playback.ThePlayer

	// statsDone stops the stats ticker.
	statsDone chan struct{}
}

// New builds a controller in Idle.
func New(cfg Config) (*Controller, error) {
	if cfg.Role == SendRole && cfg.Audio == nil {
		return nil, errors.New("session: a sender needs an audio pipeline")
	}
	if cfg.Role == ReceiveRole && cfg.Sink == nil {
		return nil, errors.New("session: a receiver needs a playback sink")
	}
	if cfg.Backoff == nil {
		cfg.Backoff = DefaultBackoff()
	}
	c := &Controller{
		cfg:     cfg,
		state:   Idle,
		backoff: cfg.Backoff,
	}
	if cfg.Role == ReceiveRole {
		c.receive = jitter.NewBuffer(jitter.Options{})
		c.player = playback.NewPlayer(cfg.Sink, func(err error) {
			c.emitError(err.Error())
		})
	}
	return c, nil
}

// State is the current state.
func (c *Controller) State() State {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

// Peer is the other end's name.
func (c *Controller) Peer() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.peer
}

// Jitter exposes the receiver's buffer, for the diagnostics page.
func (c *Controller) Jitter() *jitter.Buffer { return c.receive }

func (c *Controller) setState(s State) {
	c.mu.Lock()
	if c.state == s {
		c.mu.Unlock()
		return
	}
	c.state = s
	c.mu.Unlock()
	if c.cfg.Events.OnState != nil {
		c.cfg.Events.OnState(s)
	}
}

func (c *Controller) emitError(msg string) {
	if c.cfg.Events.OnError != nil {
		c.cfg.Events.OnError(msg)
	}
}

func (c *Controller) emitNotice(msg string) {
	if c.cfg.Events.OnNotice != nil {
		c.cfg.Events.OnNotice(msg)
	}
}

// Connect joins the transport and starts the session.
//
// A second call while connected is refused rather than silently replacing the
// live session: the user's Connect is not supposed to race a reconnect.
func (c *Controller) Connect() error {
	c.mu.Lock()
	switch c.state {
	case Idle:
		// The ordinary first connect.
	case Reconnecting:
		// A scheduled retry arriving here. It is the same session continuing, so
		// it must be allowed: refusing would make every reconnect a no-op and
		// leave the state machine stuck in Reconnecting forever.
	default:
		state := c.state
		c.mu.Unlock()
		return fmt.Errorf("session: already %s", state)
	}
	c.closing = false
	c.mu.Unlock()

	c.setState(Connecting)
	t, err := c.cfg.Connect()
	if err != nil {
		c.end(ReasonFromError(err), err)
		return err
	}

	c.mu.Lock()
	c.transport = t
	c.mu.Unlock()

	t.OnClosed(func(reason ReconnectReason) {
		c.end(reason, nil)
	})
	t.OnControl(func(typ string, data []byte) {
		c.handleControl(typ, data)
	})

	// The peer is a sender's source of audio and a receiver's sink; wire the
	// receive side now, and the send side when media starts.
	peer := t.Peer()
	if peer != nil {
		if c.cfg.Role == ReceiveRole {
			peer.SetAudioHandler(c.onAudio)
		}
	}
	c.backoff.Reset()
	c.setState(Connected)
	c.startStats(peer)
	return nil
}

// startStats polls the connection once a second.
func (c *Controller) startStats(peer MediaPeer) {
	if peer == nil {
		return
	}
	done := make(chan struct{})
	c.mu.Lock()
	c.statsDone = done
	c.mu.Unlock()
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				stats, err := peer.ReadStats()
				if err != nil {
					continue
				}
				if c.cfg.Events.OnStats != nil {
					c.cfg.Events.OnStats(stats.RTTMs, stats.LossPercent, stats.BitrateKbps)
				}
			}
		}
	}()
}

func (c *Controller) stopStats() {
	c.mu.Lock()
	done := c.statsDone
	c.statsDone = nil
	c.mu.Unlock()
	if done != nil {
		close(done)
	}
}

// onAudio is the receiver's inbound path: jitter, decode, play.
func (c *Controller) onAudio(payload []byte, seq uint16, ts uint32, marker bool) {
	if c.receive == nil {
		return
	}
	c.receive.Push(jitter.Packet{Seq: seq, Timestamp: ts, Marker: marker, Payload: payload})

	res, ok, trim := c.receive.PullAndTrim()
	if !ok {
		// Not primed yet, or starved: the sink gets silence so the device keeps
		// its clock.
		c.playFrame(playback.SilenceFor())
		return
	}
	frame := c.decodeResult(res)
	if trim != 0 {
		frame = playback.Trim(frame, trim)
	}
	c.playFrame(frame)
}

// decodeResult turns one pulled slot into a frame.
func (c *Controller) decodeResult(res jitter.PullResult) []float32 {
	switch {
	case res.Ready():
		if dec := c.cfg.Audio.Decoder(); dec != nil {
			frame, err := dec.Decode(res.Payload, res.FEC)
			if err == nil {
				return frame
			}
			c.emitError(err.Error())
		}
	case res.Conceal:
		if dec := c.cfg.Audio.Decoder(); dec != nil {
			frame, err := dec.Conceal(nil, false)
			if err == nil {
				return frame
			}
		}
	}
	// Silence and every failure end at silence, which is the one thing a virtual
	// microphone can always emit.
	return playback.SilenceFor()
}

// playFrame writes a frame to the virtual sound card and to the monitor.
//
// The monitor is fed from the same frame but through its own buffer, so a
// monitor problem cannot reach the main path (M7).
func (c *Controller) playFrame(frame []float32) {
	if c.player != nil {
		c.player.Write(frame)
	}
	c.mu.Lock()
	monitor := c.cfg.Monitor
	c.mu.Unlock()
	if monitor != nil {
		monitor.Write(frame)
	}
	if c.cfg.Events.OnLevel != nil {
		c.cfg.Events.OnLevel(float64(peak(frame)), dbOf(frame))
	}
}

// peak is the largest absolute sample.
func peak(pcm []float32) float32 {
	var p float32
	for _, s := range pcm {
		a := s
		if a < 0 {
			a = -a
		}
		if a > p {
			p = a
		}
	}
	return p
}

// dbOf is the frame's dBFS, clamped to the meter's range.
func dbOf(pcm []float32) float64 {
	return audio.LinearToDB(float64(peak(pcm)))
}

// SetMonitor replaces the ear monitor, or removes it with nil.
//
// It is how the UI's monitor switch reaches a running session: the monitor is a
// separate stream the controller writes each frame to, and swapping it takes
// effect on the next frame.
func (c *Controller) SetMonitor(m *playback.Monitor) {
	c.mu.Lock()
	c.cfg.Monitor = m
	c.mu.Unlock()
}

// SendAudio hands one 20ms frame to the transport, if this session sends.
func (c *Controller) SendAudio(pcm []float32) error {
	c.mu.Lock()
	t := c.transport
	state := c.state
	c.mu.Unlock()
	if state != Connected || t == nil {
		return nil
	}
	enc := c.cfg.Audio.Encoder()
	if enc == nil {
		return nil
	}
	packet, err := enc.Encode(pcm)
	if err != nil {
		return err
	}
	return t.Peer().SendAudio(packet)
}

// SendState tells the other end the control state, over the DataChannel.
func (c *Controller) SendState(muted, rnnoise, vad bool) error {
	c.mu.Lock()
	t := c.transport
	epoch := c.epoch
	c.mu.Unlock()
	if t == nil {
		return nil
	}
	raw, err := signaling.Encode(signaling.TypeState, signaling.State{
		Epoch: epoch, Muted: muted, RNNoise: rnnoise, VAD: vad,
	})
	if err != nil {
		return err
	}
	if peer := t.Peer(); peer != nil {
		return peer.SendData(raw)
	}
	return nil
}

// handleControl reacts to a signaling message from the other end.
func (c *Controller) handleControl(typ string, data []byte) {
	switch typ {
	case signaling.TypeTakeoverRequest:
		var req signaling.TakeoverRequest
		if err := json.Unmarshal(data, &req); err != nil {
			c.emitError(err.Error())
			return
		}
		c.mu.Lock()
		c.pendingReq = req.RequestID
		c.mu.Unlock()
		c.setState(PendingTakeover)
		if c.cfg.Events.OnTakeover != nil {
			c.cfg.Events.OnTakeover(req)
		}

	case signaling.TypeTakeoverBusy:
		// The authority told this sender to wait; the retry is the backoff's.
		c.end(ReasonNetwork, nil)

	case signaling.TypeTakeoverRejected:
		c.end(ReasonTakeoverRejected, nil)

	case signaling.TypeTakeoverTimeout:
		c.end(ReasonTakeoverTimeout, nil)

	case signaling.TypeKicked:
		c.end(ReasonKicked, nil)

	case signaling.TypeState:
		// The control state is shown by the other end; nothing to do here beyond
		// letting an owner observe it.
	}
}

// AnswerTakeover sends this receiver's decision.
func (c *Controller) AnswerTakeover(requestID string, approved bool) error {
	c.mu.Lock()
	t := c.transport
	epoch := c.epoch
	c.mu.Unlock()
	if t == nil {
		return errors.New("session: no connection")
	}
	err := t.SendControl(signaling.TypeTakeoverDecision, signaling.TakeoverDecision{
		RequestID: requestID, Epoch: epoch, Approved: approved,
	})
	if c.cfg.Events.OnTakeoverEnded != nil {
		c.cfg.Events.OnTakeoverEnded()
	}
	if err != nil {
		return err
	}
	// The prompt is answered; a receiver goes back to the connected state.
	c.setState(Connected)
	return nil
}

// Disconnect ends the session at the user's request.
func (c *Controller) Disconnect() error {
	c.mu.Lock()
	c.closing = true
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	c.mu.Unlock()
	return c.end(ReasonUserDisconnected, nil)
}

// Shutdown ends the session because the app is quitting, which is not a network
// failure and must not be retried.
func (c *Controller) Shutdown() {
	c.mu.Lock()
	c.closing = true
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	c.mu.Unlock()
	_ = c.end(ReasonShutdown, nil)
}

// end tears the session down and decides whether to retry.
func (c *Controller) end(reason ReconnectReason, cause error) error {
	c.stopStats()

	c.mu.Lock()
	t := c.transport
	c.transport = nil
	closing := c.closing
	prev := c.state
	if c.pendingTimer != nil {
		c.pendingTimer.Stop()
		c.pendingTimer = nil
	}
	c.mu.Unlock()

	if t != nil {
		_ = t.Close()
	}
	if c.cfg.Events.OnTakeoverEnded != nil && prev == PendingTakeover {
		c.cfg.Events.OnTakeoverEnded()
	}
	if cause != nil {
		c.emitError(cause.Error())
	}

	switch reason {
	case ReasonKicked:
		c.emitNotice("kicked")
	case ReasonTakeoverRejected:
		c.emitNotice("takeover_rejected")
	case ReasonTakeoverTimeout:
		c.emitNotice("takeover_timeout")
	}

	if closing || !ShouldReconnect(reason) || !c.cfg.AutoReconnect {
		c.backoff.Reset()
		c.setState(Idle)
		return nil
	}

	c.scheduleReconnect()
	return nil
}

// scheduleReconnect waits the backoff, then reconnects.
func (c *Controller) scheduleReconnect() {
	delay := c.backoff.Next(nil)
	c.setState(Reconnecting)
	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		c.mu.Lock()
		closing := c.closing
		c.timer = nil
		c.mu.Unlock()
		if closing {
			c.setState(Idle)
			return
		}
		// Connect's own end() schedules the next attempt when it fails.
		_ = c.Connect()
	})
	c.mu.Lock()
	if c.timer != nil {
		c.timer.Stop()
	}
	c.timer = timer
	c.mu.Unlock()
}

// ReasonFromError reads a refusal code out of a transport error, so a wrong PIN
// or a kick is not retried.
func ReasonFromError(err error) ReconnectReason {
	var refused *signaling.RefusedError
	if errors.As(err, &refused) {
		return ReasonFromCode(refused.Code)
	}
	if errors.Is(err, signaling.ErrKicked) {
		return ReasonKicked
	}
	return ReasonNetwork
}
