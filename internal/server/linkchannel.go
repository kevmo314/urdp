package server

import (
	"errors"
	"slices"
	"sync/atomic"

	"github.com/pion/webrtc/v4"

	"github.com/kevmo314/urdp/internal/encoder"
)

// transportChannel is the ?transport= value for video in an unreliable data
// channel.
const transportChannel = "dc"

// videoChannelLabel names the data channel that carries a frameLink.
const videoChannelLabel = "video"

// linkAnswer tells the viewer how to decode its link.
type linkAnswer struct {
	Codec string `json:"codec"`
}

// linkCodec picks what a frameLink viewer gets: what it asked for, else VP9
// for its keyframe-free recovery, else the usual preference.
func (s *Server) linkCodec(requested string, decodes []string) (encoder.Codec, error) {
	available := encoder.Codecs(s.cfg.Encoder)
	prefs := append([]encoder.Codec{encoder.VP9}, s.cfg.Codecs...)
	if c, err := encoder.ParseCodec(requested); err == nil {
		prefs = append([]encoder.Codec{c}, prefs...)
	}
	for _, c := range prefs {
		if slices.Contains(available, c) && slices.Contains(decodes, string(c)) {
			return c, nil
		}
	}
	return "", errors.New("no video codec in common for WebCodecs")
}

// channelConn sends over an unreliable data channel.
type channelConn struct{ dc *webrtc.DataChannel }

func (c channelConn) Send(b []byte) error { return c.dc.Send(b) }
func (c channelConn) Backlog() int        { return int(c.dc.BufferedAmount()) }
func (c channelConn) Close() error        { return c.dc.Close() }

// linkMinCwnd keeps SCTP's own congestion window, which halves on any loss,
// out of the way: frameLink's estimator controls the rate, and maxBacklog
// bounds what's outstanding.
const linkMinCwnd = 4 << 20

func (l *frameLink) attachChannel(dc *webrtc.DataChannel) {
	var mine atomic.Bool // a second channel must not disturb the first
	dc.OnMessage(func(m webrtc.DataChannelMessage) {
		if mine.Load() {
			_ = l.receive(m.Data)
		}
	})
	dc.OnClose(func() {
		if mine.Load() {
			l.close()
		}
	})
	dc.OnOpen(func() {
		if mine.Store(true); !l.connect(channelConn{dc}) {
			mine.Store(false)
			_ = dc.Close()
		}
	})
}
