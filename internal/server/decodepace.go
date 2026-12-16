package server

import (
	"encoding/json"
	"time"
)

// A software decoder can accumulate seconds of old frames on an otherwise
// healthy link. Only pace a lone viewer that reports both slow decoding
// and a backlog. Never reduce another viewer's frame rate.
type decodePace struct {
	last       time.Time
	interval   time.Duration
	slow, fast int
}

func (d *decodePace) observe(now time.Time, msg []byte) {
	var report struct {
		Video struct{ FPS, Received, Decode, Jitbuf float64 }
	}
	if json.Unmarshal(msg, &report) != nil {
		return
	}
	v := report.Video
	if now.Sub(d.last) > 4*time.Second {
		*d = decodePace{}
	}
	if v.Decode <= 0 || v.Received <= 0 || v.FPS <= 0 {
		return
	}
	d.last = now
	// Decode is in ms per frame. Allow headroom to drain queued frames.
	if v.Jitbuf > 100 && v.Received > v.FPS*1.12 && v.Decode*v.Received > 1000 {
		d.slow++
		d.fast = 0
		if d.slow >= 2 {
			d.interval = max(d.interval, time.Duration(min(100., v.Decode*1.3)*float64(time.Millisecond)))
		}
		return
	}
	d.slow = 0
	if d.interval > 0 && v.Jitbuf < 50 && v.Decode*float64(time.Millisecond) < float64(d.interval)*0.55 {
		d.fast++
		if d.fast >= 5 {
			d.interval = time.Duration(float64(d.interval) * 0.8)
			d.fast = 0
		}
	} else {
		d.fast = 0
	}
}

func (p *pipeline) captureInterval(now time.Time) time.Duration {
	base := time.Second / time.Duration(p.opts.FPS)
	p.viewersMu.Lock()
	defer p.viewersMu.Unlock()
	if len(p.viewers) == 1 {
		for s := range p.viewers {
			s.reportMu.Lock()
			defer s.reportMu.Unlock()
			if now.Sub(s.pace.last) < 4*time.Second {
				return max(base, s.pace.interval)
			}
		}
	}
	return base
}
