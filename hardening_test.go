package main

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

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

func TestWebServerTimeouts(t *testing.T) {
	srv := newWebServer(&Config{Listen: "127.0.0.1:0"}, nil, nil, nil)
	if srv.ReadTimeout == 0 || srv.WriteTimeout == 0 || srv.ReadHeaderTimeout == 0 || srv.MaxHeaderBytes == 0 {
		t.Errorf("the server must bound reads, writes and headers: %+v", srv)
	}
}

func TestClientHostTrustedProxy(t *testing.T) {
	ps, err := parseTrustedProxies("127.0.0.1, 10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	trustedProxies.Store(&ps)
	t.Cleanup(func() { trustedProxies.Store(nil) })
	req := func(remote, xff string) *http.Request {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = remote
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		return r
	}
	for _, c := range []struct{ remote, xff, want string }{
		{"127.0.0.1:5000", "203.0.113.7", "203.0.113.7"},
		{"127.0.0.1:5000", "6.6.6.6, 203.0.113.7", "203.0.113.7"},  // what the client wrote further left is not believed
		{"127.0.0.1:5000", "203.0.113.7, 10.1.2.3", "203.0.113.7"}, // a trusted proxy in the chain is skipped
		{"127.0.0.1:5000", "", "127.0.0.1"},                        // no header: the proxy itself
		{"127.0.0.1:5000", "not-an-address", "127.0.0.1"},          // malformed: charged to the proxy
		{"198.51.100.1:5000", "203.0.113.7", "198.51.100.1"},       // an untrusted peer cannot choose its address
		{"[::ffff:127.0.0.1]:5000", "203.0.113.7", "203.0.113.7"},  // v4-mapped peer
	} {
		if got := clientHost(req(c.remote, c.xff)); got != c.want {
			t.Errorf("peer %s xff %q: %q, want %q", c.remote, c.xff, got, c.want)
		}
	}
	if _, err := parseTrustedProxies("nonsense"); err == nil {
		t.Error("a bad entry was accepted")
	}
	trustedProxies.Store(nil)
	if got := clientHost(req("127.0.0.1:5000", "203.0.113.7")); got != "127.0.0.1" {
		t.Errorf("with no proxy trusted the header was read: %q", got)
	}
}

func TestSeriesRangeParamsAreChecked(t *testing.T) {
	h := authTestMux(t)
	w := authDo(h, "POST", "/api/login", `{"User":"admin","Pass":"right"}`, "", "198.51.100.20:1")
	ck := sessionCookie(w)
	for _, q := range []string{"from=abc&to=def", "from=100&to=nope", "from=-5&to=10", "from=200&to=100"} {
		if w := authDo(h, "GET", "/api/series?target=x&"+q, "", ck, ""); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", q, w.Code)
		}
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

func TestSameOriginSchemeBehindTLS(t *testing.T) {
	r := httptest.NewRequest("POST", "http://127.0.0.1:8518/api/x", nil)
	r.Header.Set("X-Forwarded-Proto", "https")
	r.Header.Set("Origin", "http://127.0.0.1:8518")
	if sameOrigin(r) {
		t.Error("a plain-http origin was accepted on a page served over TLS")
	}
	r.Header.Set("Origin", "https://127.0.0.1:8518")
	if !sameOrigin(r) {
		t.Error("the https origin was refused")
	}
}

func TestStoreFilesAreOwnerOnly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	s, err := NewStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.CreateTarget(tcpTarget("a"))
	for _, name := range []string{"fogping.db", "fogping.db-wal", "fogping.db-shm"} {
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			continue // WAL files exist only while there is something in them
		}
		if fi.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s is %v: others can read it", name, fi.Mode().Perm())
		}
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm()&0o077 != 0 {
		t.Errorf("the new data directory is %v", fi.Mode().Perm())
	}
}

func TestEveryConnectionGetsThePragmas(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	var conns [4]interface{ Close() error }
	for i := range conns {
		c, err := s.db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		conns[i] = c
		var temp, cache int
		if err := c.QueryRowContext(ctx, "PRAGMA temp_store").Scan(&temp); err != nil || temp != 2 {
			t.Errorf("connection %d temp_store = %d, %v; want 2 (memory)", i, temp, err)
		}
		if err := c.QueryRowContext(ctx, "PRAGMA cache_size").Scan(&cache); err != nil || cache != -32000 {
			t.Errorf("connection %d cache_size = %d, %v", i, cache, err)
		}
	}
	for _, c := range conns {
		c.Close()
	}
}

// Flushes from the loop, a full buffer and Close can meet; every round must land once.
func TestConcurrentFlushLosesNothing(t *testing.T) {
	s := newTestStore(t)
	tg := tcpTarget("busy")
	if err := s.EnsureTarget(tg); err != nil {
		t.Fatal(err)
	}
	const writers, each = 8, 60
	var wg sync.WaitGroup
	base := time.Now().Unix() - 100000
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < each; i++ {
				s.Append(tg.Name, Round{T: base + int64(w*each+i), S: 1, R: 1, MS: []float64{1}})
				if i%7 == 0 {
					s.Flush()
				}
			}
		}(w)
	}
	wg.Wait()
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM rounds`).Scan(&n)
	if n != writers*each {
		t.Errorf("%d rounds stored, want %d", n, writers*each)
	}
}

func TestRunnerStopEndsEveryLoop(t *testing.T) {
	s := newTestStore(t)
	run := NewRunner(ProbeCfg{IntervalSec: 3600, Packets: 1, TimeoutMs: 50}, s, NewDetector(s))
	if _, err := s.CreateTarget(tcpTarget("one")); err != nil {
		t.Fatal(err)
	}
	if err := run.Reload(); err != nil {
		t.Fatal(err)
	}
	run.Stop()
	run.Stop() // twice is fine
	if len(run.live) != 0 {
		t.Errorf("%d loops still registered", len(run.live))
	}
}

func TestReportBodyIsChecked(t *testing.T) {
	h := newClusterHarness(t)
	f, err := h.join(t, "osaka", h.code(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	post := func(ct, body string) int {
		req, _ := http.NewRequest("POST", h.srv.URL+"/api/cluster/report", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+f.Token)
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if c := post("text/plain", `{"protocol":1,"targets":[],"rounds":[]}`); c != http.StatusUnsupportedMediaType {
		t.Errorf("text/plain: %d, want 415", c)
	}
	if c := post("application/json", `{"protocol":1,"pad":"`+strings.Repeat("x", reportBodyMax+10)+`"}`); c != http.StatusRequestEntityTooLarge {
		t.Errorf("oversize: %d, want 413", c)
	}
	if c := post("application/json", `{"protocol":1,"targets":[],"rounds":[]}`); c != http.StatusOK {
		t.Errorf("an empty report: %d, want 200", c)
	}
}

func TestInternalErrorsDoNotLeakStorageText(t *testing.T) {
	w := httptest.NewRecorder()
	internalErr(w, fmt.Errorf("SQLITE_BUSY: database is locked (table cluster_nodes)"))
	if w.Code != 500 || strings.Contains(w.Body.String(), "SQLITE") || strings.Contains(w.Body.String(), "cluster_nodes") {
		t.Errorf("%d %s", w.Code, w.Body.String())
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

// Middleware wrappers must let http.ResponseController reach the connection,
// or deadlines set by a handler silently do nothing.
func TestAPIWriterUnwraps(t *testing.T) {
	rec := httptest.NewRecorder()
	if err := http.NewResponseController(&apiWriter{ResponseWriter: rec}).Flush(); err != nil {
		t.Fatalf("ResponseController through apiWriter: %v", err)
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

func isTimeout(err error) bool {
	ne, ok := err.(net.Error)
	return ok && ne.Timeout()
}

// Over HTTPS (directly or behind a proxy that says so) browsers are told to
// stay on HTTPS; over plain HTTP no such header is sent.
func TestHSTSOnlyOverTLS(t *testing.T) {
	h := securityHeaders(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	ps, _ := parseTrustedProxies("10.0.0.1")
	trustedProxies.Store(&ps)
	t.Cleanup(func() { trustedProxies.Store(nil) })
	for _, c := range []struct {
		peer, proto string
		want        bool
	}{{"10.0.0.1:1", "", false}, {"10.0.0.1:1", "https", true}, {"192.0.2.9:1", "https", false}} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.peer
		if c.proto != "" {
			r.Header.Set("X-Forwarded-Proto", c.proto)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if got := w.Header().Get("Strict-Transport-Security") != ""; got != c.want {
			t.Errorf("peer %s proto %q: HSTS %v, want %v", c.peer, c.proto, got, c.want)
		}
	}
}

// After Stop nothing restarts the probes (a sync that lands late calls
// Reload), and Wait sees every loop end.
func TestRunnerStaysStoppedAndDrains(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateTarget(TargetCfg{Name: "A", Type: typeTCP, Host: "127.0.0.1", Port: 9}); err != nil {
		t.Fatal(err)
	}
	r := NewRunner(ProbeCfg{IntervalSec: 1, Packets: 1, TimeoutMs: 50}, s, NewDetector(s))
	if err := r.Reload(); err != nil {
		t.Fatal(err)
	}
	if len(r.Targets()) != 1 {
		t.Fatalf("running before Stop: %d, want 1", len(r.Targets()))
	}
	r.Stop()
	if err := r.Reload(); err != nil {
		t.Fatal(err)
	}
	if n := len(r.Targets()); n != 0 {
		t.Fatalf("%d probe loops running after Stop and a late Reload", n)
	}
	if !r.Wait(5 * time.Second) {
		t.Fatal("probe loops did not end")
	}
}

// A follower that has left sends no more reports, even with a backlog.
func TestNoReportAfterLeaving(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Write([]byte(`{"ok":true,"accepted":0,"dropped":0}`))
	}))
	defer srv.Close()
	c := newFollower(clusterFile{Leader: srv.URL, Token: "t"})
	c.quitOnce.Do(func() { close(c.quit) })
	if _, err := c.reportOnce(newTestStore(t)); err != nil {
		t.Fatal(err)
	}
	if hits != 0 {
		t.Fatalf("%d reports sent after leaving", hits)
	}
}

// Reading the follower configuration must not wait for a writer: it is a
// read-only snapshot. (A report batch's snapshot is read the same way; the
// batch also writes, and that part waits its turn.)
func TestSnapshotReadsDoNotWaitForWriters(t *testing.T) {
	s := newTestStore(t)
	w, err := s.db.Begin() // BEGIN IMMEDIATE: holds the write lock
	if err != nil {
		t.Fatal(err)
	}
	defer w.Rollback()
	start := time.Now()
	if _, err := s.leaderConfig(); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("snapshot reads waited %v for a writer", d)
	}
}

func TestRetentionRunsOnceADayEvenIfLate(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 12, 18, h, m, 0, 0, time.Local) }
	if _, due := retentionDue("", at(0, 4)); due {
		t.Error("ran before 00:05")
	}
	day, due := retentionDue("", at(0, 7)) // the 00:05 check was missed
	if !due {
		t.Fatal("a missed 00:05 skipped the day")
	}
	if _, due := retentionDue(day, at(13, 0)); due {
		t.Error("ran twice in a day")
	}
	if _, due := retentionDue("", at(10, 0)); !due {
		t.Error("a restart during the day never cleans up that day")
	}
}

// A 200 that is not the leader's answer (a proxy's maintenance page, a
// captive portal) is not an acknowledgement: nothing is marked reported.
func TestReportNeedsTheLeadersAck(t *testing.T) {
	for _, body := range []string{"down for maintenance", `{"ok":true}`, `{}`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(body))
		}))
		c := newFollower(clusterFile{Leader: srv.URL, Token: "t"})
		if _, err := c.reportOnce(newTestStore(t)); err == nil {
			t.Errorf("answer %q taken as an acknowledgement", body)
		}
		srv.Close()
	}
}
