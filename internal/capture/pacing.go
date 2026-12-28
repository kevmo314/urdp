//go:build windows || darwin

package capture

import (
	"sync"
	"time"
)

// framePacer limits acquisition from a native queue that keeps the newest
// frame (WGC, DXGI or ScreenCaptureKit). Only actual updates advance it.
type framePacer struct {
	interval time.Duration
	next     time.Time
}

func (p *framePacer) reset(interval time.Duration) bool {
	*p = framePacer{interval: interval}
	return interval > 0
}

// Enter the native wait slightly early so a display at the requested rate
// wakes us directly. Bounds is also read by the input path during the sleep.
func (p *framePacer) wait(mu *sync.Mutex, budget time.Duration) time.Duration {
	if budget <= 0 || p.next.IsZero() {
		return budget
	}
	early := time.Until(p.next) - min(2*time.Millisecond, p.interval/8)
	if early <= 0 {
		return budget
	}
	mu.Unlock()
	start := time.Now()
	time.Sleep(min(early, budget))
	mu.Lock()
	return max(0, budget-time.Since(start))
}

func (p *framePacer) advance(stamp, now time.Time) {
	if p.interval <= 0 {
		return
	}
	if stamp.After(now) || now.Sub(stamp) > p.interval {
		stamp = now
	}
	if p.next.IsZero() || stamp.Sub(p.next) >= p.interval {
		p.next = stamp
	}
	p.next = p.next.Add(p.interval)
}
