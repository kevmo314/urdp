package server

import (
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kevmo314/urdp/internal/settings"
)

func TestSettingsAPI(t *testing.T) {
	store := settings.New(filepath.Join(t.TempDir(), "settings.json"), settings.Defaults(), settings.Defaults(), nil, nil)
	s, err := New(Config{Settings: store})
	if err != nil {
		t.Fatal(err)
	}
	valid := `{"fps":30,"bitrate":10000,"audio":0,"encoder":"software","startOnStartup":false}`
	for _, tc := range []struct {
		name, method, body, contentType, site string
		status                                int
	}{
		{"read", "GET", "", "", "", 200},
		{"save", "PUT", valid, "application/json", "", 200},
		{"wrong content type", "PUT", valid, "text/plain", "", 415},
		{"cross site", "PUT", valid, "application/json", "cross-site", 403},
		{"missing fields", "PUT", `{}`, "application/json", "", 400},
		{"null", "PUT", `null`, "application/json", "", 400},
		{"invalid fps", "PUT", strings.Replace(valid, `"fps":30`, `"fps":0`, 1), "application/json", "", 400},
		{"unknown field", "PUT", strings.Replace(valid, `"fps":30`, `"unknown":30`, 1), "application/json", "", 400},
		{"trailing JSON", "PUT", valid + `{}`, "application/json", "", 400},
		{"oversized", "PUT", strings.Repeat(" ", 4097) + valid, "application/json", "", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "http://localhost/api/settings", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.contentType)
			req.Header.Set("Sec-Fetch-Site", tc.site)
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.status, rec.Body.String())
			}
		})
	}
	v, err := store.Get()
	if err != nil || v.FPS != 30 || !v.RestartRequired {
		t.Fatalf("saved: %+v %v", v, err)
	}
}
