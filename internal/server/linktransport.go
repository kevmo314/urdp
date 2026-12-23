package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pion/webrtc/v4"
	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
	"github.com/quic-go/webtransport-go"

	"github.com/kevmo314/urdp/internal/encoder"
)

// Transports for a frameLink, as asked for with ?transport=.
const (
	transportQUIC    = "wt" // WebTransport datagrams
	transportChannel = "dc" // an unreliable WebRTC data channel
)

// videoChannelLabel names the data channel that carries a frameLink.
const videoChannelLabel = "video"

// linkRequest is a viewer's offer to receive video through a frameLink.
type linkRequest struct {
	transport string
	decodes   []string // codec names its WebCodecs decoder supports
	host      string   // the Host the page's API request was made to
	local     net.Addr // the address it arrived on
}

// linkAnswer tells the viewer how to open its link.
type linkAnswer struct {
	Codec string `json:"codec"`
	// WebTransport only. Hash is the SHA-256 of the server's certificate,
	// which the viewer trusts because it came through the page's own origin.
	Port  int    `json:"port,omitempty"`
	Host  string `json:"host,omitempty"` // for a page on localhost
	Hash  string `json:"hash,omitempty"`
	Token string `json:"token,omitempty"`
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
func (c channelConn) Window() (int, time.Duration) {
	return 0, 0 // see linkMinCwnd
}
func (c channelConn) Close() error { return c.dc.Close() }

// linkMinCwnd keeps SCTP's own congestion window, which halves on any loss,
// out of the way: frameLink's estimator controls the rate instead.
const linkMinCwnd = 4 << 20

func (l *frameLink) attachChannel(dc *webrtc.DataChannel) {
	dc.OnOpen(func() {
		if !l.connect(channelConn{dc}) {
			_ = dc.Close()
		}
	})
	dc.OnMessage(func(m webrtc.DataChannelMessage) { _ = l.receive(m.Data) })
	dc.OnClose(l.close)
}

// quicConn sends WebTransport datagrams.
type quicConn struct {
	sess *webtransport.Session
	conn *quic.Conn
}

func (c quicConn) Send(b []byte) error { return c.sess.SendDatagram(b) }
func (c quicConn) Close() error        { return c.sess.CloseWithError(0, "") }
func (c quicConn) Window() (int, time.Duration) {
	st := c.conn.ConnectionStats()
	return int(st.CongestionWindow), st.SmoothedRTT
}

// linkServer accepts WebTransport sessions. Its UDP port opens when a
// viewer first asks for one.
type linkServer struct {
	allowed func(*http.Request) bool

	mu      sync.Mutex
	srv     *webtransport.Server
	port    int
	cert    *tls.Certificate
	issued  time.Time
	tickets map[string]linkTicket
}

type linkTicket struct {
	link    *frameLink
	host    string
	expires time.Time
}

const (
	// Browsers accept a certificate by hash only if it's valid for at most
	// two weeks.
	certValidity = 13 * 24 * time.Hour
	certRenewal  = 24 * time.Hour
)

// issue opens the listener if needed and returns a single-use ticket for l.
func (s *linkServer) issue(addr string, dscp int, l *frameLink, host string) (*linkAnswer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if s.cert == nil || now.Sub(s.issued) > certRenewal {
		cert, err := newLinkCertificate(now)
		if err != nil {
			return nil, err
		}
		s.cert, s.issued = cert, now
	}
	if s.srv == nil {
		if err := s.listen(addr, dscp); err != nil {
			return nil, fmt.Errorf("WebTransport: %w", err)
		}
	}
	for token, t := range s.tickets {
		if now.After(t.expires) {
			delete(s.tickets, token)
		}
	}
	token := rand.Text()
	s.tickets[token] = linkTicket{l, host, now.Add(connectTimeout)}
	hash := sha256.Sum256(s.cert.Certificate[0])
	return &linkAnswer{Port: s.port, Hash: base64.StdEncoding.EncodeToString(hash[:]), Token: token}, nil
}

// listen starts serving. s.mu is held.
func (s *linkServer) listen(addr string, dscp int) error {
	udp, err := net.ListenPacket("udp", addr)
	if err != nil {
		return err
	}
	pc := udp
	if c, ok := udp.(*net.UDPConn); ok && dscp > 0 {
		pc = markQUIC(c, dscp)
	}
	type connKey struct{}
	mux := http.NewServeMux()
	h3 := &http3.Server{
		Handler:    mux,
		QUICConfig: &quic.Config{EnableDatagrams: true, MaxIdleTimeout: 10 * time.Second, KeepAlivePeriod: 3 * time.Second},
		TLSConfig: http3.ConfigureTLSConfig(&tls.Config{GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.cert, nil
		}}),
		ConnContext: func(ctx context.Context, c *quic.Conn) context.Context {
			return context.WithValue(ctx, connKey{}, c)
		},
	}
	webtransport.ConfigureHTTP3Server(h3)
	// The ticket check below is stricter than the default origin check,
	// which would insist on the page's port being this one.
	srv := &webtransport.Server{H3: h3, CheckOrigin: func(*http.Request) bool { return true }}
	mux.HandleFunc("/wt", func(w http.ResponseWriter, r *http.Request) {
		link := s.redeem(r)
		if link == nil {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		sess, err := srv.Upgrade(w, r)
		if err != nil {
			http.Error(w, "WebTransport required", http.StatusBadRequest)
			return
		}
		conn, _ := r.Context().Value(connKey{}).(*quic.Conn)
		if conn == nil || !link.connect(quicConn{sess, conn}) {
			_ = sess.CloseWithError(1, "stream ended")
			return
		}
		defer link.close()
		for {
			b, err := sess.ReceiveDatagram(sess.Context())
			if err != nil {
				return
			}
			_ = link.receive(b)
		}
	})
	s.srv, s.port, s.tickets = srv, pc.LocalAddr().(*net.UDPAddr).Port, map[string]linkTicket{}
	go func() {
		_ = srv.Serve(pc)
		_ = pc.Close()
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.srv == srv {
			s.srv = nil // reopen for the next viewer
		}
	}()
	return nil
}

// redeem consumes the request's ticket. The session must come from a page
// on the host that the ticket was issued through.
func (s *linkServer) redeem(r *http.Request) *frameLink {
	if !s.allowed(r) {
		return nil
	}
	token := r.URL.Query().Get("token")
	s.mu.Lock()
	t, ok := s.tickets[token]
	delete(s.tickets, token)
	s.mu.Unlock()
	origin, err := url.Parse(r.Header.Get("Origin"))
	if !ok || time.Now().After(t.expires) || err != nil || !strings.EqualFold(origin.Host, t.host) {
		return nil
	}
	return t.link
}

func (s *linkServer) close() {
	s.mu.Lock()
	srv := s.srv
	s.srv = nil
	s.mu.Unlock()
	if srv != nil {
		_ = srv.Close()
	}
}

func newLinkCertificate(now time.Time) (*tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return nil, err
	}
	// Backdated a little for viewers whose clock is behind.
	from := now.Add(-time.Hour)
	tmpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "urdp"},
		NotBefore: from, NotAfter: from.Add(certValidity),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		return nil, err
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}
