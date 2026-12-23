package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
)

// viewerAnswer is a session description plus the secret that lets this
// viewer, and nobody else, restart ICE on its session. Stream IDs are
// listed to every client, so they can't serve. Older viewers ignore it.
type viewerAnswer struct {
	webrtc.SessionDescription
	Restart string `json:"restart,omitempty"`
	// Resume is set by the viewer in restart requests, rising with each
	// new offer. See session.restart.
	Resume uint32 `json:"resume,omitempty"`
}

const (
	maxRestartCandidates = 64
	minRestartInterval   = 500 * time.Millisecond
	// Each restart gives ICE another 9s. Viewers try for 9s, so refuse a
	// session that still hasn't connected after that.
	restartBudget = 10 * time.Second
)

var errRestartTooSoon = errors.New("restarting too often")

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
// session without limit.
//
// The viewer's reliable channels survive, along with whatever was typed and
// clicked at a frozen picture. So input is dropped from here until the
// viewer's "resume" event, which it sends once it has a working path. Gamepad
// states have channels of their own, so each carries the restart's number.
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
	next, credentials, changed, err := replaceICE(*last, offer.SessionDescription)
	if err != nil {
		return nil, err
	}
	if !changed {
		// The viewer repeats an offer when the reply is slow.
		if s.restartAnswer != nil && credentials == s.restartCredentials {
			return s.restartAnswer, nil
		}
		return nil, errors.New("restart requires new ICE credentials")
	}
	if offer.Resume != 0 && offer.Resume <= s.lastResume {
		return nil, errors.New("a newer restart was applied")
	}
	if time.Since(s.lastRestart) < minRestartInterval {
		return nil, errRestartTooSoon
	}
	now := time.Now().UnixMilli()
	if !s.restartingSince.CompareAndSwap(0, now) && now-s.restartingSince.Load() > restartBudget.Milliseconds() {
		return nil, errors.New("no restart has connected")
	}
	s.lastRestart, s.lastResume = time.Now(), offer.Resume
	s.pause()
	if offer.Resume != 0 {
		s.mu.Lock()
		s.awaitResume = offer.Resume
		s.mu.Unlock()
		s.pads.ignoreBefore(offer.Resume)
	}
	answer, err := answerOffer(s.pc, *next)
	if err != nil {
		return nil, err
	}
	s.restartAnswer, s.restartCredentials = answer, credentials
	return answer, nil
}

// pause lets go of everything the viewer holds and stops directing companion
// input to its desktop, which it can't see. Connecting again ends that.
func (s *session) pause() {
	s.release()
	s.pads.center()
	s.server.pauseCompanions(s, true)
}

// resumeLocked accepts input again, given the latest restart's number.
func (s *session) resumeLocked(id uint32) {
	if s.awaitResume != 0 && id >= s.awaitResume {
		s.awaitResume = 0
	}
}

func (s *Server) pauseCompanions(sess *session, paused bool) {
	s.cursorMu.Lock()
	defer s.cursorMu.Unlock()
	if sess.cursorPaused != paused {
		sess.cursorPaused = paused
		s.updateCompanions()
	}
}

// replaceICE returns the session's current description with the ICE
// credentials and candidates from offer, and whether the credentials differ.
func replaceICE(current, offer webrtc.SessionDescription) (*webrtc.SessionDescription, string, bool, error) {
	to, err := current.Unmarshal()
	if err != nil {
		return nil, "", false, err
	}
	from, err := offer.Unmarshal()
	if err != nil {
		return nil, "", false, err
	}
	if len(to.MediaDescriptions) != len(from.MediaDescriptions) {
		return nil, "", false, errors.New("restart can't change the media")
	}
	before := iceCredentials(to)
	candidates := 0
	replace := func(to *[]sdp.Attribute, from []sdp.Attribute) {
		var out []sdp.Attribute
		for _, a := range *to {
			if !isICE(a) {
				out = append(out, a)
			}
		}
		for _, a := range from {
			if a.IsICECandidate() {
				candidates++
			}
			if isICE(a) && (!a.IsICECandidate() || candidates <= maxRestartCandidates) {
				out = append(out, a)
			}
		}
		*to = out
	}
	replace(&to.Attributes, from.Attributes)
	for i, m := range to.MediaDescriptions {
		replace(&m.Attributes, from.MediaDescriptions[i].Attributes)
	}
	text, err := to.Marshal()
	if err != nil {
		return nil, "", false, err
	}
	after := iceCredentials(to)
	return &webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: string(text)}, after, after != before, nil
}

func isICE(a sdp.Attribute) bool {
	return a.IsICECandidate() || a.Key == "ice-ufrag" || a.Key == "ice-pwd" || a.Key == sdp.AttrKeyEndOfCandidates
}

// iceCredentials lists every username and password in d.
func iceCredentials(d *sdp.SessionDescription) string {
	var b strings.Builder
	add := func(attrs []sdp.Attribute) {
		for _, a := range attrs {
			if a.Key == "ice-ufrag" || a.Key == "ice-pwd" {
				b.WriteString(a.Value + "\n")
			}
		}
	}
	add(d.Attributes)
	for _, m := range d.MediaDescriptions {
		add(m.Attributes)
	}
	return b.String()
}
