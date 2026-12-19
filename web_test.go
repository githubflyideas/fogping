package main

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Pages gzip when accepted.
func TestPageGzip(t *testing.T) {
	h := page("index.html")
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	w := httptest.NewRecorder()
	h(w, req)
	if w.Header().Get("Content-Encoding") != "gzip" || w.Body.Len() >= 100000 {
		t.Fatalf("gzip: enc=%q len=%d", w.Header().Get("Content-Encoding"), w.Body.Len())
	}
}

func TestOversizeBodyIs413(t *testing.T) {
	h, session, _ := apiHarness(t)
	big := `{"type":"icmp","host":"` + strings.Repeat("a", 20<<10) + `"}`
	for _, path := range []string{"/api/targets", "/api/login"} {
		s := session
		if path == "/api/login" {
			s = ""
		}
		w := apiCall(h, "POST", path, big, s, "")
		if w.Code != 413 || !strings.Contains(w.Body.String(), `"too_large"`) {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
		checkAPIResponse(t, path, w)
	}
}

func TestWebServerTimeouts(t *testing.T) {
	srv := newWebServer(&Config{Listen: "127.0.0.1:0"}, nil, nil, nil)
	if srv.ReadTimeout == 0 || srv.WriteTimeout == 0 || srv.ReadHeaderTimeout == 0 || srv.MaxHeaderBytes == 0 {
		t.Errorf("the server must bound reads, writes and headers: %+v", srv)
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

func TestInternalErrorsDoNotLeakStorageText(t *testing.T) {
	w := httptest.NewRecorder()
	internalErr(w, fmt.Errorf("SQLITE_BUSY: database is locked (table cluster_nodes)"))
	if w.Code != 500 || strings.Contains(w.Body.String(), "SQLITE") || strings.Contains(w.Body.String(), "cluster_nodes") {
		t.Errorf("%d %s", w.Code, w.Body.String())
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
