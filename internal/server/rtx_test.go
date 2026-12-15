package server

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"

	"github.com/kevmo314/urdp/internal/encoder"
)

// Offer different payload numbers from the server. NACK the first packet
// and check the actual repair SSRC, payload type and original sequence number.
func TestVideoRepair(t *testing.T) {
	for _, c := range videoCodecs {
		t.Run(string(c.codec), func(t *testing.T) { testVideoRepair(t, c, true, false) })
	}
	t.Run("loss-v2", func(t *testing.T) { testVideoRepair(t, lookupCodec(encoder.H264), true, true) })
	t.Run("plain-nack", func(t *testing.T) { testVideoRepair(t, lookupCodec(encoder.H264), false, false) })
}

func testVideoRepair(t *testing.T, c videoCodec, repair, useV2 bool) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	m := &webrtc.MediaEngine{}
	primary := webrtc.RTPCodecCapability{MimeType: c.mime, ClockRate: 90000, SDPFmtpLine: c.fmtp, RTCPFeedback: []webrtc.RTCPFeedback{{Type: "nack"}}}
	check(m.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: primary, PayloadType: 120}, webrtc.RTPCodecTypeVideo))
	if repair {
		check(m.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeRTX, ClockRate: 90000, SDPFmtpLine: "apt=120"}, PayloadType: 121}, webrtc.RTPCodecTypeVideo))
		check(m.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeFlexFEC03, ClockRate: 90000, SDPFmtpLine: "repair-window=10000000"}, PayloadType: 122}, webrtc.RTPCodecTypeVideo))
	}
	check(m.RegisterHeaderExtension(webrtc.RTPHeaderExtensionCapability{URI: "http://www.ietf.org/id/draft-holmer-rmcat-transport-wide-cc-extensions-01"}, webrtc.RTPCodecTypeVideo))
	var settings webrtc.SettingEngine
	// We NACK a packet that arrived. Plain NACK repeats its original SRTP
	// index, so the test receiver must allow that duplicate.
	settings.DisableSRTPReplayProtection(!repair)
	viewer, err := webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithSettingEngine(settings)).NewPeerConnection(webrtc.Configuration{})
	check(err)
	defer viewer.Close()
	_, err = viewer.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly})
	check(err)
	api, bwe, err := newAPI(Config{Encoder: encoder.Options{BitrateKbps: 5000}}, useV2)
	check(err)
	host, err := api.NewPeerConnection(webrtc.Configuration{})
	check(err)
	defer host.Close()
	track, err := webrtc.NewTrackLocalStaticRTP(primary, "screen", "test")
	check(err)
	sender, err := host.AddTrack(track)
	check(err)
	go readRTCP(sender, nil)
	result := make(chan bool, 1)
	viewer.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		var first *rtp.Packet
		for {
			p, attr, err := remote.ReadRTP()
			if err != nil {
				return
			}
			if p.PayloadType != 120 {
				continue
			}
			if first == nil {
				first = p
				_ = viewer.WriteRTCP([]rtcp.Packet{&rtcp.TransportLayerNack{SenderSSRC: 42, MediaSSRC: p.SSRC, Nacks: []rtcp.NackPair{{PacketID: p.SequenceNumber}}}})
			} else if p.SequenceNumber == first.SequenceNumber {
				pt := attr.Get(webrtc.AttributeRtxPayloadType)
				ssrc, _ := attr.Get(webrtc.AttributeRtxSsrc).(uint32)
				ok := pt == nil
				if repair {
					ok = pt == byte(121) && ssrc != 0 && ssrc != first.SSRC
				}
				result <- ok && bytes.Equal(p.Payload, first.Payload)
				return
			}
		}
	})
	offer, err := viewer.CreateOffer(nil)
	check(err)
	done := webrtc.GatheringCompletePromise(viewer)
	check(viewer.SetLocalDescription(offer))
	<-done
	check(host.SetRemoteDescription(*viewer.LocalDescription()))
	answer, err := host.CreateAnswer(nil)
	check(err)
	done = webrtc.GatheringCompletePromise(host)
	check(host.SetLocalDescription(answer))
	<-done
	for _, line := range []string{"a=fmtp:121 apt=120", "a=ssrc-group:FID ", "a=ssrc-group:FEC-FR "} {
		if strings.Contains(answer.SDP, line) != repair {
			t.Fatalf("unexpected negotiation for %s: %s", line, answer.SDP)
		}
	}
	check(viewer.SetRemoteDescription(*host.LocalDescription()))
	tick := time.NewTicker(15 * time.Millisecond)
	defer tick.Stop()
	timeout := time.After(5 * time.Second)
	for seq := uint16(1); ; seq++ {
		select {
		case ok := <-result:
			stats := bwe().GetStats()
			for _, key := range []string{"flexFec", "rtx"} {
				if stats[key+"Negotiated"] != repair || (stats[key+"PacketsSent"].(uint64) > 0) != repair {
					t.Fatalf("unexpected repair counters: %v", stats)
				}
			}
			if !ok {
				t.Fatal("wrong retransmission stream or payload")
			}
			return
		case <-timeout:
			t.Fatal("no retransmission")
		case <-tick.C:
			check(track.WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, Marker: true, SequenceNumber: seq, Timestamp: uint32(seq) * 1500}, Payload: []byte{1, 2, byte(seq)}}))
		}
	}
}
