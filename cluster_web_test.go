package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func standaloneMux(t *testing.T) (http.Handler, *Config) {
	t.Helper()
	s := newTestStore(t)
	run := NewRunner(ProbeCfg{IntervalSec: 3600, Packets: 1, TimeoutMs: 50}, s, NewDetector(s))
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop); run.Stop() })
	cfg := &Config{Editable: true, DataDir: t.TempDir(), Stop: stop, Reg: loadRegistration(t.TempDir(), testLicenseKeys)}
	return newMux(cfg, s, run, nil), cfg
}

func post(h http.Handler, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "http://fp.local"+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestBecomeLeaderFromTheWebUI(t *testing.T) {
	h, cfg := standaloneMux(t)
	if w := post(h, "/api/cluster/join-codes", `{}`); w.Code != http.StatusNotFound {
		t.Fatalf("join codes on a standalone host: %d", w.Code)
	}
	if w := post(h, "/api/cluster/leader", `{}`); w.Code != http.StatusOK {
		t.Fatalf("become leader: %d %s", w.Code, w.Body)
	}
	if w := post(h, "/api/cluster/join-codes", `{}`); w.Code != http.StatusOK {
		t.Fatalf("join codes after becoming leader: %d %s", w.Code, w.Body)
	}
	if w := post(h, "/api/cluster/leader", `{}`); w.Code != http.StatusConflict {
		t.Fatalf("second change: %d, want 409", w.Code)
	}
	// The next start keeps the role.
	c, err := setupCluster(cfg.DataDir, false, "", "", "")
	if err != nil || c == nil || c.Role != roleLeader {
		t.Fatalf("after a restart: %+v %v", c, err)
	}
	// A cross-site page cannot do it.
	h2, _ := standaloneMux(t)
	req := httptest.NewRequest("POST", "http://fp.local/api/cluster/leader", strings.NewReader(`{}`))
	req.Header.Set("Origin", "https://evil.example")
	w := httptest.NewRecorder()
	h2.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("cross-origin: %d", w.Code)
	}
}

func TestFollowALeaderFromTheWebUI(t *testing.T) {
	lh := newClusterHarness(t)
	code := lh.code(t, "")
	h, cfg := standaloneMux(t)
	if w := post(h, "/api/cluster/follow", `{"leader":"`+lh.srv.URL+`","code":"wrong","node_name":"kyoto"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("wrong code: %d %s", w.Code, w.Body)
	}
	w := post(h, "/api/cluster/follow", `{"leader":"`+lh.srv.URL+`","code":"`+code+`","node_name":"kyoto"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("follow: %d %s", w.Code, w.Body)
	}
	var got struct{ Role, Leader string }
	json.Unmarshal(w.Body.Bytes(), &got)
	if got.Role != roleFollower || cfg.cluster() == nil || !cfg.cluster().isFollower() {
		t.Fatalf("role after joining: %+v", got)
	}
	if c, err := setupCluster(cfg.DataDir, false, "", "", ""); err != nil || !c.isFollower() {
		t.Fatalf("after a restart: %+v %v", c, err)
	}
	if w := post(h, "/api/cluster/leader", `{}`); w.Code != http.StatusConflict {
		t.Fatalf("a follower became leader: %d", w.Code)
	}
}
