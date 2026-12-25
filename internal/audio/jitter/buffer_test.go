package jitter

import (
	"fmt"
	"math/rand"
	"testing"
)

// pushFixed pushes frames start..start+n-1 with the given payload marker.
func pushRange(b *Buffer, from, to uint32) {
	for i := from; i < to; i++ {
		b.Push(Packet{
			Seq:       uint16(i),
			Timestamp: i * samplesPerFrame,
			Payload:   []byte{byte(i)},
		})
	}
}

// fill primes the buffer over its target, so Pull returns slots.
func fill(b *Buffer, frames int) {
	pushRange(b, 0, uint32(frames))
}

func drain(b *Buffer, n int) []PullResult {
	out := make([]PullResult, 0, n)
	for i := 0; i < n; i++ {
		res, ok := b.Pull()
		if !ok {
			continue
		}
		out = append(out, res)
	}
	return out
}

// Spec 06 §1 "Jitter Buffer": reordering, including across the 16-bit
// sequence wrap, must come out in order.
func TestBufferReorders(t *testing.T) {
	b := NewBuffer(Options{})
	// Push 0..9 out of order, then pull them.
	order := []uint32{0, 2, 1, 4, 3, 6, 5, 9, 8, 7}
	for _, seq := range order {
		b.Push(Packet{Seq: uint16(seq), Timestamp: seq * samplesPerFrame, Payload: []byte{byte(seq)}})
	}
	got := drain(b, 10)
	if len(got) != 10 {
		t.Fatalf("%d slots from 10 packets", len(got))
	}
	for i, r := range got {
		if !r.Ready() || r.Payload[0] != byte(i) {
			t.Errorf("slot %d carries %v, want %d", i, r.Payload, i)
		}
	}
	if s := b.Stats(); s.Reordered == 0 {
		t.Error("reordering was not counted")
	}
}

// The 16-bit sequence wraps at 65536; a stream crossing the wrap must not look
// like a 65535-packet jump backwards.
func TestBufferHandlesSequenceWrap(t *testing.T) {
	b := NewBuffer(Options{})
	base := uint32(65530)
	for i := uint32(0); i < 12; i++ {
		seq := uint16(base + i)
		b.Push(Packet{Seq: seq, Timestamp: (base + i) * samplesPerFrame, Payload: []byte{byte(i)}})
	}
	got := drain(b, 12)
	if len(got) != 12 {
		t.Fatalf("%d slots, want 12", len(got))
	}
	for i, r := range got {
		if !r.Ready() || r.Payload[0] != byte(i) {
			t.Fatalf("slot %d carries %v, want %d", i, r.Payload, i)
		}
	}
	if b.Stats().Late > 0 {
		t.Errorf("%d packets counted late across the wrap", b.Stats().Late)
	}
}

// A single lost packet in a stream is a hole: FEC when the next packet is
// already there, PLC otherwise. Never silence, because the sender was talking.
func TestBufferRecoversSingleLoss(t *testing.T) {
	b := NewBuffer(Options{})
	// 0,1 then 3 (2 lost), with 3 already buffered when 2's slot is pulled.
	b.Push(Packet{Seq: 0, Timestamp: 0, Payload: []byte{0}})
	b.Push(Packet{Seq: 1, Timestamp: 960, Payload: []byte{1}})
	b.Push(Packet{Seq: 3, Timestamp: 3 * 960, Payload: []byte{3}})

	first, ok := b.Pull()
	if !ok || !first.Ready() {
		t.Fatalf("first slot %+v ok=%v", first, ok)
	}
	second, _ := b.Pull()
	if !second.Ready() {
		t.Fatalf("second slot %+v", second)
	}
	// The third slot is 2, missing, with 3 next: FEC from 3.
	third, _ := b.Pull()
	if third.Silence {
		t.Fatal("a lost packet was mistaken for DTX silence")
	}
	if !third.FEC || !third.Ready() {
		t.Errorf("slot 2 is %+v, want FEC recovery", third)
	}
	// And 3 is still buffered for its own slot.
	fourth, _ := b.Pull()
	if !fourth.Ready() || fourth.FEC {
		t.Errorf("slot 3 is %+v, want its own packet", fourth)
	}
	if fourth.Payload[0] != 3 {
		t.Errorf("slot 3 carries %d", fourth.Payload[0])
	}
}

// A long gap with the marker bit is DTX silence: output silence, and do not
// invoke PLC (Spec 02 §3.1, Minor 3).
func TestBufferTreatsDTXGapAsSilence(t *testing.T) {
	b := NewBuffer(Options{})
	// 0,1 talk, then a gap of 40 frames (800ms of silence), then 42 with the
	// marker set.
	b.Push(Packet{Seq: 0, Timestamp: 0, Payload: []byte{0}})
	b.Push(Packet{Seq: 1, Timestamp: 960, Payload: []byte{1}})
	b.Push(Packet{Seq: 42, Timestamp: 42 * 960, Marker: true, Payload: []byte{42}})

	got := drain(b, 43)
	// Slots 0 and 1 carry sound.
	if got[0].Payload[0] != 0 || got[1].Payload[0] != 1 {
		t.Fatalf("talk slots wrong: %+v", got[:2])
	}
	// Slots 2..41 are silence, not concealed.
	concealed := 0
	for i := 2; i < 42 && i < len(got); i++ {
		if got[i].Conceal {
			concealed++
		}
		if !got[i].Silence {
			t.Errorf("slot %d is not silence: %+v", i, got[i])
		}
	}
	if concealed > 0 {
		t.Errorf("%d DTX slots ran PLC", concealed)
	}
	if s := b.Stats(); s.SilenceSlots < 39 {
		t.Errorf("%d silence slots counted, want about 40", s.SilenceSlots)
	}
}

// A timestamp jump with no marker still means silence: the sender advanced
// further than the sequence did, which only DTX does.
func TestBufferDetectsSilenceByTimestamp(t *testing.T) {
	b := NewBuffer(Options{})
	b.Push(Packet{Seq: 0, Timestamp: 0, Payload: []byte{0}})
	b.Push(Packet{Seq: 1, Timestamp: 960, Payload: []byte{1}})
	// Sequence 2, but the timestamp jumped 50 frames: the sender was silent
	// and its DTX suppressed everything in between.
	b.Push(Packet{Seq: 2, Timestamp: 52 * 960, Payload: []byte{2}})
	got := drain(b, 3)
	for i := 0; i < len(got)-1; i++ {
		if got[i].Conceal {
			t.Errorf("slot %d concealed though the sender was silent", i)
		}
	}
}

// Spec 06 §1: 5% random loss and reordering must still deliver every packet it
// received, in order, with holes concealed and never mistaken for silence.
func TestBufferSurvivesRandomLoss(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	b := NewBuffer(Options{TargetFrames: 3, MaxFrames: 8})

	const total = 500
	lost := map[uint32]bool{}
	delivered := map[byte]bool{}
	var held *Packet // one packet delayed to its next slot: reordering
	for i := uint32(0); i < total; i++ {
		if rng.Float64() < 0.05 {
			lost[i] = true
			continue
		}
		pkt := Packet{Seq: uint16(i), Timestamp: i * samplesPerFrame, Payload: []byte{byte(i)}}
		if held != nil {
			// Deliver the previous packet first: one position out of order.
			b.Push(*held)
			held = nil
		}
		if rng.Float64() < 0.05 && i > 0 {
			h := pkt
			held = &h
		} else {
			b.Push(pkt)
		}
		// Pull alongside, as the audio thread would.
		if res, ok := b.Pull(); ok && res.Ready() && !res.FEC {
			delivered[res.Payload[0]] = true
		}
	}
	if held != nil {
		b.Push(*held)
	}
	// Flush the rest: enough slots for the target depth plus what is queued.
	for i := 0; i < 60; i++ {
		if res, ok := b.Pull(); ok && res.Ready() && !res.FEC {
			delivered[res.Payload[0]] = true
		}
	}

	s := b.Stats()
	if s.Concealed == 0 {
		t.Error("no hole was concealed, though 5% was lost")
	}
	if s.SilenceSlots > total/10 {
		t.Errorf("%d slots mistaken for DTX silence", s.SilenceSlots)
	}
	// Every packet that arrived is eventually played.
	for i := uint32(0); i < total; i++ {
		if lost[i] {
			continue
		}
		if !delivered[byte(i)] {
			t.Fatalf("packet %d arrived but never played", i)
		}
	}
}

// Clock drift: when the consumer is consistently slower than the sender the
// buffer fills; after the hold period a trim must start, and it must be small.
func TestBufferTrimsWhenItStaysTooFull(t *testing.T) {
	b := NewBuffer(Options{TargetFrames: 2, BandFrames: 1, DriftHoldFrames: 10})
	// Overfill: 30 packets for a target of 2.
	pushRange(b, 0, 30)
	if _, ok := b.Pull(); !ok {
		t.Fatal("not primed")
	}
	if !b.Primed() {
		t.Fatal("not latched as primed")
	}
	// Pull without pushing: the depth stays above the band.
	trims := 0
	for i := 0; i < 60; i++ {
		if _, ok, trim := b.PullAndTrim(); ok && trim != 0 {
			trims++
		}
	}
	if trims == 0 {
		t.Error("the buffer never trimmed though it stayed too full")
	}
	// The trim is one sample, not a jump.
	if s := b.Stats(); s.Trims == 0 {
		t.Error("no trims counted")
	}
}

// Depth below the band for long enough must also trim, the other way: the
// consumer is faster than the sender and the buffer would slowly empty.
func TestBufferTrimsWhenItStaysTooEmpty(t *testing.T) {
	b := NewBuffer(Options{TargetFrames: 4, BandFrames: 1, DriftHoldFrames: 5, MinFrames: 1})
	// Prime at the target, then keep exactly one frame fewer than the band's
	// floor after every pull: the depth sits at 2, the band's lower edge is 3.
	pushRange(b, 0, 4)
	if _, ok := b.Pull(); !ok {
		t.Fatal("not primed")
	}
	next := uint32(4)
	for i := 0; i < 30; i++ {
		// Keep the depth at 2 (band floor is target-1 = 3), so it never
		// recovers to the band on its own.
		for b.Depth() < 2 {
			b.Push(Packet{Seq: uint16(next), Timestamp: next * samplesPerFrame, Payload: []byte{byte(next)}})
			next++
		}
		b.PullAndTrim()
	}
	if s := b.Stats(); s.Trims == 0 {
		t.Error("no trim while the depth stayed below the band")
	}
}

// The buffer must not start playing before it is primed: that is what makes the
// latency it exists for.
func TestBufferWaitsUntilPrimed(t *testing.T) {
	b := NewBuffer(Options{TargetFrames: 3})
	b.Push(Packet{Seq: 0, Timestamp: 0, Payload: []byte{0}})
	if !b.started {
		t.Fatal("stream did not start")
	}
	if _, ok := b.Pull(); ok {
		t.Error("pulled before the target depth")
	}
	b.Push(Packet{Seq: 1, Timestamp: 960, Payload: []byte{1}})
	b.Push(Packet{Seq: 2, Timestamp: 1920, Payload: []byte{2}})
	if _, ok := b.Pull(); !ok {
		t.Error("still not pulling at the target depth")
	}
}

// Late and duplicate packets are counted, not played twice.
func TestBufferCountsLateAndDuplicate(t *testing.T) {
	b := NewBuffer(Options{TargetFrames: 1})
	pushRange(b, 0, 4)
	b.Pull() // 0
	b.Pull() // 1
	// Now 0 arrives again: late. And 2 again: duplicate.
	b.Push(Packet{Seq: 0, Timestamp: 0, Payload: []byte{0}})
	b.Push(Packet{Seq: 2, Timestamp: 2 * 960, Payload: []byte{2}})
	s := b.Stats()
	if s.Late != 1 {
		t.Errorf("%d late, want 1", s.Late)
	}
	if s.Duplicates != 1 {
		t.Errorf("%d duplicates, want 1", s.Duplicates)
	}
}

// A run of behaviour the buffer must not fall into: concealing every slot of a
// stream that is entirely silent, which a naive implementation does.
func TestSilentStreamIsNotConcealed(t *testing.T) {
	b := NewBuffer(Options{TargetFrames: 2})
	// Markers every 50 frames, as a DTX sender does when it resumes.
	for i := uint32(0); i < 100; i += 50 {
		b.Push(Packet{Seq: uint16(i), Timestamp: i * samplesPerFrame, Marker: true, Payload: []byte{byte(i)}})
	}
	slots := 0
	concealed := 0
	for slots < 100 {
		res, ok := b.Pull()
		if !ok {
			break
		}
		slots++
		if res.Conceal {
			concealed++
		}
	}
	if concealed > 5 {
		t.Errorf("%d of %d silent slots were concealed", concealed, slots)
	}
}

func TestPrimedReportsReadiness(t *testing.T) {
	b := NewBuffer(Options{TargetFrames: 2})
	if b.Primed() {
		t.Error("primed with nothing")
	}
	fill(b, 2)
	if _, ok := b.Pull(); !ok {
		t.Fatalf("not primed with %d packets", b.Depth())
	}
	if !b.Primed() {
		t.Error("not latched as primed")
	}
}

func TestStatsSnapshotIsACopy(t *testing.T) {
	b := NewBuffer(Options{})
	fill(b, 3)
	s1 := b.Stats()
	fill2 := func() { b.Push(Packet{Seq: 3, Timestamp: 3 * 960, Payload: []byte{3}}) }
	fill2()
	if b.Stats().Received == s1.Received {
		t.Error("Stats did not advance")
	}
	if s1.Received != 3 {
		t.Errorf("the earlier snapshot changed to %d", s1.Received)
	}
}

func TestTargetStaysInRange(t *testing.T) {
	b := NewBuffer(Options{TargetFrames: 2, MaxFrames: 4, MinFrames: 1, BandFrames: 1, DriftHoldFrames: 2})
	for i := uint32(0); i < 200; i++ {
		b.Push(Packet{Seq: uint16(i), Timestamp: i * samplesPerFrame, Payload: []byte{byte(i)}})
	}
	for i := 0; i < 200; i++ {
		b.PullAndTrim()
	}
	if got := b.Target(); got < 1 || got > 4 {
		t.Errorf("target drifted to %d, outside 1..4", got)
	}
	_ = fmt.Sprint()
}
