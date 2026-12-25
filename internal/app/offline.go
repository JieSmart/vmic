package app

import (
	"fmt"
	"log"

	"github.com/jiesmart/vmic/internal/audio/dsp"
	"github.com/jiesmart/vmic/internal/session"
	"github.com/jiesmart/vmic/internal/transport/signaling"
	"github.com/jiesmart/vmic/internal/transport/webrtc"
)

// The offline path (Spec 04 §1.4): no server, no discovery, two people pasting
// text at each other. The sender's code carries its full SDP, the receiver's
// carries the answer, and the result is an ordinary WebRTC connection with the
// same DTLS-SRTP encryption as every other path.
//
// What makes this work is that ICE gathering is finished before the description
// is exported: webrtc.Peer.CreateOffer waits for it when trickle ICE is off,
// which is why the code carries candidates at all.

// createOfferCode makes the sender's offline code.
func (e *Engine) createOfferCode() (string, error) {
	peer, err := webrtc.NewPeer(webrtc.Config{ICEServers: nil}, true)
	if err != nil {
		return "", err
	}
	e.mu.Lock()
	e.offlinePeer = peer
	e.mu.Unlock()

	offer, err := peer.CreateOffer()
	if err != nil {
		_ = peer.Close()
		return "", err
	}
	return signaling.EncodeOffline(signaling.OfflineCode{
		SDP:        offer,
		DeviceName: e.deviceName(),
		Role:       signaling.RoleSender,
	})
}

// acceptOfferCode reads the sender's code and returns the answer code.
func (e *Engine) acceptOfferCode(code string) (string, error) {
	offer, err := signaling.DecodeOffline(code)
	if err != nil {
		return "", err
	}
	peer, err := webrtc.NewPeer(webrtc.Config{ICEServers: nil}, false)
	if err != nil {
		return "", err
	}
	e.mu.Lock()
	e.offlinePeer = peer
	e.mu.Unlock()

	answer, err := peer.CreateAnswer(offer.SDP)
	if err != nil {
		_ = peer.Close()
		return "", err
	}
	return signaling.EncodeOffline(signaling.OfflineCode{
		SDP:        answer,
		DeviceName: e.deviceName(),
		Role:       signaling.RoleReceiver,
	})
}

// FinishOffline applies the receiver's answer code on the sender's peer, and
// starts the session that drives it.
//
// The offline path has no signaling channel, so the SDP is carried by hand and
// the session is created here, on the peer the code was negotiated on. That keeps
// the offline connection an ordinary session in every other respect: the same
// controller, the same audio path, the same statistics.
func (e *Engine) FinishOffline(answerCode string) error {
	answer, err := signaling.DecodeOffline(answerCode)
	if err != nil {
		return err
	}
	e.mu.Lock()
	peer := e.offlinePeer
	e.mu.Unlock()
	if peer == nil {
		return fmt.Errorf("vmic: no offline connection is waiting for an answer")
	}
	if err := peer.AcceptAnswer(answer.SDP); err != nil {
		return err
	}
	log.Printf("vmic: offline connection answered by %q", answer.DeviceName)

	cfg := e.store.Snapshot()
	enc, err := dsp.NewEncoder(dsp.EncoderOptions{
		BitrateBPS: cfg.Sender.OpusBitrateBPS, FEC: true, DTX: cfg.Sender.OpusDTX,
	})
	if err != nil {
		return err
	}
	ctrl, err := session.New(session.Config{
		Role:       session.SendRole,
		InstanceID: cfg.ClientInstanceID,
		DeviceName: e.deviceName(),
		Audio:      &senderAudio{enc: enc},
		Events:     e.sendEvents(),
		// The connection is already made: connecting again returns the peer.
		Connect: func() (session.Transport, error) {
			return &transport{role: session.SendRole, peer: peer}, nil
		},
	})
	if err != nil {
		enc.Close()
		return err
	}
	if err := ctrl.Connect(); err != nil {
		enc.Close()
		return err
	}
	e.mu.Lock()
	e.offlineCtrl = ctrl
	e.mu.Unlock()
	return nil
}
