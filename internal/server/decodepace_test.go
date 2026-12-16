package server

import (
	"testing"
	"time"
)

func TestDecodePace(t *testing.T) {
	const slow = `{"video":{"fps":31,"received":60,"decode":30,"jitbuf":350}}`
	const quick = `{"video":{"fps":26,"received":26,"decode":4,"jitbuf":12}}`
	now := time.Now()
	s := new(session)
	p := &pipeline{viewers: map[*session]*viewerRate{s: nil}}
	p.opts.FPS = 60
	base := time.Second / 60
	observe := func(msg string) time.Duration {
		now = now.Add(time.Second)
		s.pace.observe(now, []byte(msg))
		return p.captureInterval(now)
	}
	for _, sample := range []string{
		`{"video":{"fps":60,"received":60,"decode":4,"jitbuf":210}}`,
		`{"video":{"fps":30,"received":60,"decode":3,"jitbuf":230}}`,
		`{"video":{"fps":30,"received":60,"decode":30,"jitbuf":20}}`,
		`{"video":{"fps":30,"decode":30,"jitbuf":150}}`,
	} {
		for range 3 {
			if observe(sample) != base {
				t.Fatalf("unexpected slowdown with %s", sample)
			}
		}
	}
	if observe(slow) != base || observe(slow) != 39*time.Millisecond {
		t.Fatal("expected headroom only after sustained overload")
	}
	other := new(session)
	p.viewers[other] = nil
	if p.captureInterval(now) != base {
		t.Fatal("slowed another viewer")
	}
	delete(p.viewers, other)
	if p.captureInterval(now.Add(5*time.Second)) != base {
		t.Fatal("stale stats limited capture")
	}
	for range 20 {
		observe(quick)
	}
	if p.captureInterval(now) != base {
		t.Fatal("did not recover after decode sped up")
	}
}
