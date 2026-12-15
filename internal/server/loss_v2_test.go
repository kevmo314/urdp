package server

import (
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/rtpfb"
	"github.com/pion/rtcp"
	"github.com/pion/transport/v5/packetio"
)

func TestRepairFeedbackRouting(t *testing.T) {
	var r feedbackRouter
	video := r.newBuffer(packetio.RTCPBufferPacket, 1).(*feedbackBuffer)
	repair := r.newBuffer(packetio.RTCPBufferPacket, 2).(*feedbackBuffer)
	r.setVideo(1)
	for _, format := range []uint8{rtcp.FormatTCC, rtcp.FormatTLN} {
		h := rtcp.Header{Type: rtcp.TypeTransportSpecificFeedback, Count: format}
		p, err := h.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if _, err = repair.Write(p); err != nil {
			t.Fatal(err)
		}
	}
	if video.Count() != 1 || repair.Count() != 1 {
		t.Fatalf("video=%d repair=%d", video.Count(), repair.Count())
	}
	var buf [64]byte
	n, err := video.Read(buf[:])
	var h rtcp.Header
	if err != nil || h.Unmarshal(buf[:n]) != nil || h.Count != rtcp.FormatTCC {
		t.Fatalf("wrong video feedback: %v %v", h, err)
	}
}

func TestLossV2Feedback(t *testing.T) {
	v, err := newLossV2(5_000_000)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Unix(100, 0)
	for i := range 5 {
		ts := start.Add(time.Duration(i) * 250 * time.Millisecond)
		base := uint16(65535 + 4*i)
		report := rtpfb.Report{Arrival: ts.Add(time.Second), RTT: time.Millisecond}
		for j := range 4 {
			// First packet is outside the feedback range. Second is explicitly lost.
			report.PacketReports = append(report.PacketReports, rtpfb.PacketReport{
				IsTWCC: true, TWCCSequenceNumber: base + uint16(j) - 1, SequenceNumber: uint64(i*4 + j),
				Departure: ts, Arrival: ts.Add(time.Duration(4-j) * time.Millisecond), Arrived: j >= 2, Size: 1000,
			})
		}
		a := interceptor.Attributes{}
		a.Set(rtpfb.CCFBAttributesKey, report)
		if err := v.WriteRTCP([]rtcp.Packet{&rtcp.TransportLayerCC{BaseSequenceNumber: base, PacketStatusCount: 3}}, a); err != nil {
			t.Fatal(err)
		}
	}
	st := v.GetStats()
	if st["lossReady"] != true || st["averageLoss"].(float64) < 0.333 || st["averageLoss"].(float64) > 0.334 || v.GetTargetBitrate() != minBitrate {
		t.Fatalf("unexpected loss estimate %v", st)
	}
}

func TestTWCCClockWrap(t *testing.T) {
	var v lossV2
	period := (1 << 24) * 64 * time.Millisecond
	end := time.Time{}.Add(period)
	for _, delta := range []time.Duration{-time.Millisecond, time.Millisecond, -2 * time.Millisecond, 3 * time.Millisecond} {
		raw := time.Time{}.Add((period + delta) % period)
		if got := v.unwrap(raw); !got.Equal(end.Add(delta)) {
			t.Fatalf("got %v for offset %v", got, delta)
		}
	}
}
