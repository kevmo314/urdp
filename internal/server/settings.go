package server

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/kevmo314/urdp/internal/settings"
)

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.cfg.Settings == nil {
		http.Error(w, "settings unavailable", http.StatusServiceUnavailable)
		return
	}
	state, err := s.cfg.Settings.Get()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, state)
}

func (s *Server) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.cfg.Settings == nil {
		http.Error(w, "settings unavailable", http.StatusServiceUnavailable)
		return
	}
	if ct, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";"); ct != "application/json" {
		http.Error(w, "Content-Type must be application/json", http.StatusUnsupportedMediaType)
		return
	}
	var body struct {
		FPS     *int    `json:"fps"`
		Bitrate *int    `json:"bitrate"`
		Audio   *int    `json:"audio"`
		Encoder *string `json:"encoder"`
		Startup *bool   `json:"startOnStartup"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		http.Error(w, "expected one JSON object", http.StatusBadRequest)
		return
	}
	if body.FPS == nil || body.Bitrate == nil || body.Audio == nil || body.Encoder == nil || body.Startup == nil {
		http.Error(w, "all settings fields are required", http.StatusBadRequest)
		return
	}
	v := settings.Values{FPS: *body.FPS, Bitrate: *body.Bitrate, Audio: *body.Audio, Encoder: *body.Encoder}
	if err := v.Validate(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	state, err := s.cfg.Settings.Update(v, *body.Startup)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, state)
}
