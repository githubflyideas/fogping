package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestClusterTokenThrottleBlocksLockedIPBeforeValidToken(t *testing.T) {
	s := newTestStore(t)
	cfg := Config{DataDir: t.TempDir()}
	cfg.setCluster(newLeader())
	mux := newMux(&cfg, s, NewRunner(ProbeCfg{IntervalSec: 60, Packets: 1, TimeoutMs: 50}, s, NewDetector(s)), nil)

	validTok := "valid-node-token-123456"
	if _, err := s.addNode("edge-1", sha256Hex(validTok), time.Now(), 10); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"config", http.MethodGet, "/api/cluster/config", ""},
		{"report", http.MethodPost, "/api/cluster/report", `{"protocol":1,"targets":[],"rounds":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ip := "198.51.100.77:12345"
			// Trigger lockout with bad tokens (5 free fails + 1 lock fail = 6 bad attempts).
			for i := 0; i < loginFreeFails+1; i++ {
				req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
				req.RemoteAddr = ip
				req.Header.Set("Authorization", "Bearer bad-token")
				if tc.body != "" {
					req.Header.Set("Content-Type", "application/json")
				}
				w := httptest.NewRecorder()
				mux.ServeHTTP(w, req)
				if w.Code != http.StatusUnauthorized {
					t.Fatalf("attempt %d: want 401, got %d", i+1, w.Code)
				}
			}
			// A VALID token from the same locked IP is never locked out (shared NAT).
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.RemoteAddr = ip
			req.Header.Set("Authorization", "Bearer "+validTok)
			if tc.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("locked IP with valid token: want 200, got %d (%s)", w.Code, w.Body.String())
			}
		})
	}
}

// Join-code guessing and node-token polling use separate
// throttles, so locking one out must not lock out the other.
func TestJoinAndConfigThrottlesAreIsolated(t *testing.T) {
	h := newClusterHarness(t)
	code := h.code(t, `{}`)
	resp := h.call(t, "POST", "/api/cluster/join", fmt.Sprintf(`{"code":%q,"node_name":"node-a"}`, code))
	var joined struct {
		Token string `json:"token"`
	}
	json.NewDecoder(resp.Body).Decode(&joined)
	if resp.StatusCode != 200 || joined.Token == "" {
		t.Fatalf("join: %d %+v", resp.StatusCode, joined)
	}
	config := func(token string) int {
		req, _ := http.NewRequest("GET", h.srv.URL+"/api/cluster/config", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	joinBad := func() int {
		r := h.call(t, "POST", "/api/cluster/join", `{"code":"wrong-code","node_name":"node-b"}`)
		r.Body.Close()
		return r.StatusCode
	}

	// Lock the join throttle out; a legitimate follower still polls config.
	locked := false
	for i := 0; i < loginFreeFails+3; i++ {
		if joinBad() == http.StatusTooManyRequests {
			locked = true
			break
		}
	}
	if !locked {
		t.Fatal("join throttle never locked")
	}
	if got := config(joined.Token); got != 200 {
		t.Fatalf("config after join lockout: %d, want 200", got)
	}

	// Lock the config throttle out with bad tokens; join answers are
	// still evaluated (403 for a bad code, not 429) once its own lock
	// is the only one in play. Use a fresh harness so the join lock
	// above cannot mask the result.
	h2 := newClusterHarness(t)
	badConfig := func() int {
		req, _ := http.NewRequest("GET", h2.srv.URL+"/api/cluster/config", nil)
		req.Header.Set("Authorization", "Bearer wrong-token")
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	locked = false
	for i := 0; i < loginFreeFails+3; i++ {
		if badConfig() == http.StatusTooManyRequests {
			locked = true
			break
		}
	}
	if !locked {
		t.Fatal("config throttle never locked")
	}
	r := h2.call(t, "POST", "/api/cluster/join", `{"code":"wrong-code","node_name":"node-c"}`)
	r.Body.Close()
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("join after config lockout: %d, want 403", r.StatusCode)
	}
}

// Findings from an outside review: the login endpoint did not enforce the same
// content-type rule as every other write, an oversize body was reported as 400
// instead of 413, and a mistyped address such as 999.999.999.999 was stored as a
// host name and showed up as 100% loss.

func TestLoginRequiresJSON(t *testing.T) {
	h, _, _ := apiHarness(t)
	for _, ct := range []string{"", "text/plain", "application/x-www-form-urlencoded"} {
		req := strings.NewReader(`{"user":"admin","pass":"pw"}`)
		w := rawCall(h, "POST", "/api/login", req, ct)
		if w.Code != 415 || !strings.Contains(w.Body.String(), `"unsupported_media_type"`) {
			t.Errorf("content type %q: %d %s", ct, w.Code, w.Body)
		}
	}
	if w := apiCall(h, "POST", "/api/login", `{"user":"admin","pass":"pw"}`, "", ""); w.Code != 200 {
		t.Fatalf("JSON login: %d %s", w.Code, w.Body)
	}
}

func TestSessionsAreBounded(t *testing.T) {
	s := &sessions{m: map[string]time.Time{}}
	s.m["dead"] = time.Now().Add(-time.Hour)
	for i := 0; i < maxSessions+50; i++ {
		s.issue()
	}
	if _, ok := s.m["dead"]; ok {
		t.Error("an expired session was kept")
	}
	if len(s.m) > maxSessions {
		t.Errorf("%d sessions, the limit is %d", len(s.m), maxSessions)
	}
}

// A client that sends its login body slowly must not hold the address's one
// login slot: the body is read before the slot is taken.
func TestLoginSlowBodyDoesNotBlockTheAddress(t *testing.T) {
	ts := httptest.NewServer(authTestMux(t))
	defer ts.Close()
	conn, err := net.Dial("tcp", strings.TrimPrefix(ts.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprint(conn, "POST /api/login HTTP/1.1\r\nHost: fp.local\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{")
	time.Sleep(100 * time.Millisecond) // the handler is now waiting for the rest

	resp, err := http.Post(ts.URL+"/api/login", "application/json", strings.NewReader(`{"User":"admin","Pass":"right"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login while another connection dawdles: %d, want 200", resp.StatusCode)
	}
}

func TestSessionCookieSecureBehindTLS(t *testing.T) {
	h := authTestMux(t)
	login := func(proto string) string {
		req := httptest.NewRequest("POST", "http://127.0.0.1:8518/api/login", strings.NewReader(`{"User":"admin","Pass":"right"}`))
		req.Header.Set("Content-Type", "application/json")
		if proto != "" {
			req.Header.Set("X-Forwarded-Proto", proto)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Header().Get("Set-Cookie")
	}
	if c := login(""); strings.Contains(c, "Secure") || !strings.Contains(c, "HttpOnly") {
		t.Errorf("plain http cookie: %q", c)
	}
	if c := login("https"); !strings.Contains(c, "Secure") {
		t.Errorf("cookie behind TLS is not Secure: %q", c)
	}
}

// The sign-in page has the same languages as the console, with the same words.
func TestLoginPageLanguages(t *testing.T) {
	b, err := staticFS.ReadFile("static/login.html")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	if strings.Contains(src, "pp_theme") || !strings.Contains(src, "fp_theme") || !strings.Contains(src, "fp_lang") {
		t.Error("the sign-in page must read the console's fp_theme and fp_lang")
	}
	keys := []string{"sub", "user", "pass", "go", "wrong", "wait", "s", "m", "caps", "net"}
	for _, lang := range []string{"en", "zh", "es", "ar", "fr", "ru", "ja"} {
		m := regexp.MustCompile(`(?m)^  ` + lang + `: \{(.*(?:\n        .*)*)\},`).FindStringSubmatch(src)
		if m == nil {
			t.Errorf("no %s entry in the sign-in page", lang)
			continue
		}
		for _, k := range keys {
			if !regexp.MustCompile(`\b` + k + `:'`).MatchString(m[1]) {
				t.Errorf("%s lacks %q", lang, k)
			}
		}
	}
	if !strings.Contains(src, `dir = lang === 'ar' ? 'rtl'`) {
		t.Error("Arabic must set dir=rtl")
	}
}

// A login body sent one byte at a time is cut off at the login deadline, not
// at the server's longer read timeout.
func TestLoginTrickleCutAtLoginDeadline(t *testing.T) {
	old := loginBodyWait
	loginBodyWait = 300 * time.Millisecond
	t.Cleanup(func() { loginBodyWait = old })
	ts := httptest.NewServer(authTestMux(t))
	defer ts.Close()
	conn, err := net.Dial("tcp", strings.TrimPrefix(ts.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprint(conn, "POST /api/login HTTP/1.1\r\nHost: fp.local\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{")
	start := time.Now()
	buf := make([]byte, 1)
	for time.Since(start) < 5*time.Second {
		conn.SetWriteDeadline(time.Now().Add(time.Second))
		if _, err := conn.Write([]byte(" ")); err != nil {
			break
		}
		conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		if n, err := conn.Read(buf); n > 0 || (err != nil && !isTimeout(err)) {
			break
		}
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("a trickling login body held the connection for %v", d)
	}
}
