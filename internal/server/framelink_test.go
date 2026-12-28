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
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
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
					if err := l.send(data, key, false, start.Add(now)); err != nil {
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
		if err := l.send([]byte("frame"), key, false, now); err != nil {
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
				_ = l.send(make([]byte, int(op)*40+1), key, false, now)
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

// report builds the feedback of a viewer that got every packet up to seq and
// completed and decoded frame. ages is how long ago each packet arrived.
func report(frame uint32, clock uint32, base uint64, ages ...uint16) []byte {
	b := make([]byte, feedbackHeader+2*len(ages))
	le := binary.LittleEndian
	b[0] = msgFeedback
	le.PutUint16(b[2:], uint16(base))
	le.PutUint32(b[4:], frame)
	le.PutUint32(b[8:], frame)
	le.PutUint32(b[20:], clock)
	le.PutUint16(b[26:], uint16(len(ages)))
	for i, a := range ages {
		le.PutUint16(b[feedbackHeader+2*i:], a)
	}
	return b
}

// The estimator keeps packets until the viewer's clock moves on, so a clock
// that stands still, or goes back, must not be believed for long.
func TestLinkHostileClock(t *testing.T) {
	for name, clock := range map[string]func(time.Duration) uint32{
		"frozen":    func(time.Duration) uint32 { return 1000 },
		"backwards": func(d time.Duration) uint32 { return uint32(1<<31 - d/(100*time.Microsecond)) },
		"slow":      func(d time.Duration) uint32 { return uint32(d / (10 * time.Millisecond)) },
	} {
		t.Run(name, func(t *testing.T) {
			l, _ := newFrameLink(20_000_000)
			start := time.Unix(1_700_000_000, 0)
			now := start
			l.now = func() time.Time { return now }
			l.attach(simConn{send: func([]byte) {}})
			heap := func() int64 {
				var m runtime.MemStats
				runtime.GC()
				runtime.ReadMemStats(&m)
				return int64(m.HeapAlloc)
			}
			run := func(d time.Duration) {
				for end := now.Add(d); now.Before(end); now = now.Add(5 * time.Millisecond) {
					base := l.seq
					sendFrames(t, l, 12_000)
					if err := l.receive(report(l.next-1, clock(now.Sub(start)), base, make([]uint16, l.seq-base)...)); err != nil {
						t.Fatal(err)
					}
				}
			}
			run(20 * time.Second)
			before := heap()
			run(60 * time.Second)
			if grown := heap() - before; grown > 4<<20 {
				t.Errorf("kept %d more bytes after another minute", grown)
			}
			runtime.KeepAlive(l)
		})
	}
}

// Losing parity that a finished frame didn't need must not delay the next
// change on a still screen, nor the frames after it.
func TestLinkLostParityAfterLastFrame(t *testing.T) {
	l, _ := newFrameLink(20_000_000)
	now := time.Unix(1_700_000_000, 0)
	l.now = func() time.Time { return now }
	l.attach(simConn{send: func([]byte) {}})
	sendFrames(t, l, 5000)
	if err := l.receive(report(1, 0, 0, make([]uint16, l.seq-1)...)); err != nil { // all but the last
		t.Fatal(err)
	}
	for range 100 {
		now = now.Add(10 * time.Millisecond)
		l.tick()
	}
	if !l.ready() {
		t.Error("a change a second later isn't captured")
	}
	sendFrames(t, l, 5000)
	now = now.Add(16 * time.Millisecond)
	if !l.ready() {
		t.Error("the frame after it waits for feedback")
	}
}

// Repairs count toward the queue limit, however much is asked for.
func TestLinkRepairBudget(t *testing.T) {
	l, _ := newFrameLink(20_000_000)
	now := time.Unix(1_700_000_000, 0)
	l.now = func() time.Time { return now }
	var backlog atomic.Int64
	l.attach(simConn{func(b []byte) { backlog.Add(int64(len(b))) }, &backlog})
	sendFrames(t, l, 30_000, 30_000, 30_000, 30_000, 30_000, 30_000, 30_000)
	now = now.Add(time.Second)
	const queued = maxBacklog - 20_000
	backlog.Store(queued)
	b := report(0, 0, 0)
	b[28] = 7
	for id := range uint32(7) {
		b = binary.LittleEndian.AppendUint32(b, id+1)
		b = append(b, 0)
	}
	if err := l.receive(b); err != nil {
		t.Fatal(err)
	}
	if n := backlog.Load(); n == queued || n > maxBacklog {
		t.Errorf("%d bytes queued", n)
	}
}

func TestLinkFeedbackLimits(t *testing.T) {
	if _, err := parseFeedback(report(0, 0, 0, make([]uint16, (maxDatagram-feedbackHeader)/2)...)); err != nil {
		t.Error("refused a full report")
	}
	if _, err := parseFeedback(report(0, 0, 0, make([]uint16, maxDatagram/2)...)); err == nil {
		t.Error("accepted an oversized report")
	}
	b := append(report(0, 0, 0), make([]byte, 5*(maxMissing+1))...)
	b[28] = maxMissing + 1
	if _, err := parseFeedback(b); err == nil {
		t.Error("accepted too many incomplete frames")
	}
}

// The delay model needs packets in the order they arrived, and a report that
// none arrived acknowledges nothing.
func TestLinkSettleOrder(t *testing.T) {
	arrivals := []int32{30, 10, -1, 20}
	var got []int32
	for _, i := range arrivalOrder(arrivals) {
		got = append(got, arrivals[i])
	}
	if !slices.Equal(got, []int32{30, 20, 10}) {
		t.Error(got)
	}
	l, _ := newFrameLink(5_000_000)
	l.attach(simConn{send: func([]byte) {}})
	sendFrames(t, l, 5000)
	if err := l.receive(report(0, 0, 0, 0xffff, 0xffff)); err != nil || l.acked != 0 {
		t.Error("acknowledged a packet that didn't arrive", err, l.acked)
	}
}

// Whatever a viewer reports, it can't cause keyframe after keyframe, but a
// lost one must still be replaced.
func TestLinkKeyframeLimit(t *testing.T) {
	missing := func(frame uint32, indexes ...uint16) []byte {
		b := report(0, 0, 0)
		b[28] = 1
		b = binary.LittleEndian.AppendUint32(b, frame)
		b = append(b, byte(len(indexes)))
		for _, i := range indexes {
			b = binary.LittleEndian.AppendUint16(b, i)
		}
		return b
	}
	many := make([]uint16, 40)
	for i := range many {
		many[i] = uint16(i)
	}
	for name, ask := range map[string]func(l *frameLink) []byte{
		"asked for":    func(*frameLink) []byte { b := report(0, 0, 0); b[1] = 1; return b },
		"many missing": func(l *frameLink) []byte { return missing(l.next-1, many...) },
		"too old":      func(l *frameLink) []byte { return missing(1) },
	} {
		for _, canRefer := range []bool{false, true} {
			l, _ := newFrameLink(20_000_000)
			now := time.Unix(1_700_000_000, 0)
			l.now = func() time.Time { return now }
			l.attach(simConn{send: func([]byte) {}})
			for range 600 { // 10 s
				_, key := l.plan(canRefer, false)
				if err := l.send(make([]byte, 60_000), key, false, now); err != nil {
					t.Fatal(err)
				}
				now = now.Add(time.Second / 60)
				if err := l.receive(ask(l)); err != nil {
					t.Fatal(name, err)
				}
			}
			if n := l.stats.Keyframes; n < 2 || n > 51 {
				t.Errorf("%s, references %v: %d keyframes in 10 s", name, canRefer, n)
			}
		}
	}
}

// An encoder may answer a keyframe request with an ordinary frame.
func TestLinkKeyframeNotHonored(t *testing.T) {
	l, _ := newFrameLink(5_000_000)
	sent := 0
	l.attach(simConn{send: func([]byte) { sent++ }})
	for range 3 {
		if _, key := l.plan(false, false); !key {
			t.Fatal("stopped asking")
		}
		if err := l.send(make([]byte, 100), false, false, time.Now()); err != nil {
			t.Fatal(err)
		}
		if sent != 0 || l.next != 1 || !l.recovering() {
			t.Fatal("sent a frame nobody can decode, or gave up on the keyframe", sent, l.next)
		}
	}
	l.plan(false, false)
	if err := l.send(make([]byte, 100), true, false, time.Now()); err != nil || sent == 0 || l.recovering() {
		t.Error("not satisfied by a keyframe", err, sent)
	}
}

// The queue is limited in time too: on a slow path a rate estimate that is
// far too high mustn't allow seconds of it.
func TestLinkQueueDelay(t *testing.T) {
	l, _ := newFrameLink(20_000_000)
	now := time.Unix(1_700_000_000, 0)
	l.now = func() time.Time { return now }
	l.attach(simConn{send: func([]byte) {}})
	sendFrames(t, l, 5000)
	now = now.Add(20 * time.Millisecond)
	if err := l.receive(report(0, 0, 0, make([]uint16, l.seq)...)); err != nil {
		t.Fatal(err)
	}
	for range 30 {
		if !l.ready() {
			break
		}
		sendFrames(t, l, 5000)
		now = now.Add(16 * time.Millisecond)
		l.lastFB = now
	}
	if waited := now.Sub(l.packets[l.acked].at); waited < maxQueueDelay || waited > maxQueueDelay+60*time.Millisecond {
		t.Errorf("stopped capturing after %v", waited)
	}
}

// Frames and repairs sent at the same time share one budget.
func TestLinkSharedBudget(t *testing.T) {
	l, _ := newFrameLink(20_000_000)
	var backlog, most atomic.Int64
	l.attach(simConn{func(b []byte) {
		time.Sleep(10 * time.Microsecond)
		n := backlog.Add(int64(len(b)))
		for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
		}
	}, &backlog})
	sendFrames(t, l, 30_000, 30_000, 30_000, 30_000)
	time.Sleep(100 * time.Millisecond)
	backlog.Store(maxBacklog - 40_000)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 40 {
			b := report(0, uint32(i), 0)
			b[28] = 4
			for id := range uint32(4) {
				b = append(binary.LittleEndian.AppendUint32(b, id+1), 0)
			}
			_ = l.receive(b)
			l.tick()
		}
	}()
	sendFrames(t, l, 200_000)
	<-done
	if n := most.Load(); n > maxBacklog {
		t.Errorf("%d bytes queued", n)
	}
}

// missingReport lists packets missing from frames, one entry each.
func missingReport(received uint32, entries ...missing) []byte {
	b := report(received, 0, 0)
	b[28] = byte(len(entries))
	for _, m := range entries {
		b = append(binary.LittleEndian.AppendUint32(b, m.frame), byte(len(m.indexes)))
		for _, i := range m.indexes {
			b = binary.LittleEndian.AppendUint16(b, i)
		}
	}
	return b
}

// Recovering from a frame the viewer has needs no keyframe, so it needn't
// wait for the keyframe limit, not even on a still screen.
func TestLinkRecoveryDuringKeyframeLimit(t *testing.T) {
	for _, canRefer := range []bool{true, false} {
		l, _ := newFrameLink(20_000_000)
		now := time.Unix(1_700_000_000, 0)
		l.now = func() time.Time { return now }
		l.attach(simConn{send: func([]byte) {}})
		for range 2 {
			_, key := l.plan(canRefer, false)
			if err := l.send(make([]byte, 5000), key, false, now); err != nil {
				t.Fatal(err)
			}
		}
		now = now.Add(20 * time.Millisecond)
		if err := l.receive(report(1, 0, 0)); err != nil { // decoded the keyframe
			t.Fatal(err)
		}
		l.needRecovery = true
		if got := l.recovering(); got != canRefer {
			t.Errorf("references %v: recovering %v within the limit", canRefer, got)
		}
		if _, key := l.plan(canRefer, false); key || l.planned != canRefer {
			t.Errorf("references %v: keyframe %v, recovery %v", canRefer, key, l.planned)
		}
		now = now.Add(time.Second)
		if !l.recovering() {
			t.Errorf("references %v: not recovering after the limit", canRefer)
		}
	}
}

// Listing a frame twice mustn't get around the limit on its repairs.
func TestLinkRepeatedMissingFrame(t *testing.T) {
	l, _ := newFrameLink(20_000_000)
	now := time.Unix(1_700_000_000, 0)
	l.now = func() time.Time { return now }
	l.attach(simConn{send: func([]byte) {}})
	sendFrames(t, l, 100_000)
	now = now.Add(time.Second)
	var a, b []uint16
	for i := range uint16(maxFrameRepairs) {
		a, b = append(a, i), append(b, i+maxFrameRepairs)
	}
	if err := l.receive(missingReport(0, missing{1, a}, missing{1, b})); err != nil {
		t.Fatal(err)
	}
	if l.stats.Retransmitted != 0 || !l.needRecovery {
		t.Errorf("repeated %d packets, recovery %v", l.stats.Retransmitted, l.needRecovery)
	}
}

// The keyframe limit outlasts the frame history at high frame rates.
func TestLinkKeyframeLimitOutlastsHistory(t *testing.T) {
	l, _ := newFrameLink(20_000_000)
	now := time.Unix(1_700_000_000, 0)
	l.now = func() time.Time { return now }
	l.attach(simConn{send: func([]byte) {}})
	l.rtt = 400 * time.Millisecond
	for range frameHistory + 2 {
		sendFrames(t, l, 100)
		now = now.Add(time.Second / 240)
	}
	if !l.keyframeInFlight(now) {
		t.Error("the limit ended with the history")
	}
}

// After a pause the path may be another one, with a longer round trip.
func TestLinkMinRTTAfterPause(t *testing.T) {
	l, _ := newFrameLink(20_000_000)
	now := time.Unix(1_700_000_000, 0)
	for range 100 {
		l.observeRTT(now, 5*time.Millisecond)
		now = now.Add(100 * time.Millisecond)
	}
	if l.observeRTT(now, 300*time.Millisecond); l.pathRTT() != 5*time.Millisecond {
		t.Error("one slow sample raised it to", l.pathRTT())
	}
	now = now.Add(11 * time.Second)
	if l.observeRTT(now, 300*time.Millisecond); l.pathRTT() != 300*time.Millisecond {
		t.Error("kept the old path's", l.pathRTT())
	}
}

func sendFrames(t *testing.T, l *frameLink, sizes ...int) {
	t.Helper()
	for _, n := range sizes {
		_, key := l.plan(true, false)
		if err := l.send(make([]byte, n), key, false, l.now()); err != nil {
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
	if err := l.receive(report(0, 0, l.seq-10, make([]uint16, 10)...)); err != nil || !l.ready() {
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
	l.now = func() time.Time { return time.Now().Add(time.Second) } // past the keyframe limit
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
	if err := l.send(make([]byte, linkPayload*maxShards+1), false, false, time.Now()); err == nil {
		t.Fatal("accepted an oversized frame")
	}
	if l.next != 2 || l.refs != refs || len(l.frames) != 1 {
		t.Error("state changed for a rejected frame")
	}
	if _, key := l.plan(true, false); !key {
		t.Error("no keyframe afterwards")
	}
}

// Simulations without an encoder follow the estimate directly.
func (l *frameLink) ready() bool {
	ok, _ := l.admission(l.bwe.GetTargetBitrate())
	return ok
}

func TestLinkBacklogFollowsEncoderRate(t *testing.T) {
	l, _ := newFrameLink(20_000_000)
	defer l.close()
	var backlog atomic.Int64
	l.attach(simConn{backlog: &backlog})
	l.rtt = 235 * time.Millisecond
	backlog.Store(600_000) // about one RTT of video at 20 Mbps
	if ready, _ := l.admission(20_000_000); !ready {
		t.Fatal("healthy in-flight video blocked capture")
	}
	if ready, _ := l.admission(2_000_000); ready {
		t.Fatal("backlog limit did not shrink with the encoder rate")
	}
	backlog.Store(maxBacklog)
	if ready, _ := l.admission(40_000_000); ready {
		t.Fatal("full transport queue admitted another frame")
	}
}

func TestLinkDrainWakesCapture(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, _ := newFrameLink(5_000_000)
		defer l.close()
		var backlog atomic.Int64
		backlog.Store(maxBacklog)
		l.attach(simConn{backlog: &backlog})
		ready := make(chan bool, 1)
		go func() { ready <- l.waitReady(nil, 5_000_000) }()
		synctest.Wait()
		if len(ready) != 0 {
			t.Fatal("capture admitted while backed up")
		}
		backlog.Store(0)
		l.notify()
		synctest.Wait()
		if len(ready) == 0 || !<-ready {
			t.Fatal("drain did not resume capture")
		}
	})
}

// Remove the entire enhancement layer, including its parity. The next
// base must reach the viewer even before any feedback has returned.
func TestFrameLinkTemporalLayers(t *testing.T) {
	viewer := newJSViewer(t)
	l, err := newFrameLink(5_000_000)
	if err != nil {
		t.Fatal(err)
	}
	var decoded []uint32
	l.attach(simConn{send: func(b []byte) {
		if binary.LittleEndian.Uint32(b[4:])%2 == 0 {
			return
		}
		for _, f := range viewer.call(map[string]any{"packet": b, "now": 1}).Frames {
			decoded = append(decoded, f.ID)
		}
	}})
	for id := uint32(1); id <= 9; id++ {
		refs, key := l.plan(true, false)
		if key != (id == 1) || !key && (refs.Update == 0) != (id%2 == 0) {
			t.Fatalf("frame %d: key %v, slots %+v", id, key, refs)
		}
		if err := l.send([]byte("frame"), key, false, time.Now()); err != nil {
			t.Fatal(err)
		}
		if l.frames[id].abandoned {
			t.Fatal("final desktop update must remain repairable")
		}
		if id > 1 && id%2 == 1 && !l.frames[id-1].abandoned {
			t.Fatal("obsolete enhancement still eligible for repair")
		}
	}
	if !slices.Equal(decoded, []uint32{1, 3, 5, 7, 9}) {
		t.Fatalf("base frames delivered: %v", decoded)
	}
}

// Hardware reports a picture's layer only after encoding. Layer placement
// can change across keyframes, so never infer dependencies from frame parity.
func TestFrameLinkNativeLayers(t *testing.T) {
	l, err := newFrameLink(5_000_000)
	if err != nil {
		t.Fatal(err)
	}
	viewer := newJSViewer(t)
	var got []uint32
	l.attach(simConn{send: func(b []byte) {
		id := binary.LittleEndian.Uint32(b[4:])
		if id == 2 || id == 5 {
			return
		}
		for _, f := range viewer.call(map[string]any{"packet": b, "now": 1}).Frames {
			got = append(got, f.ID)
		}
	}})
	for id := 1; id <= 6; id++ {
		_, key := l.plan(false, id == 4)
		if err := l.send([]byte("frame"), key, id == 2 || id == 5, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(got, []uint32{1, 3, 4, 6}) {
		t.Fatalf("decoded %v", got)
	}
}
