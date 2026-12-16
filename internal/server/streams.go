package server

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"slices"
	"time"
)

// Track individual media peers independently of congestion control. A blocked
// encoder can have connected viewers even before their first video report.
type stream struct {
	id      string
	viewer  *session
	started time.Time
	stop    chan struct{}
	done    chan struct{}
}

func (s *Server) trackStream(viewer *session) *stream {
	m := &stream{rand.Text(), viewer, time.Now(), make(chan struct{}), make(chan struct{})}
	s.mu.Lock()
	s.streams[m.id] = m
	s.mu.Unlock()
	return m
}

func (s *Server) untrackStream(m *stream) {
	s.mu.Lock()
	delete(s.streams, m.id)
	close(m.done)
	s.mu.Unlock()
}

type streamInfo struct {
	ID      string `json:"id"`
	Source  string `json:"source"`
	Codec   string `json:"codec"`
	Client  string `json:"client"`
	Started int64  `json:"started"`
}

func (s *Server) handleStreams(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	peers := make([]*stream, 0, len(s.streams))
	for _, m := range s.streams {
		peers = append(peers, m)
	}
	s.mu.Unlock()
	slices.SortFunc(peers, func(a, b *stream) int { return a.started.Compare(b.started) })
	list := make([]streamInfo, 0, len(peers))
	for _, m := range peers {
		v := m.viewer
		var report struct{ UA string }
		v.reportMu.Lock()
		_ = json.Unmarshal(v.report, &report)
		v.reportMu.Unlock()
		list = append(list, streamInfo{m.id, v.p.id, string(v.p.codec), report.UA, m.started.UnixMilli()})
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, list)
}

func (s *Server) handleEndStream(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	m := s.streams[r.PathValue("id")]
	if m != nil {
		select {
		case <-m.stop:
		default:
			close(m.stop)
		}
	}
	s.mu.Unlock()
	if m == nil {
		http.NotFound(w, r)
		return
	}
	select {
	case <-m.done:
		w.WriteHeader(http.StatusNoContent)
	case <-r.Context().Done():
	case <-time.After(3 * time.Second):
		w.WriteHeader(http.StatusAccepted)
	}
}
