package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
	"github.com/quic-go/quic-go"
	"github.com/quic-go/webtransport-go"
)

// offerLink connects a viewer that wants video through transport.
func offerLink(t *testing.T, base, transport string, onVideo func([]byte)) *linkAnswer {
	t.Helper()
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	unordered, none := false, uint16(0)
	dc, err := pc.CreateDataChannel(videoChannelLabel, &webrtc.DataChannelInit{Ordered: &unordered, MaxRetransmits: &none})
	if err != nil {
		t.Fatal(err)
	}
	dc.OnMessage(func(m webrtc.DataChannelMessage) { onVideo(m.Data) })
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	<-gathered
	body, _ := json.Marshal(pc.LocalDescription())
	res, err := http.Post(base+"/api/offer?codec=h264&decodes=H264&transport="+transport, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	var answer struct {
		webrtc.SessionDescription
		Link *linkAnswer
	}
	if err := json.Unmarshal(b, &answer); err != nil || answer.Link == nil {
		t.Fatalf("status %d: %s", res.StatusCode, b)
	}
	if err := pc.SetRemoteDescription(answer.SessionDescription); err != nil {
		t.Fatal(err)
	}
	return answer.Link
}

func TestLinkDataChannel(t *testing.T) {
	_, ts := newTestServer(t, &fakeInjector{})
	got := make(chan []byte, 1)
	answer := offerLink(t, ts.URL, transportChannel, func(b []byte) {
		select {
		case got <- b:
		default:
		}
	})
	if answer.Codec != "H264" || answer.Token != "" {
		t.Errorf("answer %+v", answer)
	}
	select {
	case b := <-got:
		if len(b) <= linkHeader || b[0] != msgFrame || b[1] != 1 {
			t.Errorf("first datagram % x", b[:min(len(b), linkHeader)])
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no video")
	}
}

func TestLinkWebTransport(t *testing.T) {
	s, ts := newTestServer(t, &fakeInjector{}, func(c *Config) { c.LinkAddr, c.DSCP = "127.0.0.1:0", DefaultDSCP })
	t.Cleanup(s.links.close)
	answer := offerLink(t, ts.URL, transportQUIC, func([]byte) { t.Error("video on the data channel") })

	dial := func(token, origin string) (*webtransport.Session, error) {
		d := webtransport.Transport{
			// As a browser does with serverCertificateHashes.
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true, VerifyConnection: func(st tls.ConnectionState) error {
				leaf := st.PeerCertificates[0]
				if leaf.NotAfter.Sub(leaf.NotBefore) > 14*24*time.Hour {
					return errors.New("valid for too long")
				}
				if h := sha256.Sum256(leaf.Raw); base64.StdEncoding.EncodeToString(h[:]) != answer.Hash {
					return errors.New("unexpected certificate")
				}
				return nil
			}},
			QUICConfig: &quic.Config{EnableDatagrams: true, EnableStreamResetPartialDelivery: true},
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, sess, err := d.Dial(ctx, fmt.Sprintf("https://127.0.0.1:%d/wt?token=%s", answer.Port, url.QueryEscape(token)), http.Header{"Origin": {origin}})
		return sess, err
	}
	if _, err := dial("guess", ts.URL); err == nil {
		t.Error("accepted an unknown token")
	}
	sess, err := dial(answer.Token, ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	b, err := sess.ReceiveDatagram(ctx)
	if err != nil || len(b) <= linkHeader || b[0] != msgFrame {
		t.Fatalf("% x, %v", b[:min(len(b), linkHeader)], err)
	}
	if _, err := dial(answer.Token, ts.URL); err == nil {
		t.Error("accepted a token twice")
	}
	_ = sess.CloseWithError(0, "")
	// Leaving ends the stream and its pipeline.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		s.mu.Lock()
		n := len(s.pipelines) + len(s.streams)
		s.mu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("stream outlived its viewer")
		}
	}
	// Another site can't use a token, even one that leaked.
	answer = offerLink(t, ts.URL, transportQUIC, func([]byte) {})
	if _, err := dial(answer.Token, "http://evil.example.com"); err == nil {
		t.Error("accepted another origin")
	}
}

func TestLinkRequestErrors(t *testing.T) {
	s, _ := newTestServer(t, &fakeInjector{})
	if _, err := s.linkCodec("", []string{"H265x"}); err == nil {
		t.Error("chose a codec the viewer can't decode")
	}
	r, _ := http.NewRequest("POST", "/api/offer?transport=tcp", strings.NewReader("{}"))
	r.Host = "localhost"
	r.Header.Set("Content-Type", "application/json")
	w := &statusRecorder{header: http.Header{}}
	s.ServeHTTP(w, r)
	if w.status != http.StatusBadRequest {
		t.Errorf("unknown transport: status %d", w.status)
	}
}

type statusRecorder struct {
	header http.Header
	status int
}

func (r *statusRecorder) Header() http.Header         { return r.header }
func (r *statusRecorder) Write(b []byte) (int, error) { return len(b), nil }
func (r *statusRecorder) WriteHeader(s int)           { r.status = s }
