package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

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
}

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
// the session is gone and the viewer has to connect afresh. A restart that
// never connects fails after another 9s.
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
	answer, err := sess.restart(offer.SessionDescription)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	writeJSON(w, answer)
}

func (s *session) restart(offer webrtc.SessionDescription) (*webrtc.SessionDescription, error) {
	// A viewer may retry before its previous attempt is answered.
	s.restartMu.Lock()
	defer s.restartMu.Unlock()
	if offer.Type != webrtc.SDPTypeOffer {
		return nil, errors.New("restart requires an offer")
	}
	if s.pc.CurrentRemoteDescription() == nil {
		return nil, errors.New("session is still connecting")
	}
	// Nothing that happens to a key while the path is down arrives.
	s.release()
	return answerOffer(s.pc, offer)
}
