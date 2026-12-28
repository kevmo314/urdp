// Package server serves the web client and negotiates WebRTC sessions
// that stream a capture source and accept input.
package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/cc"
	"github.com/pion/interceptor/pkg/gcc"
	"github.com/pion/interceptor/pkg/rtpfb"
	"github.com/pion/webrtc/v4"

	"github.com/kevmo314/urdp/internal/agent"
	"github.com/kevmo314/urdp/internal/audio"
	"github.com/kevmo314/urdp/internal/capture"
	"github.com/kevmo314/urdp/internal/encoder"
	"github.com/kevmo314/urdp/internal/input"
	"github.com/kevmo314/urdp/internal/settings"
	"github.com/kevmo314/urdp/internal/usbip"
	"github.com/kevmo314/urdp/internal/vdev"
)

type Config struct {
	WebFS    fs.FS
	Settings *settings.Store
	Encoder  encoder.Options
	// Codecs is the video codec preference when the viewer doesn't request
	// one; nil means DefaultCodecs.
	Codecs []encoder.Codec
	// AudioKbps is the Opus bitrate; 0 disables audio.
	AudioKbps int
	// ICEServers are passed to the peer connection (e.g. STUN for NAT).
	ICEServers []webrtc.ICEServer
	// AllowedHosts are hostnames (besides IPs and localhost) the server may
	// be reached by, e.g. "desktop.example.com". See allowedRequest.
	AllowedHosts []string
	// NAT1To1IPs advertises these IPs as host candidates, for hosts
	// behind 1:1 NAT (e.g. WSL2, containers).
	NAT1To1IPs []string
	// DSCP marks stream packets with this class on hosts that support it;
	// 0 leaves them unmarked. See DefaultDSCP.
	DSCP int
	// linkChannel tunes the peer connection to carry video in a data
	// channel.
	linkChannel bool
	videoFormat videoFormat
	// USB attaches viewers' WebUSB devices to this host (-usb); nil
	// disables USB passthrough.
	USB usbip.Attacher

	// Hooks for tests and alternative platforms; nil means the defaults.
	OpenSource   func(id string) (capture.Source, error)
	ListWindows  func() ([]capture.Window, error)
	ListDisplays func() ([]capture.Display, error)
	WindowIcon   func(id uint64, size int) (image.Image, error)
	NewInjector  func() (input.Injector, error)
	OpenAudio    func() (audio.Source, error)
	WatchCursor  func(context.Context, func(capture.Cursor)) error

	// Virtual devices fed by the viewer's microphone, webcam and gamepads.
	OpenMicrophone func() (vdev.Microphone, error)
	OpenCamera     func() (vdev.Camera, error)
	OpenGamepad    func() (vdev.Gamepad, error)
}

type Server struct {
	cfg Config
	mux *http.ServeMux

	mu        sync.Mutex
	pipelines map[string]*pipeline
	streams   map[string]*stream

	injOnce sync.Once
	inj     input.Injector

	cursorMu       sync.Mutex
	cursorStop     context.CancelFunc
	cursorDone     chan struct{}
	cursorPrevDone chan struct{}
	cursorCurrent  *capture.Cursor
	cursorSessions map[*session]bool
	companions     map[*companion]bool // also guarded by cursorMu

	audioOnce   sync.Once
	audioTracks *audioTracks
}

func New(cfg Config) (*Server, error) {
	if cfg.OpenSource == nil {
		cfg.OpenSource = capture.Open
	}
	if cfg.ListWindows == nil {
		cfg.ListWindows = capture.List
	}
	if cfg.OpenMicrophone == nil {
		cfg.OpenMicrophone = vdev.OpenMicrophone
	}
	if cfg.OpenCamera == nil {
		cfg.OpenCamera = vdev.OpenCamera
	}
	if cfg.OpenGamepad == nil {
		cfg.OpenGamepad = vdev.OpenGamepad
	}
	if cfg.ListDisplays == nil {
		cfg.ListDisplays = capture.Displays
	}
	if cfg.WindowIcon == nil {
		cfg.WindowIcon = capture.Icon
	}
	if cfg.NewInjector == nil {
		cfg.NewInjector = input.New
	}
	if cfg.WatchCursor == nil {
		cfg.WatchCursor = capture.WatchCursor
	}
	if cfg.OpenAudio == nil {
		cfg.OpenAudio = audio.Open
	}
	if cfg.Encoder.FPS <= 0 {
		cfg.Encoder.FPS = 60
	}

	if cfg.Codecs == nil {
		cfg.Codecs = DefaultCodecs
	}
	if cfg.Encoder.BitrateKbps <= 0 {
		cfg.Encoder.BitrateKbps = 20000
	}
	if _, _, err := newAPI(cfg, false); err != nil {
		return nil, err
	}
	s := &Server{cfg: cfg, mux: http.NewServeMux(), pipelines: map[string]*pipeline{}, streams: map[string]*stream{}}

	h := agent.Handler(agent.Deps{
		OpenSource:   cfg.OpenSource,
		ListWindows:  cfg.ListWindows,
		ListDisplays: cfg.ListDisplays,
		Injector:     s.injector,
	})
	// Per method, so the patterns don't conflict with "GET /".
	for _, m := range []string{"GET", "POST", "DELETE"} {
		s.mux.Handle(m+" /mcp", h)

	}
	s.mux.HandleFunc("GET /api/info", s.handleInfo)
	s.mux.HandleFunc("GET /api/settings", s.handleGetSettings)
	s.mux.HandleFunc("PUT /api/settings", s.handleUpdateSettings)
	s.mux.HandleFunc("GET /api/displays", s.handleDisplays)
	s.mux.HandleFunc("GET /api/windows", s.handleWindows)
	s.mux.HandleFunc("GET /api/windows/{id}/icon", s.handleIcon)
	s.mux.HandleFunc("POST /api/offer", s.handleOffer)
	s.mux.HandleFunc("POST /api/restart", s.handleRestart)
	s.mux.HandleFunc("GET /api/stats", s.handleStats)
	s.mux.HandleFunc("GET /api/streams", s.handleStreams)
	s.mux.HandleFunc("DELETE /api/streams/{id}", s.handleEndStream)
	if cfg.WebFS != nil {
		for path, mime := range map[string]string{
			"manifest.webmanifest": "application/manifest+json",
			"sw.js":                "text/javascript",
		} {
			s.mux.HandleFunc("GET /"+path, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", mime)
				http.ServeFileFS(w, r, cfg.WebFS, path)
			})
		}
		static := http.FileServerFS(cfg.WebFS)
		s.mux.Handle("GET /assets/", static)
		s.mux.HandleFunc("GET /controller", func(w http.ResponseWriter, r *http.Request) {
			http.ServeFileFS(w, r, cfg.WebFS, "controller.html")
		})
		s.mux.HandleFunc("GET /settings", func(w http.ResponseWriter, r *http.Request) {
			http.ServeFileFS(w, r, cfg.WebFS, "settings.html")
		})
		// Every other path is a source id rendered by the same page:
		// "/" is the desktop, "/0x1a00007" a window.
		s.mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
			http.ServeFileFS(w, r, cfg.WebFS, "index.html")
		})
	}
	return s, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.allowedRequest(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	s.mux.ServeHTTP(w, r)
}

// allowedRequest blocks other websites from driving the API through the
// viewer's browser: cross-site requests (CSRF) and DNS rebinding, where an
// attacker's hostname resolves to this server. Hosts must be an IP
// literal, localhost, or listed in Config.AllowedHosts.
func (s *Server) allowedRequest(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site == "cross-site" || site == "same-site" {
		return false
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if net.ParseIP(host) != nil || host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	return slices.Contains(s.cfg.AllowedHosts, strings.ToLower(host))
}

// newAPI builds a WebRTC API for one peer connection. It's per connection
// so the congestion controller's bandwidth estimator can be tied to it.
func newAPI(cfg Config, useV2 bool) (*webrtc.API, func() cc.BandwidthEstimator, error) {
	m := &webrtc.MediaEngine{}
	fb := []webrtc.RTCPFeedback{{Type: "nack"}, {Type: "nack", Parameter: "pli"}, {Type: "ccm", Parameter: "fir"}, {Type: "goog-remb"}, {Type: "transport-cc"}}
	for _, v := range videoCodecs {
		if v.codec == cfg.videoFormat.codec {
			v = cfg.videoFormat.rtp()
		}
		if err := m.RegisterCodec(webrtc.RTPCodecParameters{
			RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: v.mime, ClockRate: 90000, SDPFmtpLine: v.fmtp, RTCPFeedback: fb},
			PayloadType:        v.pt,
		}, webrtc.RTPCodecTypeVideo); err != nil {
			return nil, nil, err
		}
		// Each primary video PT reserves the next PT for RTX. Pion maps
		// both to the remote offer and retransmits on the FID repair SSRC.
		if err := m.RegisterCodec(webrtc.RTPCodecParameters{
			RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeRTX, ClockRate: 90000, SDPFmtpLine: fmt.Sprintf("apt=%d", v.pt)},
			PayloadType:        v.pt + 1,
		}, webrtc.RTPCodecTypeVideo); err != nil {
			return nil, nil, err
		}
	}
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2,
			SDPFmtpLine: "minptime=10;useinbandfec=1;stereo=1",
		},
		PayloadType: opusPayloadType,
	}, webrtc.RTPCodecTypeAudio); err != nil {
		return nil, nil, err
	}
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: redCapability, PayloadType: redPayloadType}, webrtc.RTPCodecTypeAudio); err != nil {
		return nil, nil, err
	}
	if err := m.RegisterHeaderExtension(webrtc.RTPHeaderExtensionCapability{URI: PlayoutDelayURI}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, nil, err
	}

	ir := &interceptor.Registry{}
	maxBps := cfg.Encoder.BitrateKbps * 1000
	feedback, err := rtpfb.NewInterceptor()
	if err != nil {
		return nil, nil, err
	}
	ir.Add(videoFeedbackFactory{feedback})
	router := &feedbackRouter{}
	pacer := newVideoPacer(maxBps)
	delivery := &deliveryMonitor{}
	delivery.link.capBps = maxBps
	gccFactory, err := cc.NewInterceptor(func() (cc.BandwidthEstimator, error) {
		if useV2 {
			estimator, err := newLossV2(maxBps)
			if err != nil {
				return nil, err
			}
			return &repairBWE{BandwidthEstimator: estimator, router: router, delivery: delivery, pacer: pacer}, nil
		}
		// Not GCC's own pacer, which would also delay retransmissions.
		estimator, err := gcc.NewSendSideBWE(
			gcc.SendSideBWEInitialBitrate(maxBps),
			gcc.SendSideBWEMinBitrate(minBitrate),
			gcc.SendSideBWEMaxBitrate(maxBps),
			gcc.SendSideBWEPacer(gcc.NewNoOpPacer()),
		)
		if err != nil {
			return nil, err
		}
		return &repairBWE{BandwidthEstimator: estimator, router: router, delivery: delivery, pacer: pacer}, nil
	})
	if err != nil {
		return nil, nil, err
	}
	var bwe cc.BandwidthEstimator
	gccFactory.OnNewPeerConnection(func(_ string, e cc.BandwidthEstimator) { bwe = e })
	ir.Add(gccFactory)
	// FlexFEC lets the viewer rebuild lost video packets without waiting
	// a round trip for a retransmission. frameFEC stamps transport-cc
	// on both media and repair packets before they enter GCC.
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeFlexFEC03, ClockRate: 90000, SDPFmtpLine: "repair-window=10000000"},
		PayloadType:        FlexFECPayloadType,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, nil, err
	}
	ir.Add(frameFECFactory{delivery})

	// The useful subset of RegisterDefaultInterceptors: retransmissions,
	// sender/receiver reports, and TWCC feedback for what the viewer sends
	// us. The default stats interceptor does per-packet work nobody reads.
	if err := webrtc.ConfigureNack(m, ir); err != nil {
		return nil, nil, err
	}
	if err := webrtc.ConfigureRTCPReports(ir); err != nil {
		return nil, nil, err
	}
	if err := webrtc.ConfigureTWCCSender(m, ir); err != nil {
		return nil, nil, err
	}
	// Without congestion control nothing would keep the pace up with the
	// encoder, and a data channel carries no RTP video.
	if !cfg.linkChannel && os.Getenv("URDP_NO_CC") == "" {
		ir.Add(pacer)
	}
	ir.Add(playoutDelayFactory{})

	se := peerSettings(cfg)
	se.BufferFactory = router.newBuffer
	api := webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(ir), webrtc.WithSettingEngine(se))
	return api, func() cc.BandwidthEstimator { return bwe }, nil
}

func peerSettings(cfg Config) webrtc.SettingEngine {
	se := webrtc.SettingEngine{}
	// Lets a browser on the same machine connect over loopback, which also
	// works across WSL2/VM boundaries where host-IP UDP is firewalled.
	se.SetIncludeLoopbackCandidate(true)
	// Notice dead viewers quickly so they stop consuming encoder and
	// bandwidth (defaults are 5s disconnected / 25s failed).
	se.SetICETimeouts(3*time.Second, 6*time.Second, time.Second)
	if len(cfg.NAT1To1IPs) > 0 {
		se.SetNAT1To1IPs(cfg.NAT1To1IPs, webrtc.ICECandidateTypeHost)
	}
	if canMark {
		// Without it pion uses its own network, with default sockets.
		if n, err := newMarkedNet(cfg.DSCP); err == nil {
			se.SetNet(n)
		}
	}
	if cfg.linkChannel {
		se.SetSCTPMinCwnd(linkMinCwnd)
	}
	return se
}

func (s *Server) handleWindows(w http.ResponseWriter, r *http.Request) {
	wins, err := s.cfg.ListWindows()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	type win struct {
		capture.Window
		Path string `json:"path"`
	}
	out := make([]win, 0, len(wins))
	for _, x := range wins {
		out = append(out, win{x, "/" + capture.FormatID(x.ID)})
	}
	writeJSON(w, out)
}

func (s *Server) handleInfo(w http.ResponseWriter, r *http.Request) {
	host, _ := os.Hostname()
	writeJSON(w, map[string]any{"hostname": host, "os": runtime.GOOS, "codecs": encoder.Codecs(s.cfg.Encoder)})
}

func (s *Server) handleDisplays(w http.ResponseWriter, r *http.Request) {
	ds, err := s.cfg.ListDisplays()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	type display struct {
		capture.Display
		Path string `json:"path"`
	}
	out := make([]display, 0, len(ds))
	for _, d := range ds {
		out = append(out, display{d, fmt.Sprintf("/display%d", d.Index)})
	}
	writeJSON(w, out)
}

// handleIcon serves a window's icon as PNG. ?size= picks the preferred
// edge length in pixels.
func (s *Server) handleIcon(w http.ResponseWriter, r *http.Request) {
	id, err := capture.ParseID(r.PathValue("id"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	size, err := strconv.Atoi(r.URL.Query().Get("size"))
	if err != nil || size <= 0 || size > 256 {
		size = 32
	}
	img, err := s.cfg.WindowIcon(id, size)
	if errors.Is(err, capture.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "max-age=300")
	w.Write(buf.Bytes())
}

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	out := map[string]any{}
	for id, p := range s.pipelines {
		out[id] = map[string]any{"codec": p.codec, "viewers": p.refs, "stats": p.Stats(), "congestion": p.viewerStats()}
	}
	out["audio"] = AudioSendStats()
	s.mu.Unlock()
	writeJSON(w, out)
}

// acquire returns the running pipeline for source id in codec c, starting
// one if needed. Viewers of the same source share it when they use the same
// codec and bit depth. A frame link has a pipeline to itself, since what it encodes
// depends on what its one viewer received.
func (s *Server) acquire(id string, format videoFormat, link *frameLink, hdr bool) (*pipeline, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := id + "@" + format.name()
	if hdr {
		key += "-HDR10"
	}
	opts := s.cfg.Encoder
	opts.HDR10 = hdr
	opts.TenBit = format.ten
	opts.FullChroma = format.full
	if link != nil {
		key += "#" + rand.Text()
		opts.KeyintSeconds = 3600 // the link asks when it needs one
	}
	if p, ok := s.pipelines[key]; ok {
		select {
		case <-p.done:
			delete(s.pipelines, key) // source died; start fresh
		default:
			p.refs++
			p.keyframe.Store(true) // new viewer needs an IDR to start decoding
			return p, nil
		}
	}
	src, err := s.cfg.OpenSource(id)
	if err != nil {
		return nil, err
	}
	p, err := newLinkPipeline(id, format.codec, src, opts, link)
	if err != nil {
		src.Close()
		return nil, err
	}
	p.refs, p.key = 1, key
	s.pipelines[key] = p
	return p, nil
}

func (s *Server) release(p *pipeline) {
	s.mu.Lock()
	p.refs--
	last := p.refs == 0
	if last && s.pipelines[p.key] == p {
		delete(s.pipelines, p.key)
	}
	s.mu.Unlock()
	if last {
		p.Close()
	}
}

func (s *Server) injector() input.Injector {
	s.injOnce.Do(func() {
		inj, err := s.cfg.NewInjector()
		if err != nil {
			log.Printf("input disabled: %v", err)
			return
		}
		s.inj = inj
	})
	return s.inj
}

func (s *Server) audio() *audioTracks {
	s.audioOnce.Do(func() {
		if s.cfg.AudioKbps <= 0 {
			return
		}
		t, err := startAudio(s.cfg.OpenAudio, s.cfg.AudioKbps*1000)
		if err != nil {
			log.Printf("audio disabled: %v", err)
			return
		}
		s.audioTracks = t
	})
	return s.audioTracks
}

// connectTimeout bounds how long an answered offer may take to connect.
const connectTimeout = 15 * time.Second

func (s *Server) handleOffer(w http.ResponseWriter, r *http.Request) {
	var offer webrtc.SessionDescription
	if !readOffer(w, r, &offer) {
		return
	}
	q := r.URL.Query()
	var answer any
	var err error
	if q.Get("mode") == "controller" {
		sdp, parseErr := offer.Unmarshal()
		if parseErr != nil || len(sdp.MediaDescriptions) != 1 || sdp.MediaDescriptions[0].MediaName.Media != "application" {
			http.Error(w, "controller mode requires a data-only offer", http.StatusBadRequest)
			return
		}
		answer, err = s.controller(offer)
	} else {
		var decodes []string
		switch q.Get("transport") {
		case "":
		case transportChannel:
			decodes = strings.Split(q.Get("decodes"), ",")
		default:
			http.Error(w, "unknown transport", http.StatusBadRequest)
			return
		}
		answer, err = s.negotiate(q.Get("hdr") == "10", strings.Trim(q.Get("source"), "/"), offer, q.Get("codec"), q.Get("cc") == "loss-v2", decodes)
	}
	if errors.Is(err, capture.ErrNotFound) {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, answer)
}

// negotiate builds a peer connection for source id and returns the
// complete answer (non-trickle: candidates are embedded in the SDP). If
// decodes is set, video goes through a frame link instead of a WebRTC
// track, in one of the codecs it names.
func (s *Server) negotiate(hdr bool, id string, offer webrtc.SessionDescription, codec string, useV2 bool, decodes []string) (*viewerAnswer, error) {
	cfg := s.cfg
	var link *frameLink
	var linkInfo *linkAnswer
	offered := decodes
	if decodes == nil {
		offered = offeredVideoCodecs(offer.SDP)
	} else {
		var err error
		if link, err = newFrameLink(cfg.Encoder.BitrateKbps * 1000); err != nil {
			return nil, err
		}
		cfg.linkChannel = true
	}
	var p *pipeline
	allowTen := true
	for {
		format := s.selectVideo(codec, offered, link != nil, allowTen)
		if format.codec == "" {
			if link != nil {
				link.close()
			}
			return nil, errors.New("no video codec in common")
		}
		var err error
		if hdr && link == nil && format.codec == encoder.H265 && format.ten {
			p, err = s.acquire(id, format, nil, true)
			if err == nil {
				if p.confirmProfile() {
					cfg.videoFormat = format
					break
				}
				s.release(p)
			}
			hdr = false
		}
		p, err = s.acquire(id, format, link, false)
		if err != nil {
			if link != nil {
				link.close()
			}
			return nil, fmt.Errorf("open source %q: %w", id, err)
		}
		if (format.ten || format.full) && !p.confirmProfile() {
			s.release(p)
			if format.full {
				offered = slices.DeleteFunc(offered, func(name string) bool { return name == format.name() })
			} else {
				allowTen = false
			}
			log.Printf("source %s: %s unavailable, trying next format", id, format.name())
			continue
		}
		cfg.videoFormat = format
		if link != nil {
			linkInfo = &linkAnswer{Codec: format.name()}
		}
		break
	}
	api, bwe, err := newAPI(cfg, useV2)
	if err != nil {
		s.release(p)
		return nil, err
	}
	pc, err := api.NewPeerConnection(webrtc.Configuration{ICEServers: s.cfg.ICEServers})
	if err != nil {
		// Pion doesn't close the interceptors it built.
		if b, ok := bwe().(*repairBWE); ok && b.pacer.i != nil {
			_ = b.pacer.i.Close()
		}
		s.release(p)
		return nil, err
	}
	sess := &session{p: p, pc: pc, usb: s.cfg.USB, server: s, restartToken: rand.Text()}
	sess.stream = sess.newInputStream()
	m := s.trackStream(sess)
	closed := make(chan struct{})
	var closeOnce sync.Once
	cleanup := func() {
		closeOnce.Do(func() {
			close(closed)
			defer s.untrackStream(m)
			sess.stream.end() // first: the cursor lock can be held for long
			s.removeCursorSession(sess)
			sess.pads.close()
			p.removeViewer(sess)
			if link != nil {
				link.close() // unblocks the pipeline
			}
			s.release(p)
			_ = pc.Close()
		})
	}
	fail := func(err error) (*viewerAnswer, error) { cleanup(); return nil, err }

	if link == nil {
		sender, err := pc.AddTrack(p.track)
		if err != nil {
			return fail(err)
		}
		go readRTCP(sender, p)
	}
	if at := s.audio(); at != nil {
		// RED where the browser offers it: lost audio packets are rebuilt
		// from the redundancy in the next ones instead of concealed.
		track := at.opus
		if offersRED(offer.SDP) {
			track = at.red
		}
		as, err := pc.AddTrack(track)
		if err != nil {
			return fail(err)
		}
		go readRTCP(as, nil)
	}

	if link != nil {
		p.addViewer(sess, linkEstimator{link.bwe, link})
	} else if e := bwe(); e != nil && os.Getenv("URDP_NO_CC") == "" {
		p.addViewer(sess, e)
	}
	if inj := s.injector(); inj != nil {
		sess.disp = &input.Dispatcher{Inj: inj, Bounds: p.src.Bounds, WindowID: p.src.WindowID()}
	}
	sess.pads = &gamepads{open: s.cfg.OpenGamepad, notify: sess.notify, rumble: sess.rumble}
	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		if dc.Label() == videoChannelLabel {
			if link != nil {
				link.attachChannel(dc)
			}
			return
		}
		sess.onDataChannel(dc)
	})
	pc.OnTrack(func(t *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		switch {
		case t.Kind() == webrtc.RTPCodecTypeAudio:
			go s.receiveMicrophone(t, sess.notify)
		case t.Codec().MimeType == webrtc.MimeTypeVP8:
			go s.receiveCamera(pc, t, sess.notify)
		default:
			go drain(t)
		}
	})
	var connected atomic.Bool
	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		log.Printf("peer %p source %q: %s", pc, id, st)
		switch st {
		case webrtc.PeerConnectionStateConnected:
			connected.Store(true)
		case webrtc.PeerConnectionStateDisconnected:
			// The viewer can't lift a key now, and may come back to this
			// same session.
			sess.stream.restarted()
			sess.pads.center()
			s.pathChanged(sess)
		}
		switch st {
		case webrtc.PeerConnectionStateConnected:
			// Only now can this viewer receive anything; an IDR sent
			// earlier was dropped, and a static screen sends nothing else.
			// A frame link doesn't start encoding until it's open.
			if link == nil {
				p.keyframe.Store(true)
			}
			s.pathChanged(sess)
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			sess.stream.end()
			sess.closeUSB()
			cleanup()
		}
	})
	go func() {
		connectBy := time.NewTimer(connectTimeout)
		defer connectBy.Stop()
		var linkDone chan struct{}
		if link != nil {
			linkDone = link.done
		}
		for {
			select {
			case <-closed:
				return
			case <-linkDone:
				// Nothing to watch without video; the viewer reconnects.
				cleanup()
				return
			case <-m.stop:
				// Older clients already stop reconnecting on an ended message.
				sess.send(`{"t":"ended","reason":"host"}`)
				select {
				case <-closed:
					return
				case <-time.After(350 * time.Millisecond):
				}
				cleanup()
				return
			case <-p.done:
				// The source disappeared (window closed).
				sess.send(`{"t":"ended"}`)
				time.Sleep(100 * time.Millisecond)
				cleanup()
				return
			case <-connectBy.C:
				// Don't hold a pipeline open for offers that never connect.
				// One that has may be between networks; ICE times it out.
				if !connected.Load() || (link != nil && !link.isConnected()) {
					cleanup()
					return
				}
			}
		}
	}()

	answer, err := answerOffer(pc, offer)
	if err != nil {
		return fail(err)
	}
	return &viewerAnswer{SessionDescription: *answer, Restart: sess.restartToken, Link: linkInfo}, nil
}

// gatherTimeout leaves a viewer that restarts ICE time to connect before the
// session ends.
const gatherTimeout = 3 * time.Second

func answerOffer(pc *webrtc.PeerConnection, offer webrtc.SessionDescription) (*webrtc.SessionDescription, error) {
	if err := pc.SetRemoteDescription(offer); err != nil {
		return nil, err
	}
	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		return nil, err
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(answer); err != nil {
		return nil, err
	}
	select {
	case <-gathered:
	case <-time.After(gatherTimeout):
		// A STUN server isn't answering. The other candidates may do.
	}
	local := pc.LocalDescription()
	if local == nil || !strings.Contains(local.SDP, "\na=candidate:") {
		return nil, errors.New("no ICE candidates")
	}
	return local, nil
}

// readRTCP drains RTCP (required for interceptors to run) and turns
// keyframe requests into IDR frames.
func readRTCP(sender *webrtc.RTPSender, p *pipeline) {
	for {
		pkts, _, err := sender.ReadRTCP()
		if err != nil {
			return
		}
		if p == nil {
			continue
		}
		for _, pkt := range pkts {
			if isKeyframeRequest(pkt) {
				p.keyframe.Store(true)
			}
		}
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
