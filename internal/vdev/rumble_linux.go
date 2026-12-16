package vdev

/*
#include <linux/uinput.h>
#include <sys/ioctl.h>
#include <unistd.h>
#include <errno.h>

// Complete the synchronous kernel handshake before forwarding anything
// to the network. FF effects are uploaded separately from playback.
struct pad_feedback {
	int type, id, value;
	unsigned short strong, weak, length, delay;
};
static int read_feedback(int fd, struct pad_feedback *out) {
	struct input_event e;
	if (read(fd, &e, sizeof e) != sizeof e) return -errno;
	if (e.type == EV_FF) {
		out->type = EV_FF;
		out->id = e.code;
		out->value = e.value;
	} else if (e.type == EV_UINPUT && e.code == UI_FF_UPLOAD) {
		struct uinput_ff_upload u = { .request_id = e.value };
		if (ioctl(fd, UI_BEGIN_FF_UPLOAD, &u) < 0) return -errno;
		u.retval = u.effect.type == FF_RUMBLE ? 0 : -EINVAL;
		if (ioctl(fd, UI_END_FF_UPLOAD, &u) < 0) return -errno;
		if (u.retval) return 0;
		out->type = UI_FF_UPLOAD;
		out->id = u.effect.id;
		out->strong = u.effect.u.rumble.strong_magnitude;
		out->weak = u.effect.u.rumble.weak_magnitude;
		out->length = u.effect.replay.length;
		out->delay = u.effect.replay.delay;
	} else if (e.type == EV_UINPUT && e.code == UI_FF_ERASE) {
		struct uinput_ff_erase r = { .request_id = e.value };
		if (ioctl(fd, UI_BEGIN_FF_ERASE, &r) < 0) return -errno;
		r.retval = 0;
		if (ioctl(fd, UI_END_FF_ERASE, &r) < 0) return -errno;
		out->type = UI_FF_ERASE;
		out->id = r.effect_id;
	}
	return 0;
}
*/
import "C"

import (
	"time"

	"golang.org/x/sys/unix"
)

type rumbleEffect struct {
	Rumble
	delay, length time.Duration
	start         time.Time
	repeats       int
}

type rumbleMixer struct {
	effects [16]rumbleEffect
	gain    int
}

func (m *rumbleMixer) update(ev C.struct_pad_feedback, now time.Time) {
	id := int(ev.id)
	if ev._type == C.EV_FF && id == C.FF_GAIN {
		m.gain = min(65535, max(0, int(ev.value)))
		return
	}
	if id < 0 || id >= len(m.effects) {
		return
	}
	e := &m.effects[id]
	switch ev._type {
	case C.UI_FF_UPLOAD:
		e.Rumble = Rumble{uint16(ev.strong), uint16(ev.weak)}
		e.delay = time.Duration(ev.delay) * time.Millisecond
		e.length = time.Duration(ev.length) * time.Millisecond
	case C.UI_FF_ERASE:
		*e = rumbleEffect{}
	case C.EV_FF:
		e.start, e.repeats = now, int(ev.value)
	}
}

// Mix overlapping effects and return the next time a motor may change.
func (m *rumbleMixer) sample(now time.Time) (Rumble, time.Duration) {
	var strong, weak uint64
	wait := 100 * time.Millisecond
	for i := range m.effects {
		e := &m.effects[i]
		if e.repeats <= 0 {
			continue
		}
		elapsed := now.Sub(e.start)
		if e.length > 0 {
			cycle := e.delay + e.length
			if elapsed/cycle >= time.Duration(e.repeats) {
				e.repeats = 0
				continue
			}
			elapsed %= cycle
			wait = min(wait, cycle-elapsed)
		}
		if elapsed < e.delay {
			wait = min(wait, e.delay-elapsed)
			continue
		}
		strong += uint64(e.Strong)
		weak += uint64(e.Weak)
	}
	scale := func(v uint64) uint16 { return uint16(min(65535, v*uint64(m.gain)/65535)) }
	return Rumble{scale(strong), scale(weak)}, wait
}

func (g *uinputGamepad) Rumble() <-chan Rumble { return g.feedback }

func (g *uinputGamepad) readFeedback() {
	defer close(g.done)
	defer close(g.feedback)
	fds := []unix.PollFd{{Fd: int32(g.fd), Events: unix.POLLIN}}
	m := rumbleMixer{gain: 65535}
	var last Rumble
	var sent time.Time
	for {
		select {
		case <-g.stop:
			return
		default:
		}
		now := time.Now()
		r, wait := m.sample(now)
		// Refresh sustained effects so clients can stop safely on link loss.
		if r != last || (r != (Rumble{}) && now.Sub(sent) >= 250*time.Millisecond) {
			select {
			case g.feedback <- r:
			default:
				// Never block an upload behind a slow viewer. Keep the newest state.
				select {
				case <-g.feedback:
				default:
				}
				g.feedback <- r
			}
			last, sent = r, now
		}
		n, err := unix.Poll(fds, int((wait+time.Millisecond-1)/time.Millisecond))
		if err == unix.EINTR || n == 0 {
			continue
		}
		if err != nil || fds[0].Revents&unix.POLLIN == 0 {
			return
		}
		var ev C.struct_pad_feedback
		if rc := C.read_feedback(C.int(g.fd), &ev); rc < 0 {
			if rc == -C.EAGAIN || rc == -C.EINTR {
				continue
			}
			return
		}
		m.update(ev, time.Now())
	}
}
