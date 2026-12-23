package server

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"os/exec"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kevmo314/urdp/internal/encoder"
)

// jsViewer is the web viewer's receiver running in Node.
type jsViewer struct {
	t   *testing.T
	in  io.Writer
	out *bufio.Reader
}

type jsReply struct {
	Frames []struct {
		ID   uint32
		Key  bool
		Refs []uint32
		Data []byte
	}
	Feedback []byte
	Missing  int
}

func newJSViewer(t *testing.T) *jsViewer {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	cmd := exec.Command(node, "testdata/viewer.mjs", "../../web/assets/framelink.js")
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = in.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("node: %v\n%s", err, stderr.Bytes())
		}
	})
	return &jsViewer{t, in, bufio.NewReader(out)}
}

func (v *jsViewer) call(m map[string]any) (r jsReply) {
	v.t.Helper()
	b, _ := json.Marshal(m)
	if _, err := v.in.Write(append(b, '\n')); err != nil {
		v.t.Fatal(err)
	}
	line, err := v.out.ReadBytes('\n')
	if err == nil {
		err = json.Unmarshal(line, &r)
	}
	if err != nil {
		v.t.Fatal(err)
	}
	return r
}

// simConn queues datagrams for a simulated path.
type simConn struct {
	send    func([]byte)
	backlog *atomic.Int64
}

func (c simConn) Send(b []byte) error { c.send(b); return nil }
func (c simConn) Backlog() int {
	if c.backlog == nil {
		return 0
	}
	return int(c.backlog.Load())
}
func (simConn) Close() error { return nil }

type simPacket struct {
	at   time.Duration
	data []byte
}

// Drive the real sender and the real viewer over a lossy path in virtual
// time. Whatever is lost, the viewer must decode only intact frames whose
// references it has, never need a second keyframe, and end up current.
func TestFrameLinkRecovery(t *testing.T) {
	for _, tc := range []struct {
		name   string
		oneWay time.Duration
		p, r   float64 // Gilbert loss: enter and leave the lossy state
	}{
		{"clean", 10 * time.Millisecond, 0, 1},
		{"lan-5%", 5 * time.Millisecond, 0.05, 1},
		{"wan-5%", 50 * time.Millisecond, 0.05, 1},
		{"wan-bursts", 50 * time.Millisecond, 0.02, 0.2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			viewer := newJSViewer(t)
			rng := rand.New(rand.NewPCG(1, 2))
			start := time.Unix(1_700_000_000, 0)
			var now time.Duration
			var down, up []simPacket
			lossy := false
			lost := func() bool {
				if lossy {
					lossy = rng.Float64() >= tc.r
				} else {
					lossy = rng.Float64() < tc.p
				}
				return lossy && tc.p > 0
			}
			l, err := newFrameLink(20_000_000)
			if err != nil {
				t.Fatal(err)
			}
			l.now = func() time.Time { return start.Add(now) }
			l.attach(simConn{send: func(b []byte) {
				if !lost() {
					down = append(down, simPacket{now + tc.oneWay, b})
				}
			}})
			sent := map[uint32][]byte{}
			decoded := map[uint32]bool{}
			var last uint32
			var worst, lastDecode time.Duration
			const frames, end = 600, 12 * time.Second
			for ; now < end; now += time.Millisecond {
				if now%(16*time.Millisecond) == 0 && l.next <= frames && l.ready() {
					refs, key := l.plan(true, false)
					data := make([]byte, 200+rng.IntN(20_000))
					for i := range data {
						data[i] = byte(rng.Uint32())
					}
					id := l.next
					sent[id] = data
					_ = refs
					if err := l.send(data, key, start.Add(now)); err != nil {
						t.Fatal(err)
					}
				}
				if now%(10*time.Millisecond) == 0 {
					l.tick()
				}
				for len(down) > 0 && down[0].at <= now {
					r := viewer.call(map[string]any{"packet": down[0].data, "now": now.Seconds() * 1000})
					down = down[1:]
					for _, f := range r.Frames {
						if !bytes.Equal(f.Data, sent[f.ID]) {
							t.Fatalf("frame %d corrupt", f.ID)
						}
						if f.ID <= last || !f.Key && len(f.Refs) == 0 {
							t.Fatalf("frame %d after %d, references %v", f.ID, last, f.Refs)
						}
						for _, ref := range f.Refs {
							if !decoded[ref] {
								t.Fatalf("frame %d needs %d, which wasn't decoded", f.ID, ref)
							}
						}
						decoded[f.ID], last = true, f.ID
						if lastDecode > 0 {
							worst = max(worst, now-lastDecode)
						}
						lastDecode = now
					}
				}
				if now%(8*time.Millisecond) == 0 {
					if r := viewer.call(map[string]any{"feedback": true, "now": now.Seconds() * 1000}); r.Feedback != nil && !lost() {
						if len(r.Feedback) > linkPayload {
							t.Fatalf("%d-byte feedback", len(r.Feedback))
						}
						up = append(up, simPacket{now + tc.oneWay, r.Feedback})
					}
				}
				for len(up) > 0 && up[0].at <= now {
					if err := l.receive(up[0].data); err != nil {
						t.Fatal(err)
					}
					up = up[1:]
				}
			}
			t.Logf("decoded %d of %d, longest gap %v, %+v, rtt %v", len(decoded), l.next-1, worst, l.stats, l.rtt)
			if last != l.next-1 || l.next-1 != frames {
				t.Errorf("viewer stopped at frame %d of %d", last, l.next-1)
			}
			if l.stats.Keyframes != 1 {
				t.Errorf("%d keyframes", l.stats.Keyframes)
			}
			if limit := 6*tc.oneWay + 250*time.Millisecond; worst > limit {
				t.Errorf("froze for %v", worst)
			}
			if tc.p == 0 && (l.stats.Retransmitted > 0 || l.stats.Recoveries > 0) {
				t.Error("repaired a clean path")
			}
			if (l.rtt - 2*tc.oneWay).Abs() > 12*time.Millisecond {
				t.Errorf("measured round trip %v", l.rtt)
			}
		})
	}
}

// Every loss pattern the parity should cover must decode in the browser.
func TestFrameLinkParity(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	for i, size := range []int{1, 900, linkPayload, linkPayload + 1, 7 * linkPayload, 60_000, 130_001} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			data := make([]byte, size)
			for i := range data {
				data[i] = byte(rng.Uint32())
			}
			shards, parity, err := frameShards(1, true, nil, 1, 0, data, 0.1)
			if err != nil {
				t.Fatal(err)
			}
			blocks := int(shards[0][25])
			drop := map[int]bool{}
			for len(drop) < parity { // consecutive: spread evenly over the blocks
				drop[i%max(1, len(shards)-parity)+len(drop)] = true
			}
			viewer := newJSViewer(t)
			var got []byte
			for j, s := range shards {
				if drop[j] {
					continue
				}
				binary.LittleEndian.PutUint16(s[2:], uint16(j))
				for _, f := range viewer.call(map[string]any{"packet": s, "now": 1}).Frames {
					got = f.Data
				}
			}
			if !bytes.Equal(got, data) {
				t.Fatalf("lost %d of %d packets in %d blocks: rebuilt %d of %d bytes", len(drop), len(shards), blocks, len(got), size)
			}
		})
	}
}

// A decoder that failed can use nothing but a keyframe, and asks only once.
func TestFrameLinkDecoderReset(t *testing.T) {
	viewer := newJSViewer(t)
	l, err := newFrameLink(5_000_000)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_700_000_000, 0)
	l.now = func() time.Time { return now }
	var sent [][]byte
	l.attach(simConn{send: func(b []byte) { sent = append(sent, b) }})
	step := func(reset bool) (keys int, frames int) {
		_, key := l.plan(true, false)
		if err := l.send([]byte("frame"), key, now); err != nil {
			t.Fatal(err)
		}
		if reset {
			viewer.call(map[string]any{"reset": true})
		}
		for _, p := range sent {
			frames += len(viewer.call(map[string]any{"packet": p, "now": now.UnixMilli() % 1e6}).Frames)
		}
		sent = nil
		if err := l.receive(viewer.call(map[string]any{"feedback": true, "now": now.UnixMilli() % 1e6}).Feedback); err != nil {
			t.Fatal(err)
		}
		now = now.Add(200 * time.Millisecond)
		return l.stats.Keyframes, frames
	}
	step(false)
	if _, n := step(false); n != 1 {
		t.Fatal("delta frame not decoded")
	}
	if _, n := step(true); n != 0 {
		t.Fatal("fed a delta frame to a reset decoder")
	}
	if keys, n := step(false); keys != 2 || n != 1 {
		t.Fatalf("%d keyframes, %d decoded", keys, n)
	}
	if keys, n := step(false); keys != 2 || n != 1 {
		t.Fatalf("%d keyframes, %d decoded after recovering", keys, n)
	}
}

// The slot holding a decoded frame must survive until a newer one is known
// to be decoded, whatever was planned meanwhile.
func TestReferenceSlots(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 6))
	for range 200 {
		var r refTracker
		r.key(1)
		if _, _, ok := r.plan(true); ok {
			t.Fatal("recovered without any decoded frame")
		}
		r.decoded(1, 0)
		for id := uint32(2); id < 200; id++ {
			u, bases, ok := r.plan(rng.IntN(10) == 0)
			if !ok || len(bases) == 0 {
				t.Fatalf("frame %d: no reference", id)
			}
			for i := range encoder.ReferenceSlots {
				if u.Use&(1<<i) != 0 && !slices.Contains(bases, r.slots[i]) {
					t.Fatalf("frame %d: slot %d not declared", id, i)
				}
			}
			// Feedback can land while the frame is being encoded.
			if rng.IntN(3) == 0 {
				r.decoded(id-1-uint32(rng.IntN(int(min(id-1, 5)))), rng.Uint64())
			}
			r.sent(id, u)
			if !r.have[0] && !r.have[1] && !r.have[2] {
				t.Fatalf("frame %d: nothing left to recover from", id)
			}
		}
	}
}

// linkFuzz drives a link with what a viewer controls: any feedback, at any
// point of the stream.
func linkFuzz(ops []byte) {
	l, _ := newFrameLink(5_000_000)
	now := time.Unix(1_700_000_000, 0)
	l.now = func() time.Time { return now }
	l.attach(simConn{send: func([]byte) {}})
	take := func(n int) []byte {
		b := make([]byte, n)
		ops = ops[copy(b, ops):]
		return b
	}
	for len(ops) > 0 {
		switch op := take(1)[0]; op % 8 {
		case 0, 1:
			if l.ready() {
				_, key := l.plan(op&8 != 0, op&16 != 0)
				_ = l.send(make([]byte, int(op)*40+1), key, now)
			}
		case 2:
			now = now.Add(time.Duration(op) * time.Millisecond)
			l.tick()
		case 3: // raw
			_ = l.receive(take(int(op)))
		default: // plausible, so it gets past the checks
			b := take(feedbackHeader)
			b[0] = msgFeedback
			if l.seq > 0 {
				binary.LittleEndian.PutUint16(b[2:], uint16(l.seq)-uint16(b[2])%64)
			}
			received := l.next - 1 - min(l.next-1, uint32(b[4]%8))
			binary.LittleEndian.PutUint32(b[4:], received)
			binary.LittleEndian.PutUint32(b[8:], received-min(received, uint32(b[8]%4)))
			n, m := int(b[26]%64), int(b[28]%10)
			b[26], b[27], b[28] = byte(n), 0, byte(m)
			b = append(b, take(2*n)...)
			for range m {
				e := take(5)
				binary.LittleEndian.PutUint32(e, l.next-uint32(e[0]%16))
				b = append(append(b, e...), take(2*int(e[4]))...)
			}
			_ = l.receive(b)
		}
		linkEstimator{l.bwe, l}.GetTargetBitrate()
	}
}

func FuzzLinkFeedback(f *testing.F) {
	f.Add([]byte{4})
	f.Fuzz(func(_ *testing.T, ops []byte) { linkFuzz(ops) })
}

// A quick run of the fuzzer on every test run.
func TestHostileFeedback(t *testing.T) {
	linkFuzz([]byte{4}) // before the first frame
	rng := rand.New(rand.NewPCG(7, 8))
	for range 300 {
		b := make([]byte, 4000)
		for i := range b {
			b[i] = byte(rng.Uint32())
		}
		linkFuzz(b)
	}
}

func sendFrames(t *testing.T, l *frameLink, sizes ...int) {
	t.Helper()
	for _, n := range sizes {
		_, key := l.plan(true, false)
		if err := l.send(make([]byte, n), key, l.now()); err != nil {
			t.Fatal(err)
		}
	}
}

// What a slow path or viewer hasn't taken yet must stay bounded.
func TestLinkBackpressure(t *testing.T) {
	l, _ := newFrameLink(5_000_000)
	var backlog atomic.Int64
	l.attach(simConn{func(b []byte) { backlog.Add(int64(len(b))) }, &backlog})
	sendFrames(t, l, 10_000)
	if !l.ready() {
		t.Error("held back by an ordinary frame")
	}
	sendFrames(t, l, 2_000_000)
	if n := backlog.Load(); n > maxBacklog+maxDatagram {
		t.Errorf("%d bytes queued", n)
	}
	if l.ready() || !l.recovering() {
		t.Error("gave a frame up without holding capture and recovering")
	}
	backlog.Store(0)
	l.lastFB = time.Now()
	if !l.ready() {
		t.Error("didn't resume")
	}
	// A viewer whose decoder is behind holds capture, but not for good.
	now := time.Now()
	l.now = func() time.Time { return now }
	b := make([]byte, feedbackHeader)
	b[0], b[29] = msgFeedback, maxDecodeQueue+1
	if err := l.receive(b); err != nil || l.ready() {
		t.Error("captured for a decoder that is behind", err)
	}
	now = now.Add(260 * time.Millisecond)
	if !l.ready() {
		t.Error("stuck on an old report")
	}
}

// Frames the viewer received but didn't decode can't be predicted from.
func TestLinkUsesDecodedFramesOnly(t *testing.T) {
	l, _ := newFrameLink(5_000_000)
	l.attach(simConn{send: func([]byte) {}})
	sendFrames(t, l, 100, 100)
	b := make([]byte, feedbackHeader)
	b[0] = msgFeedback
	b[4] = 2
	if err := l.receive(b); err != nil {
		t.Fatal(err)
	}
	l.needRecovery = true
	if _, key := l.plan(true, false); !key {
		t.Error("recovered from a frame that wasn't decoded")
	}
	b[8] = 1
	if err := l.receive(b); err != nil {
		t.Fatal(err)
	}
	if _, key := l.plan(true, false); key || l.bases[0] != 1 {
		t.Error("didn't recover from the decoded frame", key, l.bases)
	}
}

// A frame that can't be sent leaves no trace, and the next is a keyframe.
func TestLinkRejectedFrame(t *testing.T) {
	l, _ := newFrameLink(5_000_000)
	l.attach(simConn{send: func([]byte) {}})
	sendFrames(t, l, 100)
	l.plan(true, false)
	refs := l.refs
	if err := l.send(make([]byte, linkPayload*maxShards+1), false, time.Now()); err == nil {
		t.Fatal("accepted an oversized frame")
	}
	if l.next != 2 || l.refs != refs || len(l.frames) != 1 {
		t.Error("state changed for a rejected frame")
	}
	if _, key := l.plan(true, false); !key {
		t.Error("no keyframe afterwards")
	}
}
