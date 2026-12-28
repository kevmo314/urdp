package server

import (
	"github.com/pion/webrtc/v4"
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

// channelConn sends over an unreliable data channel.
type channelConn struct{ dc *webrtc.DataChannel }

func (c channelConn) Send(b []byte) error { return c.dc.Send(b) }
func (c channelConn) Backlog() int        { return int(c.dc.BufferedAmount()) }
func (c channelConn) Close() error        { return c.dc.Close() }

// linkMinCwnd keeps SCTP's own congestion window, which halves on any loss,
// out of the way: frameLink's estimator controls the rate, and maxBacklog
// bounds what's outstanding.
const linkMinCwnd = 4 << 20

// attachChannel makes dc carry the link, unless another channel does: a
// second one is closed and must not disturb the first.
func (l *frameLink) attachChannel(dc *webrtc.DataChannel) {
	conn := channelConn{dc}
	owns := func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.conn == conn
	}
	dc.OnMessage(func(m webrtc.DataChannelMessage) {
		if owns() {
			_ = l.receive(m.Data)
		}
	})
	dc.OnClose(func() {
		if owns() {
			l.close()
		}
	})
	dc.OnOpen(func() {
		// Even at the smallest admission budget, this crossing frees room.
		dc.SetBufferedAmountLowThreshold(64 << 10)
		dc.OnBufferedAmountLow(l.notify)
		if !l.attach(conn) {
			_ = dc.Close()
		}
	})
}
