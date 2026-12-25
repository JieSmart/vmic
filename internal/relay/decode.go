package relay

import (
	"encoding/json"
	"fmt"

	"github.com/jiesmart/vmic/internal/transport/signaling"
)

// decodeEnvelope splits a raw message into its envelope, keeping the body's
// bytes for the forwarder, which does not decode SDP at all.
func decodeEnvelope(raw []byte, env *signaling.Envelope) error {
	if err := json.Unmarshal(raw, env); err != nil {
		return fmt.Errorf("relay: the message is not JSON: %w", err)
	}
	if env.Type == "" {
		return fmt.Errorf("relay: the message has no type")
	}
	return nil
}

// unmarshalBody decodes an envelope's body.
func unmarshalBody(data json.RawMessage, out any) error {
	if len(data) == 0 {
		return fmt.Errorf("relay: the message has no body")
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("relay: the body does not fit: %w", err)
	}
	return nil
}

// epochOf reads the epoch out of a body if it has one, so the relay can drop
// stale control traffic without decoding the rest.
//
// A body without the field has no epoch and is forwarded; a body with
// "epoch": 0 does have one. Telling those apart needs the raw map rather than a
// typed struct, whose zero value cannot distinguish "absent" from "zero" - and
// epoch 1, the first session's, would otherwise look like no epoch at all.
func epochOf(data json.RawMessage) (uint64, bool) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return 0, false
	}
	raw, ok := fields["epoch"]
	if !ok {
		return 0, false
	}
	var epoch uint64
	if err := json.Unmarshal(raw, &epoch); err != nil {
		return 0, false
	}
	return epoch, true
}

// rawBody passes an envelope's body through untouched: SDP and candidates go to
// the other peer exactly as the sender wrote them.
func rawBody(data json.RawMessage) json.RawMessage { return data }
