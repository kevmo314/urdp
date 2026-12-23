package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
)

// viewerAnswer is a session description plus the secret that lets this
// viewer, and nobody else, restart ICE on its session. Stream IDs are
// listed to every client, so they can't serve. Older viewers ignore it.
type viewerAnswer struct {
	webrtc.SessionDescription
	Restart string `json:"restart,omitempty"`
	// Link is set for video outside WebRTC.
	Link *linkAnswer `json:"link,omitempty"`
	// Attempt numbers a viewer's restart offers, from 1.
	Attempt uint32 `json:"attempt,omitempty"`
}

const (
	maxRestartCandidates = 64
	minRestartInterval   = 500 * time.Millisecond
	// Each restart gives ICE another 9s. Viewers try for 9s, so refuse a
	// session that still hasn't connected after that.
	restartBudget = 10 * time.Second
)

var errRestartTooSoon = errors.New("restarting too often")

// RFC 8839 section 5.4. Pion can't send checks with a longer ufrag.
var (
	validUfrag = regexp.MustCompile(`^[A-Za-z0-9+/]{4,256}$`)
	validPwd   = regexp.MustCompile(`^[A-Za-z0-9+/]{22,256}$`)
)

// readOffer decodes a JSON request. Requiring JSON forces a CORS preflight
// for cross-origin callers, which we never approve.
func readOffer(w http.ResponseWriter, r *http.Request, offer any) bool {
	if ct, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";"); ct != "application/json" {
		http.Error(w, "Content-Type must be application/json", http.StatusUnsupportedMediaType)
		return false
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(offer); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}

// handleRestart moves a live session to a new network path. The viewer has
// until ICE fails, 9s after its last packet (see peerSettings); after that
// the session is gone and the viewer has to connect afresh.
func (s *Server) handleRestart(w http.ResponseWriter, r *http.Request) {
	var offer viewerAnswer
	if !readOffer(w, r, &offer) {
		return
	}
	s.mu.Lock()
	var sess *session
	for _, m := range s.streams {
		if offer.Restart != "" && m.viewer.restartToken == offer.Restart {
			sess = m.viewer
		}
	}
	s.mu.Unlock()
	if sess == nil {
		http.Error(w, "session is gone", http.StatusNotFound)
		return
	}
	answer, err := sess.restart(r.Context(), offer)
	switch {
	case errors.Is(err, errRestartTooSoon):
		http.Error(w, err.Error(), http.StatusTooManyRequests)
	case err != nil:
		http.Error(w, err.Error(), http.StatusConflict)
	default:
		writeJSON(w, answer)
	}
}

// restart applies an offer's ICE credentials and candidates, and nothing
// else in it: otherwise repeated offers could add media or candidates to one
// session without limit. A refused offer changes nothing.
func (s *session) restart(ctx context.Context, offer viewerAnswer) (*webrtc.SessionDescription, error) {
	s.restartMu.Lock()
	defer s.restartMu.Unlock()
	if ctx.Err() != nil {
		return nil, ctx.Err() // the viewer has moved on to another offer
	}
	if offer.Type != webrtc.SDPTypeOffer {
		return nil, errors.New("restart requires an offer")
	}
	last := s.pc.CurrentRemoteDescription()
	if last == nil {
		return nil, errors.New("session is still connecting")
	}
	next, before, after, err := replaceICE(*last, offer.SessionDescription)
	if err != nil {
		return nil, err
	}
	if after == before {
		// The viewer repeats an offer when the reply is slow.
		if s.restartAnswer != nil && after == s.restartCredentials {
			return s.restartAnswer, nil
		}
		return nil, errors.New("restart requires new ICE credentials")
	}
	if offer.Attempt != 0 && offer.Attempt <= s.lastAttempt {
		return nil, errors.New("a newer restart was applied")
	}
	if time.Since(s.lastRestart) < minRestartInterval {
		return nil, errRestartTooSoon
	}
	now, since := time.Now(), s.restartingSince.Load()
	if since != 0 && now.UnixMilli()-since > restartBudget.Milliseconds() {
		return nil, errors.New("no restart has connected")
	}
	s.restartingSince.CompareAndSwap(0, now.UnixMilli())
	s.lastRestart, s.lastAttempt = now, offer.Attempt
	// The host may not have noticed the silence yet. Let go of everything the
	// viewer holds, and skip what it did before it noticed.
	s.stream.restarted()
	s.pads.restarted(offer.Attempt)
	s.server.pauseCompanions(s, true)
	answer, err := answerOffer(s.pc, *next)
	if err != nil {
		// It can't go back to the old path now. The viewer reconnects.
		_ = s.pc.Close()
		return nil, err
	}
	s.restartAnswer, s.restartCredentials = answer, after
	return answer, nil
}

// pathChanged follows the connection state. Pion reports states from separate
// goroutines, so a report can be late and describe the path before a restart.
// Restarting ICE clears the selected pair at once.
func (s *Server) pathChanged(sess *session) {
	sess.restartMu.Lock()
	defer sess.restartMu.Unlock()
	pair, _ := sess.pc.SCTP().Transport().ICETransport().GetSelectedCandidatePair()
	connected := pair != nil && sess.pc.ConnectionState() == webrtc.PeerConnectionStateConnected
	if connected {
		sess.restartingSince.Store(0)
	}
	s.pauseCompanions(sess, !connected)
}

// pauseCompanions stops companions from controlling a desktop its viewer
// can't see.
func (s *Server) pauseCompanions(sess *session, paused bool) {
	s.cursorMu.Lock()
	defer s.cursorMu.Unlock()
	if sess.cursorPaused != paused {
		sess.cursorPaused = paused
		s.updateCompanions()
	}
}

type iceCredentials struct{ ufrag, pwd string }

// replaceICE returns the session's current description with the ICE
// credentials and candidates from offer, and the credentials before and after.
func replaceICE(current, offer webrtc.SessionDescription) (next *webrtc.SessionDescription, before, after iceCredentials, err error) {
	to, err := current.Unmarshal()
	if err != nil {
		return
	}
	from, err := offer.Unmarshal()
	if err != nil {
		return
	}
	if len(to.MediaDescriptions) != len(from.MediaDescriptions) {
		err = errors.New("restart can't change the media")
		return
	}
	toMedia, fromMedia := iceMedia(to), iceMedia(from)
	if toMedia == nil || fromMedia == nil {
		err = errors.New("restart has no media with ICE candidates")
		return
	}
	before, after = credentials(to, toMedia), credentials(from, fromMedia)
	if !validUfrag.MatchString(after.ufrag) || !validPwd.MatchString(after.pwd) {
		err = errors.New("restart has no valid ICE credentials")
		return
	}
	// Leave one copy of each, so that what was checked is what's applied.
	to.Attributes = withoutICE(to.Attributes)
	for _, m := range to.MediaDescriptions {
		m.Attributes = withoutICE(m.Attributes)
	}
	toMedia.WithICECredentials(after.ufrag, after.pwd)
	n := 0
	for _, a := range fromMedia.Attributes {
		if !a.IsICECandidate() || n == maxRestartCandidates {
			continue
		}
		if _, bad := ice.UnmarshalCandidate(a.Value); bad == nil {
			toMedia.Attributes = append(toMedia.Attributes, a)
			n++
		}
	}
	text, err := to.Marshal()
	return &webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: string(text)}, before, after, err
}

// iceMedia returns the section Pion takes candidates and credentials from:
// the first one in the bundle, or the first of all.
func iceMedia(d *sdp.SessionDescription) *sdp.MediaDescription {
	group, _ := d.Attribute(sdp.AttrKeyGroup)
	var bundle string
	if ids := strings.Split(group, " "); strings.Contains(group, "BUNDLE") && len(ids) > 1 {
		bundle = ids[1]
	}
	for _, m := range d.MediaDescriptions {
		if mid, _ := m.Attribute(sdp.AttrKeyMID); bundle == "" || mid == bundle {
			return m
		}
	}
	return nil
}

// credentials returns the ones Pion uses: the session's, or else m's.
func credentials(d *sdp.SessionDescription, m *sdp.MediaDescription) iceCredentials {
	get := func(attribute func(string) (string, bool)) (c iceCredentials) {
		c.ufrag, _ = attribute("ice-ufrag")
		c.pwd, _ = attribute("ice-pwd")
		return c
	}
	if c := get(d.Attribute); c.ufrag != "" {
		return c
	}
	return get(m.Attribute)
}

func withoutICE(attrs []sdp.Attribute) []sdp.Attribute {
	return slices.DeleteFunc(attrs, func(a sdp.Attribute) bool {
		return a.IsICECandidate() || a.Key == "ice-ufrag" || a.Key == "ice-pwd" || a.Key == sdp.AttrKeyEndOfCandidates
	})
}
