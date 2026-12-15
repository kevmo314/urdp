package server

import (
	"testing"
	"time"

	"github.com/pion/interceptor/pkg/rtpfb"
	"github.com/pion/rtcp"
)

func TestMediaDelivery(t *testing.T) {
	d := deliveryMonitor{video: 1}
	send, recv := time.Unix(1800000000, 0), time.Time{}.Add(time.Hour)
	// Only media should count, and a skipped TWCC feedback range isn't loss.
	for i := 0; i <= 30; i++ {
		offset := time.Duration(i) * 50 * time.Millisecond
		delay := 10 * time.Millisecond
		if i == 5 || i >= 10 && i < 21 {
			delay += 100 * time.Millisecond
		}
		media := rtpfb.PacketReport{IsTWCC: true, SSRC: 1, Size: 1000, Arrived: true, Departure: send.Add(offset), Arrival: recv.Add(offset + delay), TWCCSequenceNumber: uint16(i)}
		fec := media
		fec.SSRC = 2
		media.Arrived = i != 2 && i != 3
		d.observe(rtpfb.Report{Arrival: send.Add(offset + 250*time.Millisecond), PacketReports: []rtpfb.PacketReport{media, fec}},
			[]rtcp.Packet{&rtcp.TransportLayerCC{BaseSequenceNumber: 3, PacketStatusCount: 1}})
		s := d.snapshot()
		switch i {
		case 10:
			if s.queue != 0 || s.loss != 1.0/9 || s.bps != 106666 {
				t.Fatalf("transient stall: %+v", s)
			}
		case 20:
			if s.queue != 100*time.Millisecond || s.bps != 160000 {
				t.Fatalf("sustained queue: %+v", s)
			}
		case 30:
			if s.queue != 0 || s.bps > 160000 {
				t.Fatalf("queue not drained: %+v", s)
			}
		}
	}
}

func TestRecoverAfterFeedbackStall(t *testing.T) {
	r := newRateControl(500000, 20000000)
	r.update(500000, 2000000, true, 0)
	now := time.Unix(1000, 0)
	for range 16 {
		now = now.Add(500 * time.Millisecond)
		s := deliverySample{at: now, bps: r.cap * 8 / 10, packets: 30}
		n := r.withDelivery(now, s, 500000, s.bps, false, 0)
		if got := r.withDelivery(now, s, 500000, s.bps, false, 0); got != n {
			t.Fatal("reused feedback")
		}
	}
	if r.cap < 2500000 {
		t.Fatalf("stalled at %d", r.cap)
	}
	now = now.Add(500 * time.Millisecond)
	s := deliverySample{at: now, bps: 1100000, packets: 60, queue: 90 * time.Millisecond}
	if got := r.withDelivery(now, s, 700000, 2000000, true, 0); got != 935000 {
		t.Fatalf("failed to back off: %d", got)
	}
	now = now.Add(500 * time.Millisecond)
	s.at = now
	s.queue = 0
	s.loss = 0.12
	if got := r.withDelivery(now, s, 500000, 900000, false, 0); got >= 935000 {
		t.Fatalf("ignored loss: %d", got)
	}
}
