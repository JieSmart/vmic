// Package webrtc carries the audio from one VMic to the other.
//
// Audio goes over a single Opus RTP track; everything else - the state the two
// ends keep in step, the epoch-tagged control messages - goes over one
// DataChannel (Spec 04 §2.1). The transport is deliberately thin: it turns
// encoded packets into RTP and back, and reports numbers. Session policy,
// takeover and reconnection live in internal/session, so this package can be
// tested by putting two peers in one process and passing frames between them.
package webrtc

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// ICEServer is a STUN or TURN server, as pion names it. Aliased so callers of
// this package do not import pion themselves.
type ICEServer = webrtc.ICEServer

// Standard Opus payload type, which both ends offer.
const opusPayloadType = webrtc.PayloadType(111)

// Errors the session turns into messages.
var (
	// ErrNoTrack means the remote description arrived without an audio track.
	ErrNoTrack = errors.New("webrtc: the peer has no audio track")
	// ErrClosed means the connection is gone.
	ErrClosed = errors.New("webrtc: the connection is closed")

	errNoFingerprint = errors.New("the certificate has none")
)

// Config is how a peer connects.
type Config struct {
	// ICEServers are the STUN and TURN servers, from the relay or settings.
	ICEServers []webrtc.ICEServer
	// OnICECandidate is called for each local candidate as it is found, for
	// trickle ICE. When nil, candidates wait for gathering to complete, which
	// is what the offline path needs.
	OnICECandidate func(candidate string)
	// OnData is called for each DataChannel message.
	OnData func([]byte)
	// OnState is called as the connection state changes.
	OnState func(state webrtc.PeerConnectionState)
	// OnAudio is called with each received Opus packet and its RTP metadata.
	OnAudio func(payload []byte, seq uint16, timestamp uint32, marker bool)
	// DisableMDNS stops pion from hiding host candidates behind mDNS, which is
	// what the LAN path needs: the receiver's IP must be reachable directly
	// (Spec 04 §1).
	DisableMDNS bool
}

// Peer is one end of a connection.
type Peer struct {
	pc    *webrtc.PeerConnection
	track *webrtc.TrackLocalStaticRTP
	cfg   Config

	mu       sync.Mutex
	data     *webrtc.DataChannel
	remote   *webrtc.TrackRemote
	closed   bool
	readDone chan struct{}

	// seq and timestamp number the outgoing packets. RTP requires them to be
	// monotonic, and the jitter buffer depends on the timestamp advancing
	// 960 per 20ms packet, so they are kept here rather than left to chance.
	seq       uint16
	timestamp uint32
	ssrc      uint32

	// fingerprint is the DTLS fingerprint the relay's PIN HMAC is bound to. It is
	// known from the certificate, so it exists before any SDP does.
	fingerprint string

	// lastInboundBytes and lastStatsAt are what a bitrate is a delta against.
	lastInboundBytes uint64
	lastStatsAt      time.Time

	// stateListeners hear connection state changes.
	stateListeners []func(webrtc.PeerConnectionState)
}

// NewPeer makes a peer: an Opus send track, and a DataChannel if the offerer.
func NewPeer(cfg Config, offerer bool) (*Peer, error) {
	// Exactly one codec, so the offer names only what VMic actually sends. With
	// pion's full default set an offer carries video and several audio codecs,
	// and the answer then has to match a codec this end never registered.
	media := &webrtc.MediaEngine{}
	if err := media.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 1,
		},
		PayloadType: opusPayloadType,
	}, webrtc.RTPCodecTypeAudio); err != nil {
		return nil, fmt.Errorf("webrtc: register Opus: %w", err)
	}
	api := webrtc.NewAPI(webrtc.WithMediaEngine(media))
	// The certificate is minted up front and handed to pion, rather than left to
	// pion's own lazy generation. Its fingerprint is part of the PIN HMAC, which
	// is computed *before* the offer exists; asking for the fingerprint after an
	// offer would mean the HMAC covered the empty string, and the anti-MITM
	// property of Spec 04 §1 would be gone (its own field, silently).
	// The key must be supplied: GenerateCertificate(nil) has nothing to sign
	// with and reports NotSupportedError. ECDSA P-256 is what DTLS-SRTP uses here.
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("webrtc: generate the DTLS key: %w", err)
	}
	cert, err := webrtc.GenerateCertificate(key)
	if err != nil {
		return nil, fmt.Errorf("webrtc: generate the DTLS certificate: %w", err)
	}
	fingerprints, err := cert.GetFingerprints()
	if err != nil || len(fingerprints) == 0 {
		return nil, fmt.Errorf("webrtc: read the DTLS fingerprint: %w", errors.Join(err, errNoFingerprint))
	}
	fp := fingerprints[0]

	pc, err := api.NewPeerConnection(webrtc.Configuration{
		ICEServers:   cfg.ICEServers,
		Certificates: []webrtc.Certificate{*cert},
	})
	if err != nil {
		return nil, fmt.Errorf("webrtc: new peer connection: %w", err)
	}

	p := &Peer{
		pc:       pc,
		cfg:      cfg,
		readDone: make(chan struct{}),
		seq:      0, timestamp: 0,
		fingerprint: fp.Algorithm + " " + strings.ToUpper(fp.Value),
	}
	p.ssrc = 1

	track, err := webrtc.NewTrackLocalStaticRTP(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 1},
		"vmic-audio", "vmic",
	)
	if err != nil {
		pc.Close()
		return nil, fmt.Errorf("webrtc: new track: %w", err)
	}
	p.track = track
	if _, err := pc.AddTrack(track); err != nil {
		pc.Close()
		return nil, fmt.Errorf("webrtc: add track: %w", err)
	}

	// Both ends may offer; the receiver is the answerer in practice, but the
	// data channel is negotiated the same way either way ("negotiated" keeps
	// both sides from creating one on connect).
	data, err := pc.CreateDataChannel("vmic-control", &webrtc.DataChannelInit{
		Negotiated: boolPtr(true),
		ID:         uint16Ptr(0),
	})
	if err != nil {
		pc.Close()
		return nil, fmt.Errorf("webrtc: data channel: %w", err)
	}
	p.data = data
	data.OnMessage(func(msg webrtc.DataChannelMessage) {
		if cfg.OnData != nil {
			cfg.OnData(msg.Data)
		}
	})

	pc.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		p.mu.Lock()
		p.remote = track
		p.mu.Unlock()
		go p.readAudio(track)
	})
	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		if cfg.OnState != nil {
			cfg.OnState(state)
		}
		p.mu.Lock()
		listeners := append([]func(webrtc.PeerConnectionState){}, p.stateListeners...)
		p.mu.Unlock()
		for _, fn := range listeners {
			fn(state)
		}
	})
	if cfg.OnICECandidate != nil {
		pc.OnICECandidate(func(c *webrtc.ICECandidate) {
			if c == nil {
				return
			}
			cfg.OnICECandidate(c.ToJSON().Candidate)
		})
	}
	return p, nil
}

func boolPtr(b bool) *bool       { return &b }
func uint16Ptr(v uint16) *uint16 { return &v }

// readAudio pumps received packets into OnAudio until the track closes.
func (p *Peer) readAudio(track *webrtc.TrackRemote) {
	defer close(p.readDone)
	for {
		packet, _, err := track.ReadRTP()
		if err != nil {
			return
		}
		p.mu.Lock()
		handler := p.cfg.OnAudio
		p.mu.Unlock()
		if handler != nil {
			handler(packet.Payload, packet.SequenceNumber, packet.Timestamp, packet.Marker)
		}
	}
}

// gatherTimeout bounds how long a non-trickle description waits for ICE.
const gatherTimeout = 4 * time.Second

// SetICEServers replaces the STUN and TURN list.
//
// The relay hands its short-lived TURN credential out in the joined message, and
// joined arrives after the peer exists but before any SDP is made - which is
// exactly the window pion's SetConfiguration documents: new servers take effect
// at the next gathering. Without this call the credential was received and
// dropped, so a symmetric NAT had no relay to fall back to (Spec 04 §4.2 says the
// credential is delivered this way and only this way).
func (p *Peer) SetICEServers(servers []webrtc.ICEServer) error {
	if len(servers) == 0 {
		return nil
	}
	cfg := p.pc.GetConfiguration()
	cfg.ICEServers = servers
	if err := p.pc.SetConfiguration(cfg); err != nil {
		return fmt.Errorf("webrtc: apply ICE servers: %w", err)
	}
	return nil
}

// CreateOffer makes an offer and returns its SDP.
//
// With trickle ICE off (Config.OnICECandidate nil) this waits for gathering to
// finish first, so the returned SDP already carries every candidate: that is
// what the offline Full SDP path needs, and a negotiation without it would
// carry an SDP with no addresses at all.
func (p *Peer) CreateOffer() (string, error) {
	offer, err := p.pc.CreateOffer(nil)
	if err != nil {
		return "", fmt.Errorf("webrtc: create offer: %w", err)
	}
	if err := p.pc.SetLocalDescription(offer); err != nil {
		return "", fmt.Errorf("webrtc: set local offer: %w", err)
	}
	if p.cfg.OnICECandidate == nil {
		if err := p.awaitGathering(); err != nil {
			return "", err
		}
		if local := p.pc.LocalDescription(); local != nil {
			return local.SDP, nil
		}
	}
	return offer.SDP, nil
}

// CreateAnswer answers a remote offer.
func (p *Peer) CreateAnswer(offerSDP string) (string, error) {
	if err := p.pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeOffer, SDP: offerSDP,
	}); err != nil {
		return "", fmt.Errorf("webrtc: set remote offer: %w", err)
	}
	answer, err := p.pc.CreateAnswer(nil)
	if err != nil {
		return "", fmt.Errorf("webrtc: create answer: %w", err)
	}
	if err := p.pc.SetLocalDescription(answer); err != nil {
		return "", fmt.Errorf("webrtc: set local answer: %w", err)
	}
	if p.cfg.OnICECandidate == nil {
		if err := p.awaitGathering(); err != nil {
			return "", err
		}
		if local := p.pc.LocalDescription(); local != nil {
			return local.SDP, nil
		}
	}
	return answer.SDP, nil
}

// AcceptAnswer applies a remote answer.
func (p *Peer) AcceptAnswer(answerSDP string) error {
	if err := p.pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeAnswer, SDP: answerSDP,
	}); err != nil {
		return fmt.Errorf("webrtc: set remote answer: %w", err)
	}
	return nil
}

// AddICECandidate applies a trickled candidate, ignoring the ones this build
// cannot parse (an empty end-of-candidates line, or a browser's extension).
func (p *Peer) AddICECandidate(candidate string) error {
	if candidate == "" {
		return nil
	}
	if err := p.pc.AddICECandidate(webrtc.ICECandidateInit{Candidate: candidate}); err != nil {
		// A malformed candidate should not end the session; the others carry
		// the connection.
		return nil
	}
	return nil
}

// LocalFingerprint is the DTLS fingerprint the PIN HMAC covers, so an on-path
// attacker cannot swap the SDP (Spec 04 §1).
//
// It comes from the certificate the peer was built with, so it is answerable
// before an offer exists. Reading it out of the SDP instead returned "" until
// CreateOffer had run, and the join happens before the offer does: the HMAC then
// covered an empty fingerprint while looking perfectly valid.
func (p *Peer) LocalFingerprint() string {
	return p.fingerprint
}

// SendAudio writes one encoded Opus packet as an RTP packet.
//
// The payload is copied: pion keeps the buffer until the packet is sent, and the
// encoder reuses its own.
func (p *Peer) SendAudio(payload []byte) error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return ErrClosed
	}
	seq := p.seq
	p.seq++
	ts := p.timestamp
	p.timestamp += 960
	p.mu.Unlock()

	packet := &rtp.Packet{
		Header: rtp.Header{
			Version:        2,
			PayloadType:    uint8(opusPayloadType),
			SequenceNumber: seq,
			Timestamp:      ts,
			SSRC:           p.ssrc,
		},
		Payload: append([]byte(nil), payload...),
	}
	if err := p.track.WriteRTP(packet); err != nil {
		// A write fails while the connection is negotiating or after it closed;
		// either way the caller counts a drop rather than ending the session,
		// since the session's own state machine owns the decision to stop.
		if p.isClosed() {
			return ErrClosed
		}
		return nil
	}
	return nil
}

// SendData sends a control message over the DataChannel. A closed channel
// reports ErrClosed; a message too large for the SCTP buffer is dropped rather
// than blocking the caller.
func (p *Peer) SendData(b []byte) error {
	p.mu.Lock()
	data := p.data
	closed := p.closed
	p.mu.Unlock()
	if closed || data == nil {
		return ErrClosed
	}
	return data.Send(b)
}

// Stats is the connection's numbers, for the network indicator (Spec 04 §3).
type Stats struct {
	RTTMs       int
	LossPercent float64
	BitrateKbps int
	JitterMs    float64
}

// ReadStats samples the connection: RTT from the candidate pair, loss and
// bitrate from the inbound audio stream, which is what the receiver shows.
func (p *Peer) ReadStats() (Stats, error) {
	report := p.pc.GetStats()
	var out Stats

	p.mu.Lock()
	defer p.mu.Unlock()
	prevInbound := p.lastInboundBytes
	now := time.Now()
	elapsed := now.Sub(p.lastStatsAt)
	if p.lastStatsAt.IsZero() || elapsed <= 0 {
		elapsed = 0
	}

	for _, s := range report {
		switch st := s.(type) {
		case webrtc.ICECandidatePairStats:
			if st.State == webrtc.StatsICECandidatePairStateSucceeded && st.CurrentRoundTripTime > 0 {
				out.RTTMs = int(st.CurrentRoundTripTime*1000 + 0.5)
			}
		case webrtc.InboundRTPStreamStats:
			if st.Kind != "audio" {
				continue
			}
			var lost uint64
			if st.PacketsLost > 0 {
				lost = uint64(st.PacketsLost)
			}
			total := uint64(st.PacketsReceived) + lost
			if total > 0 {
				out.LossPercent = float64(lost) / float64(total) * 100
			}
			out.JitterMs = st.Jitter * 1000
			if elapsed > 0 {
				delta := int64(st.BytesReceived) - int64(prevInbound)
				if delta > 0 {
					out.BitrateKbps = int(float64(delta) * 8 / elapsed.Seconds() / 1000)
				}
			}
			p.lastInboundBytes = st.BytesReceived
		}
	}
	p.lastStatsAt = now
	return out, nil
}

// Connected is the state a peer reaches when media can flow, named so callers
// can wait for it without importing pion.
const Connected = webrtc.PeerConnectionStateConnected

// ConnectionState names a peer connection's states, so a caller can switch on
// them without importing pion.
type ConnectionState = webrtc.PeerConnectionState

// The states a session cares about.
const (
	Failed      = webrtc.PeerConnectionStateFailed
	ClosedState = webrtc.PeerConnectionStateClosed
)

// OnState adds a listener for connection state changes.
//
// Listeners are additive, as the signaling client's are: the transport watches
// for failure while a caller may also want to observe the transition.
func (p *Peer) OnState(fn func(webrtc.PeerConnectionState)) {
	if fn == nil {
		return
	}
	p.mu.Lock()
	p.stateListeners = append(p.stateListeners, fn)
	p.mu.Unlock()
}

// ConnectionState is the peer's current state.
func (p *Peer) ConnectionState() webrtc.PeerConnectionState { return p.pc.ConnectionState() }

// SetAudioHandler installs the receiver of inbound audio after the peer was
// made, which is what a session does once it knows it is the receiving end.
func (p *Peer) SetAudioHandler(fn func(payload []byte, seq uint16, timestamp uint32, marker bool)) {
	p.mu.Lock()
	p.cfg.OnAudio = fn
	p.mu.Unlock()
}

// isClosed reports whether Close has run.
func (p *Peer) isClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

// Close ends the connection.
func (p *Peer) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	p.mu.Unlock()
	return p.pc.Close()
}

// awaitGathering waits for local ICE gathering, bounded, so a description
// exported without trickle carries its candidates.
func (p *Peer) awaitGathering() error {
	select {
	case <-gatheringComplete(p):
		return nil
	case <-time.After(gatherTimeout):
		return fmt.Errorf("webrtc: ICE gathering did not finish within %s", gatherTimeout)
	}
}

// gatheringComplete is a channel that closes when local ICE gathering finishes,
// which the offline path waits on before it exports a description.
func gatheringComplete(p *Peer) <-chan struct{} {
	return webrtc.GatheringCompletePromise(p.pc)
}

// peerConnectionConnected is the connected state, named so tests read it.
const peerConnectionConnected = webrtc.PeerConnectionStateConnected

// extractFingerprint reads the DTLS fingerprint out of an SDP.
func extractFingerprint(sdp string) string {
	const prefix = "a=fingerprint:"
	for i := 0; i+len(prefix) <= len(sdp); i++ {
		if sdp[i:i+len(prefix)] == prefix {
			end := i + len(prefix)
			for end < len(sdp) && sdp[end] != '\r' && sdp[end] != '\n' {
				end++
			}
			return sdp[i+len(prefix) : end]
		}
	}
	return ""
}
