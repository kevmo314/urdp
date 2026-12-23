package server

import (
	"encoding/json"
	"math"
	"time"
)

// phaseAlign shifts the capture clock so frames reach a lone viewer just
// before its display refreshes, instead of waiting up to a whole refresh.
//
// The viewer reports how long presented frames waited for the display. It
// can't know how late a frame may arrive and still make a refresh, so the
// loop finds out: it delays capture in small steps until the wait wraps
// around, backs off by a margin, then holds that point against clock drift.
// It stops whenever the reports show shifting capture can't help, such as a
// browser that decodes on a clock of its own.
type phaseAlign struct {
	last      time.Time
	state     phaseState
	retryAt   time.Time
	settling  bool    // the last nudge may not show in the next report
	wait      float64 // previous report's wait, ms
	seekFrom  float64 // wait when seeking began
	shifted   float64 // total shift while seeking
	edge      float64 // shortest wait that still makes a refresh
	extra     float64 // margin added after slipping past the edge
	slips     int
	lastSlip  time.Time
	unsteady  int
	pendingMs float64 // not yet taken by the pipeline
}

type phaseState int

const (
	phaseIdle phaseState = iota
	phaseSeek
	phaseHold
)

const (
	phaseStep   = 1.5 // ms; the most one report may shift capture
	phaseMargin = 1.5 // ms kept clear of the edge, plus the arrival spread
	phaseStale  = 2 * time.Second
	phaseRetry  = 30 * time.Second
)

// phaseReport covers a fraction of a second of presented frames; times are
// in ms.
type phaseReport struct {
	Period float64 // display refresh interval
	Frames int
	Span   float64 // time the frames cover
	Wait   float64 // median time from ready to displayed
	Spread float64 // 90th percentile deviation from the typical phase
}

func parsePhaseReport(msg []byte) (phaseReport, bool) {
	var m struct{ Vsync *phaseReport }
	if json.Unmarshal(msg, &m) != nil || m.Vsync == nil {
		return phaseReport{}, false
	}
	return *m.Vsync, true
}

func (a *phaseAlign) stop(now time.Time) {
	*a = phaseAlign{last: now, retryAt: now.Add(phaseRetry)}
}

// usable reports whether the stream has a fixed phase against the display:
// steady frames, a whole number of refreshes apart, arriving consistently.
func (r phaseReport) usable(interval float64) bool {
	if r.Period < 2 || r.Period > 100 || r.Span <= 0 || r.Frames < 5 || r.Wait <= 0 || r.Wait > 1000 || r.Spread < 0 {
		return false
	}
	n := math.Round(interval / r.Period)
	return n >= 1 && math.Abs(interval/(n*r.Period)-1) < 0.003 &&
		float64(r.Frames)*interval > 0.8*r.Span && r.Spread < r.Period/6
}

func (a *phaseAlign) observe(now time.Time, r phaseReport, interval time.Duration) {
	if now.Sub(a.last) > phaseStale {
		*a = phaseAlign{retryAt: a.retryAt}
	}
	a.last = now
	if now.Before(a.retryAt) {
		return
	}
	if !r.usable(float64(interval) / float64(time.Millisecond)) {
		// Ride out a hiccup, but don't act on it.
		if a.unsteady++; a.unsteady >= 4 {
			*a = phaseAlign{last: now}
		}
		return
	}
	a.unsteady = 0
	if a.settling {
		a.settling = false
		return
	}
	prev := a.wait
	a.wait = r.Wait
	switch a.state {
	case phaseIdle:
		a.state, a.seekFrom, a.shifted = phaseSeek, r.Wait, 0
		a.nudge(phaseStep)
	case phaseSeek:
		if r.Wait-prev > r.Period/2 {
			// Just missed a refresh: the edge is within the last step.
			a.state, a.edge = phaseHold, prev-phaseStep/2
			a.hold(now, r)
			return
		}
		// Frames that ignore the shift are clocked by the content.
		moved := a.seekFrom - r.Wait
		if a.shifted >= 3*phaseStep && moved < a.shifted/3 || a.shifted > 1.5*r.Period {
			a.stop(now)
			return
		}
		a.nudge(phaseStep)
	case phaseHold:
		a.hold(now, r)
	}
}

func (a *phaseAlign) hold(now time.Time, r phaseReport) {
	margin := phaseMargin + 1.5*r.Spread + a.extra
	if margin > r.Period/2 {
		a.stop(now)
		return
	}
	err := r.Wait - (a.edge + margin)
	if err > r.Period/2 {
		err -= r.Period // missed the refresh: arrive earlier
		if !a.lastSlip.IsZero() && now.Sub(a.lastSlip) < 10*time.Second {
			a.extra++
		}
		if a.slips++; a.slips > 1 {
			a.lastSlip = now
		}
	}
	if math.Abs(err) > 0.5 {
		a.nudge(min(max(err*0.6, -phaseStep), phaseStep))
	}
}

func (a *phaseAlign) nudge(ms float64) {
	a.pendingMs += ms
	a.shifted += ms
	a.settling = true
}

// phaseNudge returns how far to move the capture clock, once per report.
func (p *pipeline) phaseNudge() time.Duration {
	p.viewersMu.Lock()
	defer p.viewersMu.Unlock()
	alone := len(p.viewers) == 1
	var d time.Duration
	for s := range p.viewers {
		s.reportMu.Lock()
		if !alone {
			s.phase = phaseAlign{}
		}
		d = time.Duration(s.phase.pendingMs * float64(time.Millisecond))
		s.phase.pendingMs = 0
		s.reportMu.Unlock()
	}
	return d
}
