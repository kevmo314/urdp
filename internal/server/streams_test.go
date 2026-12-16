package server

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func TestEndSingleStream(t *testing.T) {
	t.Setenv("URDP_NO_CC", "1")
	s, ts := newTestServer(t, &fakeInjector{})
	list := func(n int) []streamInfo {
		t.Helper()
		res, err := http.Get(ts.URL + "/api/streams")
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var peers []streamInfo
		if err := json.NewDecoder(res.Body).Decode(&peers); err != nil || peers == nil || len(peers) != n {
			t.Fatalf("got %v, %v; want %d viewers", peers, err, n)
		}
		return peers
	}
	remove := func(id string, status int) {
		t.Helper()
		req, err := http.NewRequest("DELETE", ts.URL+"/api/streams/"+id, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != status {
			t.Fatalf("end: %s", resp.Status)
		}
	}
	list(0)
	first := cursorClient(t, ts.URL)
	id := list(1)[0].ID
	second := cursorClient(t, ts.URL)
	peers := list(2)
	if id == "" || peers[0].ID != id || peers[1].ID == id || peers[1].Source != "test" {
		t.Fatal(peers)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		s.cursorMu.Lock()
		n := len(s.cursorSessions)
		s.cursorMu.Unlock()
		if n == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("input channels did not open")
		}
		time.Sleep(10 * time.Millisecond)
	}
	remove(id, 204)
	expectCursor(t, first, `{"t":"ended","reason":"host"}`)
	remove(id, 404)
	if p := list(1)[0]; p.ID != peers[1].ID {
		t.Fatal("wrong viewer removed")
	}
	s.mu.Lock()
	refs := s.pipelines["test@H264"].refs
	s.mu.Unlock()
	if refs != 1 {
		t.Fatalf("remaining pipeline refs %d", refs)
	}
	remove(peers[1].ID, 204)
	expectCursor(t, second, `{"t":"ended","reason":"host"}`)
	list(0)
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pipelines) != 0 {
		t.Fatal("encoder not released")
	}
}
