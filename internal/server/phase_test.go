package server

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

// phaseSim models capture, a jittery path, an optional decode clock and a
// display that needs frames edge ms before a refresh. Times are in ms.
type phaseSim struct {
	interval, period, jitter, edge float64
	decodeClock                    float64 // the viewer only decodes on these ticks
	deaf                           bool    // content, not the capture clock, sets the phase
	start                          float64
}

type phaseResult struct {
	latency []float64 // capture to display, one mean per second
	nudges  []float64
	frames  int
}

func (sim phaseSim) run(seconds int) phaseResult {
	rng := rand.New(rand.NewPCG(1, uint64(sim.start*1000)))
	var a phaseAlign
	var res phaseResult
	base := time.Now()
	capture := sim.start
	var waits []float64
	windowStart, second, sum, count := 0.0, 0, 0.0, 0
	for capture < float64(seconds)*1000 {
		ready := capture + 5 + math.Abs(rng.NormFloat64())*sim.jitter
		if c := sim.decodeClock; c > 0 {
			ready = math.Ceil(ready/c) * c
		}
		shown := math.Ceil((ready+sim.edge)/sim.period) * sim.period
		waits = append(waits, shown-ready)
		res.frames++
		if s := int(capture / 1000); s != second {
			res.latency = append(res.latency, sum/float64(count))
			second, sum, count = s, 0, 0
		}
		sum += shown - capture
		count++
		if capture-windowStart >= 250 {
			a.observe(base.Add(time.Duration(capture*1e6)), summarize(waits, sim.period, capture-windowStart), time.Duration(sim.interval*1e6))
			if a.pendingMs != 0 {
				res.nudges = append(res.nudges, a.pendingMs)
				if !sim.deaf {
					capture += a.pendingMs
				}
				a.pendingMs = 0
			}
			waits, windowStart = waits[:0], capture
		}
		capture += sim.interval
	}
	return res
}

// summarize mirrors vsyncReport in web/assets/vsync.js.
func summarize(waits []float64, period, span float64) phaseReport {
	var x, y float64
	for _, w := range waits {
		x += math.Cos(2 * math.Pi * w / period)
		y += math.Sin(2 * math.Pi * w / period)
	}
	mean := math.Atan2(y, x) * period / (2 * math.Pi)
	dev := make([]float64, len(waits))
	for i, w := range waits {
		dev[i] = math.Abs(math.Remainder(w-mean, period))
	}
	s := slices.Sorted(slices.Values(waits))
	slices.Sort(dev)
	return phaseReport{Period: period, Frames: len(waits), Span: span, Wait: s[len(s)/2], Spread: dev[len(dev)*9/10]}
}

func mean(v []float64) float64 {
	sum := 0.0
	for _, x := range v {
		sum += x
	}
	return sum / float64(len(v))
}

func TestPhaseAlign(t *testing.T) {
	const fps60 = 1000. / 60
	for name, sim := range map[string]phaseSim{
		"steady":   {interval: fps60, period: fps60, jitter: 0.3, edge: 11},
		"drift":    {interval: fps60, period: fps60 * 1.0001, jitter: 0.3, edge: 11},
		"59.94 Hz": {interval: fps60, period: 1000 / 59.94, jitter: 0.5, edge: 3},
		"60.06 Hz": {interval: fps60, period: 1000 / 60.06, jitter: 0.5, edge: 3},
		"120 Hz":   {interval: fps60, period: fps60 / 2, jitter: 0.3, edge: 3},
		"jitter":   {interval: fps60, period: fps60, jitter: 1.2, edge: 7},
	} {
		t.Run(name, func(t *testing.T) {
			for start := 0.0; start < sim.period; start += sim.period / 12 {
				sim.start = start
				r := sim.run(120)
				// 5ms of path, the edge, the margin and what the loop adds.
				ideal := 5 + sim.edge
				got := mean(r.latency[30:])
				if limit := ideal + 2.6 + 4*sim.jitter; got > limit {
					t.Errorf("start %.1f: %.1fms, want under %.1fms", start, got, limit)
				}
				if worst := slices.Max(r.latency[30:]); worst > got+3 {
					t.Errorf("start %.1f: latency spikes to %.1fms from %.1fms", start, worst, got)
				}
				// Matching the display's rate and one pass over the phase
				// may cost a frame or two, never a lower frame rate.
				if want := int(120 * 1000 / max(sim.interval, sim.period*math.Round(sim.interval/sim.period))); r.frames < want-3 {
					t.Errorf("start %.1f: %d frames, want %d", start, r.frames, want)
				}
			}
		})
	}
}

func TestPhaseAlignBacksOff(t *testing.T) {
	const fps60 = 1000. / 60
	for name, c := range map[string]struct {
		sim    phaseSim
		nudges int
	}{
		"144 Hz display":      {phaseSim{interval: fps60, period: 1000. / 144, jitter: 0.2, edge: 3}, 0},
		"30 Hz display":       {phaseSim{interval: fps60, period: 1000. / 30, jitter: 0.2, edge: 3}, 0},
		"jittery path":        {phaseSim{interval: fps60, period: fps60, jitter: 6, edge: 3}, 2},
		"64 Hz decode clock":  {phaseSim{interval: fps60, period: fps60, jitter: 0.3, edge: 11, decodeClock: 15.625}, 0},
		"content sets timing": {phaseSim{interval: fps60, period: fps60, jitter: 0.3, edge: 11, deaf: true, start: 9}, 16},
	} {
		if r := c.sim.run(60); len(r.nudges) > c.nudges {
			t.Errorf("%s: %d nudges, want at most %d", name, len(r.nudges), c.nudges)
		}
	}
}

func TestPhaseNudgeOnlyForLoneViewer(t *testing.T) {
	s, other := new(session), new(session)
	p := &pipeline{viewers: map[*session]*viewerRate{s: nil}}
	s.phase.pendingMs = 1.5
	if d := p.phaseNudge(); d != 1500*time.Microsecond {
		t.Fatalf("nudge %s", d)
	}
	if d := p.phaseNudge(); d != 0 {
		t.Fatalf("nudge repeated: %s", d)
	}
	s.phase.pendingMs = 1.5
	p.viewers[other] = nil
	if d := p.phaseNudge(); d != 0 {
		t.Fatalf("shifted a shared stream by %s", d)
	}
}
