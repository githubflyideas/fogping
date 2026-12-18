package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func standaloneMux(t *testing.T) (http.Handler, *Config) {
	t.Helper()
	h, cfg, _ := standaloneMuxStore(t)
	return h, cfg
}

func standaloneMuxStore(t *testing.T) (http.Handler, *Config, *Store) {
	t.Helper()
	s := newTestStore(t)
	run := NewRunner(ProbeCfg{IntervalSec: 3600, Packets: 1, TimeoutMs: 50}, s, NewDetector(s))
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop); run.Stop() })
	cfg := &Config{Editable: true, DataDir: t.TempDir(), Stop: stop, Reg: loadRegistration(t.TempDir(), testLicenseKeys)}
	return newMux(cfg, s, run, nil), cfg, s
}

func post(h http.Handler, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "http://127.0.0.1:8518"+path, strings.NewReader(body))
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
	req := httptest.NewRequest("POST", "http://127.0.0.1:8518/api/cluster/leader", strings.NewReader(`{}`))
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

func TestLeaveFromTheWebUI(t *testing.T) {
	lh := newClusterHarness(t)
	if _, err := lh.leader.CreateTarget(tcpTarget("shared")); err != nil {
		t.Fatal(err)
	}
	h, cfg := standaloneMux(t)
	if w := post(h, "/api/cluster/leave", ``); w.Code != http.StatusConflict {
		t.Fatalf("leave while standalone: %d", w.Code)
	}
	w := post(h, "/api/cluster/follow", `{"leader":"`+lh.srv.URL+`","code":"`+lh.code(t, "")+`","node_name":"nara"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("follow: %d %s", w.Code, w.Body)
	}
	c := cfg.cluster()
	if w := post(h, "/api/cluster/leave", `{"synced":"bogus"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("bad synced: %d", w.Code)
	}
	if w := post(h, "/api/cluster/leave", `{"synced":"keep"}`); w.Code != http.StatusOK {
		t.Fatalf("leave: %d %s", w.Code, w.Body)
	}
	if cfg.cluster() != nil || !c.left() {
		t.Fatal("still in the cluster after leaving")
	}
	if got, err := setupCluster(cfg.DataDir, false, "", "", ""); err != nil || got != nil {
		t.Fatalf("after a restart: %+v %v", got, err)
	}
	// Standalone again: it can lead, and stop leading.
	if w := post(h, "/api/cluster/leader", `{}`); w.Code != http.StatusOK {
		t.Fatalf("become leader after leaving: %d", w.Code)
	}
	if w := post(h, "/api/cluster/leave", ``); w.Code != http.StatusOK {
		t.Fatalf("stop leading: %d %s", w.Code, w.Body)
	}
	if got, err := setupCluster(cfg.DataDir, false, "", "", ""); err != nil || got != nil {
		t.Fatalf("leader again after a restart: %+v %v", got, err)
	}
	// A leader started with --leader is told to drop the flag instead.
	cfg.LeaderFlag = true
	post(h, "/api/cluster/leader", `{}`)
	if w := post(h, "/api/cluster/leave", ``); w.Code != http.StatusConflict {
		t.Fatalf("--leader host stopped leading from the web: %d", w.Code)
	}
}

// In public-only mode the web UI cannot aim the join request at this machine,
// the local network or a metadata address.
func TestFollowFromTheWebUIRespectsPublicOnly(t *testing.T) {
	withPublicOnly(t, true)
	hits := 0
	inner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusTeapot)
		w.Write([]byte(`{"error":"INTERNAL_REACHED"}`))
	}))
	defer inner.Close()
	h, _ := standaloneMux(t)
	w := post(h, "/api/cluster/follow", `{"leader":"`+inner.URL+`","code":"x"}`)
	if w.Code == http.StatusOK || hits != 0 || strings.Contains(w.Body.String(), "INTERNAL_REACHED") {
		t.Fatalf("public-only join reached loopback: %d %s (hits %d)", w.Code, w.Body, hits)
	}
}

// The role can change from the web UI while leader-only requests are in
// flight: none of them may panic, and a join attempt always gives back its
// address's slot.
func TestRoleChangeDuringLeaderRequests(t *testing.T) {
	old := loginFailDelay
	loginFailDelay = 0
	t.Cleanup(func() { loginFailDelay = old })
	h, _ := standaloneMux(t)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	hit := func(method, path, body string) {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			req := httptest.NewRequest(method, "http://127.0.0.1:8518"+path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.RemoteAddr = "192.0.2.1:1234"
			h.ServeHTTP(httptest.NewRecorder(), req)
		}
	}
	wg.Add(4)
	go hit("POST", "/api/cluster/join", `{"code":"wrong","node_name":"n"}`)
	go hit("POST", "/api/cluster/join-codes", `{}`)
	go hit("GET", "/api/sites", "")
	go hit("GET", "/api/series/peers?uid=x", "")
	for i := 0; i < 300; i++ {
		post(h, "/api/cluster/leader", `{}`)
		post(h, "/api/cluster/leave", `{}`)
	}
	close(stop)
	wg.Wait()
}

// If leaving fails in the database, the node stays a working follower: its
// loops are not stopped and the role is unchanged.
func TestLeaveFailureKeepsAWorkingFollower(t *testing.T) {
	lh := newClusterHarness(t)
	if _, err := lh.leader.CreateTarget(tcpTarget("shared")); err != nil {
		t.Fatal(err)
	}
	h, cfg, s := standaloneMuxStore(t)
	if w := post(h, "/api/cluster/follow", `{"leader":"`+lh.srv.URL+`","code":"`+lh.code(t, "")+`","node_name":"kobe"}`); w.Code != http.StatusOK {
		t.Fatalf("follow: %d %s", w.Code, w.Body)
	}
	c := cfg.cluster()
	if _, err := s.db.Exec(`CREATE TRIGGER nope BEFORE UPDATE ON targets BEGIN SELECT RAISE(ABORT,'disk trouble'); END;
	                        CREATE TRIGGER nope2 BEFORE DELETE ON targets BEGIN SELECT RAISE(ABORT,'disk trouble'); END`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ { // the first pull runs in the background
		var n int
		s.db.QueryRow(`SELECT COUNT(*) FROM targets WHERE origin = 'synced'`).Scan(&n)
		if n > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	w := post(h, "/api/cluster/leave", `{"synced":"keep"}`)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("leave with a failing database: %d, want 500", w.Code)
	}
	if cfg.cluster() != c || c.left() {
		t.Fatal("a failed leave left a half-stopped follower")
	}
}

// An empty body sent chunked is the same as no body.
func TestEmptyChunkedBodyKeepsDefaults(t *testing.T) {
	h, _ := standaloneMux(t)
	post(h, "/api/cluster/leader", `{}`)
	for _, path := range []string{"/api/cluster/join-codes", "/api/cluster/leave"} {
		req := httptest.NewRequest("POST", "http://127.0.0.1:8518"+path, strings.NewReader(""))
		req.ContentLength = -1 // as for Transfer-Encoding: chunked
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Errorf("%s with an empty chunked body: %d %s", path, w.Code, w.Body)
		}
	}
}
