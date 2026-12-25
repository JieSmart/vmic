// Package jitter reassembles the receiver's Opus packets into a steady stream
// (Spec 02 §3.1).
//
// The network delivers packets out of order, late, in bursts, or not at all,
// and a sender using DTX sends nothing at all while the speaker is quiet. The
// buffer's job is to hand the decoder a packet, or a decision to conceal, on a
// fixed 20ms cadence, so the sound card never notices the network.
//
// Three problems are separate here and stay separate:
//
//   - Reordering: packets are placed by sequence number, not arrival. Holding
//     the target depth is what gives reordering room to be undone.
//   - DTX versus loss: a gap the sender chose to leave (silence) is not a loss,
//     and concealing it would invent noise out of nothing.
//   - Clock drift: two sound cards at nominally 48kHz are never exactly
//     aligned, so the depth slowly wanders; a hysteresis band trims it without
//     audible pitch artefacts.
package jitter

import "sync"

// Packet is one RTP packet's payload and the metadata the buffer needs.
type Packet struct {
	// Seq is the 16-bit RTP sequence number; it wraps at 65536.
	Seq uint16
	// Timestamp is the 32-bit RTP timestamp, in samples.
	Timestamp uint32
	// Marker is RTP's marker bit, which a sender sets on the first packet
	// after a silence (DTX) and at a talk spurt's start.
	Marker bool
	// Payload is the encoded frame. A nil payload is a received packet the
	// buffer knows about but cannot decode, which it treats as lost.
	Payload []byte
}

// PullResult is what the consumer gets for one 20ms slot.
type PullResult struct {
	// Payload is the packet to decode, or nil when nothing arrived.
	Payload []byte
	// FEC is true when Payload belongs to a *later* frame and must be decoded
	// for its FEC copy of the missing one; the packet stays buffered for its
	// own slot.
	FEC bool
	// Conceal is true when there is nothing to decode and the decoder must
	// invent the frame (Opus PLC).
	Conceal bool
	// Silence is true when the gap is the sender's silence (DTX): the consumer
	// should output silence and *not* run PLC, since replacing a deliberate
	// quiet with modelled noise is worse than the quiet.
	Silence bool
	// Seq is the sequence number the slot stands for, for statistics.
	Seq uint16
	// Gap is how many slots before this one were skipped, for statistics.
	Gap int
}

// Ready reports whether the slot carried sound to decode.
func (r PullResult) Ready() bool { return r.Payload != nil }

// Options tune the buffer. Zero values select the spec's defaults.
type Options struct {
	// TargetFrames is the depth to hold, in 20ms frames; Spec 02 §3.1 says
	// 40ms (2 frames), adapting within MinFrames..MaxFrames.
	TargetFrames int
	MinFrames    int
	MaxFrames    int
	// BandFrames is the hysteresis band around the target, in frames: the
	// depth may sit this far either side without a trim.
	BandFrames int
	// DriftHoldFrames is how many consecutive pulls the depth must stay
	// outside the band before a trim starts, which makes the trim a slow
	// correction rather than a reaction to one burst (Spec 02 §3.1, Minor 4).
	DriftHoldFrames int
}

// The spec's numbers, in 20ms frames.
const (
	DefaultTargetFrames = 2   // 40ms
	DefaultMinFrames    = 1   // 20ms
	DefaultMaxFrames    = 6   // 120ms
	DefaultBandFrames   = 1   // ±20ms, the "±15ms" dead band rounded to frames
	DefaultDriftHold    = 150 // 3 seconds of 20ms pulls

	// samplesPerFrame is one 20ms frame at 48kHz, which turns a timestamp
	// difference into a frame count.
	samplesPerFrame = 960
	// silenceGapFrames is how many missing slots at once mean the sender
	// stopped talking rather than the network dropping a burst. A single lost
	// packet is followed by one whose sequence is 1 further along, so a jump
	// of this many or more is silence.
	silenceGapFrames = 3
	// maxPending bounds memory: past MaxFrames*4 slots the buffer keeps the
	// newest packets, as a live call wants, and drops the rest.
	maxPendingFactor = 4
)

func (o Options) withDefaults() Options {
	if o.TargetFrames <= 0 {
		o.TargetFrames = DefaultTargetFrames
	}
	if o.MinFrames <= 0 {
		o.MinFrames = DefaultMinFrames
	}
	if o.MaxFrames <= 0 {
		o.MaxFrames = DefaultMaxFrames
	}
	if o.BandFrames <= 0 {
		o.BandFrames = DefaultBandFrames
	}
	if o.DriftHoldFrames <= 0 {
		o.DriftHoldFrames = DefaultDriftHold
	}
	if o.TargetFrames < o.MinFrames {
		o.TargetFrames = o.MinFrames
	}
	if o.TargetFrames > o.MaxFrames {
		o.TargetFrames = o.MaxFrames
	}
	return o
}

// Buffer reassembles packets into order and hands them out one slot at a time.
//
// Push may run on the network goroutine while Pull runs on the audio goroutine:
// the lock covers only bookkeeping, and neither side waits on the other's work.
type Buffer struct {
	opts Options

	mu sync.Mutex

	// pending holds packets by their extended sequence number, so a wrap at
	// 65536 reads as +1 rather than a jump backwards.
	pending map[uint32]*Packet
	// silent marks slots a DTX gap left empty, so they are not concealed.
	silent map[uint32]bool
	// next is the extended sequence number of the next slot to pull.
	next uint32
	// started is false until the first packet says where the stream begins.
	started bool
	// primed latches once the buffer has first reached its target depth.
	// From then on it serves every slot, even with nothing pending, because a
	// drain at the end of a stream is not a reason to stop playing: refusing
	// there would silently swallow the last frames of every call.
	primed bool

	// refExt and refRaw are the forward-most packet seen, which is the
	// reference the 16-bit sequence is extended against.
	refExt uint32
	refRaw uint16

	// lastExt and lastTimestamp are the last packet pushed, for the DTX test.
	lastExt       uint32
	lastTimestamp uint32
	haveLastTS    bool

	// target is the current depth, which drift moves inside the band.
	target int
	// outsideBand counts consecutive pulls whose depth was outside the band.
	outsideBand int
	// trim is the drift correction owed to the consumer, in samples: negative
	// drops that many samples from the next frame, positive duplicates them.
	trim int

	stats Stats
}

// Stats is what the network indicator shows and the tests check.
type Stats struct {
	Received     uint64
	Delivered    uint64
	Concealed    uint64
	SilenceSlots uint64
	Late         uint64
	Duplicates   uint64
	Reordered    uint64
	Trims        uint64
	Dropped      uint64
	// FECRecoveries counts slots recovered from a later packet's FEC.
	FECRecoveries uint64
}

// NewBuffer returns an empty buffer.
func NewBuffer(opts Options) *Buffer {
	o := opts.withDefaults()
	return &Buffer{
		opts:    o,
		pending: make(map[uint32]*Packet, o.MaxFrames*maxPendingFactor),
		silent:  make(map[uint32]bool, o.MaxFrames),
		target:  o.TargetFrames,
	}
}

// Stats returns a copy of the counters.
func (b *Buffer) Stats() Stats {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.stats
}

// Depth is how many packets are waiting, which the meter shows as latency.
func (b *Buffer) Depth() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.pending)
}

// Target is the current target depth in frames, which drift may have moved.
func (b *Buffer) Target() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.target
}

// Primed reports whether enough has arrived to start pulling.
func (b *Buffer) Primed() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.primed
}

// Reset empties the buffer for a new stream: a reconnect, or a sender that
// started over with its own sequence numbers.
func (b *Buffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pending = make(map[uint32]*Packet, b.opts.MaxFrames*maxPendingFactor)
	b.silent = make(map[uint32]bool, b.opts.MaxFrames)
	b.next, b.refExt, b.refRaw, b.lastExt = 0, 0, 0, 0
	b.started, b.primed, b.haveLastTS = false, false, false
	b.target, b.outsideBand, b.trim = b.opts.TargetFrames, 0, 0
}

// Push adds a packet. A packet whose slot is already past is counted late and
// dropped: playing it now would reorder the output.
func (b *Buffer) Push(p Packet) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.stats.Received++
	before := b.refExt
	ext, first := b.extendLocked(p.Seq)
	if first {
		b.next = ext
		b.started = true
		b.lastExt, b.lastTimestamp, b.haveLastTS = ext, p.Timestamp, true
	}

	if b.started && ext < b.next {
		b.stats.Late++
		return
	}
	if _, dup := b.pending[ext]; dup {
		b.stats.Duplicates++
		return
	}
	if ext < before && ext >= b.next {
		// Behind the forward-most packet but not yet played: it fills a hole
		// the buffer was holding open, which is exactly what reordering looks
		// like from here.
		b.stats.Reordered++
	}
	if len(b.pending) >= b.opts.MaxFrames*maxPendingFactor {
		b.stats.Dropped++
		return
	}

	// Tell the sender's silence from the network's loss, by the two signals
	// Spec 02 §3.1 names: the marker bit, and a timestamp that advanced
	// further than the sequence did. Either means the slots this packet skips
	// held silence, not lost audio.
	if b.haveLastTS && ext > b.lastExt {
		missing := ext - b.lastExt - 1
		tsDelta := p.Timestamp - b.lastTimestamp
		if missing > 0 {
			silentGap := p.Marker ||
				missing >= silenceGapFrames ||
				tsDelta > (missing+1)*samplesPerFrame
			if silentGap {
				for s := b.lastExt + 1; s < ext; s++ {
					b.silent[s] = true
				}
			}
		}
		// A marker also opens the stream after a silence, which is worth
		// recording even with no gap.
		b.lastExt, b.lastTimestamp = ext, p.Timestamp
	}

	pkt := p
	b.pending[ext] = &pkt
}

// extendLocked maps a 16-bit sequence onto the running 32-bit space, moving the
// forward-most reference only when this packet is ahead of it, so a delayed
// packet still maps to its own slot behind.
func (b *Buffer) extendLocked(seq uint16) (ext uint32, first bool) {
	if !b.started {
		b.refExt, b.refRaw = 0, seq
		return 0, true
	}
	delta := int32(int16(seq - b.refRaw))
	ext = uint32(int32(b.refExt) + delta)
	if ext > b.refExt {
		b.refExt, b.refRaw = ext, seq
	}
	return ext, false
}

// Pull hands out the next slot.
//
// ok is false while the buffer is still filling to its target; the caller
// should output silence for that slot without running PLC, since nothing has
// been lost yet, there is simply nothing to start with.
func (b *Buffer) Pull() (res PullResult, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if !b.started {
		return PullResult{Silence: true}, false
	}
	if !b.primed {
		// Fill to the target before the first slot plays: that depth is the
		// latency the buffer exists to provide.
		if len(b.pending) < b.target {
			return PullResult{Silence: true}, false
		}
		b.primed = true
	}
	if len(b.pending) == 0 && len(b.silent) == 0 {
		// Starved: the sender fell silent and sent nothing, or the network
		// stopped. Output silence and do not invent a frame.
		return PullResult{Silence: true}, false
	}

	seq := b.next
	b.next++

	if pkt, found := b.pending[seq]; found {
		delete(b.pending, seq)
		b.stats.Delivered++
		// A packet may carry no decodable payload; treat it as a loss rather
		// than handing the decoder an empty buffer with FEC false.
		if pkt.Payload == nil {
			b.stats.Concealed++
			return PullResult{Conceal: true, Seq: pkt.Seq}, true
		}
		return PullResult{Payload: pkt.Payload, Seq: pkt.Seq}, true
	}

	// The sender's silence: output silence, and leave the decoder alone.
	if b.silent[seq] {
		delete(b.silent, seq)
		b.stats.SilenceSlots++
		return PullResult{Silence: true}, true
	}

	// A real hole. If the next slot's packet is already here, its FEC copy can
	// reconstruct this frame; hand that packet over with FEC set and keep it
	// buffered for its own slot.
	if next, found := b.pending[seq+1]; found && next.Payload != nil {
		b.stats.Concealed++
		b.stats.FECRecoveries++
		return PullResult{Payload: next.Payload, FEC: true}, true
	}

	b.stats.Concealed++
	return PullResult{Conceal: true}, true
}

// observeDepth updates the drift state after a pull and decides whether to
// trim. It is called by Pull's callers through the depth it sees.
func (b *Buffer) observeDepth() {
	depth := len(b.pending)
	lo := b.target - b.opts.BandFrames
	hi := b.target + b.opts.BandFrames
	if depth >= lo && depth <= hi {
		b.outsideBand = 0
		return
	}
	b.outsideBand++
	if b.outsideBand < b.opts.DriftHoldFrames {
		return
	}
	// Held outside the band long enough: move the target one frame towards
	// where the depth is, within the spec's range, and owe a sample trim.
	if depth < lo && b.target > b.opts.MinFrames {
		b.target--
	} else if depth > hi && b.target < b.opts.MaxFrames {
		b.target++
	}
	b.outsideBand = 0
	// Speed the consumer up when the buffer is too full, slow it down when it
	// is too empty: one sample either way this frame.
	if depth > hi {
		b.trim = -1
	} else if depth < lo {
		b.trim = 1
	}
	if b.trim != 0 {
		b.stats.Trims++
	}
}

// PullAndTrim is Pull plus the drift bookkeeping, so a consumer that wants the
// correction needs one call: pull, then note the depth and return whatever trim
// is owed, in samples. Negative means drop that many samples from the frame,
// positive that it should duplicate them.
//
// One sample per 20ms frame is a 0.1% speed change, which is inaudible, and the
// hysteresis band means it only runs when the depth has been off for seconds
// (Spec 02 §3.1, Minor 4).
func (b *Buffer) PullAndTrim() (res PullResult, ok bool, trim int) {
	res, ok = b.Pull()
	if !ok {
		return res, false, 0
	}
	b.mu.Lock()
	b.observeDepth()
	trim = b.trim
	b.trim = 0
	b.mu.Unlock()
	return res, true, trim
}
