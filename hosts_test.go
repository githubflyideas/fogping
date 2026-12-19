package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Behind a reverse proxy without a login, one flag names the proxy's host
// name and both reads and writes work through it; any other name is still
// refused (DNS rebinding), and the refusal says exactly what to add.
func TestAllowHostLetsAProxyNameThrough(t *testing.T) {
	hosts, err := parseAllowHosts(" FogPing.Example.com. , mon.lan ")
	if err != nil || len(hosts) != 2 || hosts[0] != "fogping.example.com" || hosts[1] != "mon.lan" {
		t.Fatalf("parse: %v %v", hosts, err)
	}
	for _, bad := range []string{"*.example.com", "http://x.example", "x.example/path", "a b", "-x.example", strings.Repeat("a", 64) + ".example", strings.Repeat("a.", 130) + "x"} {
		if _, err := parseAllowHosts(bad); err == nil || !strings.Contains(err.Error(), "--allow-host") {
			t.Errorf("%q accepted: %v", bad, err)
		}
	}
	if _, err := parseAllowHosts(strings.Repeat("a.example,", maxAllowHosts+1)); err == nil {
		t.Error("more than maxAllowHosts accepted")
	}

	s := newTestStore(t)
	run := NewRunner(ProbeCfg{Packets: 1, TimeoutMs: 50}, s, NewDetector(s))
	h := newMux(&Config{Editable: true, Listen: "127.0.0.1:8518", AllowHosts: hosts}, s, run, nil)
	do := func(method, host, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api/targets", strings.NewReader(body))
		req.Host = host
		if body != "" {
			req.Header.Set("Origin", "https://"+host)
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	for _, host := range []string{"fogping.example.com", "FOGPING.example.com:443", "fogping.example.com.", "mon.lan:8518"} {
		if w := do("GET", host, ""); w.Code != http.StatusOK {
			t.Errorf("GET via %s: %d %s", host, w.Code, w.Body)
		}
	}
	if w := do("POST", "fogping.example.com", `{"name":"a","type":"tcp","host":"127.0.0.1","port":1,"interval_sec":3600}`); w.Code != http.StatusOK {
		t.Errorf("POST via allowed host: %d %s", w.Code, w.Body)
	}
	for _, host := range []string{"evil.example", "fogping.example.com.evil.example", "xfogping.example.com"} {
		w := do("GET", host, "")
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "--allow-host="+strings.Split(host, ":")[0]) {
			t.Errorf("GET via %s: %d %s", host, w.Code, w.Body)
		}
		if w := do("POST", host, `{"name":"b","type":"tcp","host":"127.0.0.1","port":1,"interval_sec":3600}`); w.Code != http.StatusForbidden {
			t.Errorf("POST via %s: %d", host, w.Code)
		}
	}
	// A Host that is not a plain name is not echoed back as advice.
	if w := do("GET", "ev<il>.example", ""); w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "<il>") {
		t.Errorf("odd host: %d %s", w.Code, w.Body)
	}
}

// DNS rebinding: a page on an attacker's domain that resolves to 127.0.0.1
// sends Origin and Host both set to that domain, so sameOrigin passes. Without
// a login, writes must then still be refused unless the Host is an IP literal
// or localhost; with a login the session cookie never reaches such a domain.
func TestWritesWithoutLoginRefuseDomainHosts(t *testing.T) {
	s, _ := NewStore(t.TempDir(), nil)
	defer s.Close()
	run := NewRunner(ProbeCfg{Packets: 1, TimeoutMs: 50}, s, NewDetector(s))
	h := newMux(&Config{Editable: true, Listen: "127.0.0.1:8518"}, s, run, nil)
	body := `{"name":"x","type":"tcp","host":"127.0.0.1","port":1,"interval_sec":3600}`
	for _, tc := range []struct {
		host string
		want int
	}{
		{"evil.example:8518", http.StatusForbidden},
		{"fogping.lan", http.StatusForbidden},
		{"localhost:8518", http.StatusOK},
		{"127.0.0.1:8518", http.StatusOK},
		{"[::1]:8518", http.StatusOK},
		{"192.168.1.20:8518", http.StatusOK},
	} {
		req := httptest.NewRequest("POST", "/api/targets", strings.NewReader(strings.Replace(body, `"x"`, `"`+strings.NewReplacer(":", "", "[", "", "]", "", ".", "").Replace(tc.host)+`"`, 1)))
		req.Host = tc.host
		req.Header.Set("Origin", "http://"+tc.host)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("Host %s: got %d, want %d (%s)", tc.host, w.Code, tc.want, w.Body)
		}
	}
	for _, hp := range []string{"", "localhost", "LOCALHOST:1", "10.0.0.1", "[fe80::1]:80"} {
		if !literalHost(hp) {
			t.Errorf("literalHost(%q) = false", hp)
		}
	}
	for _, hp := range []string{"evil.example", "localhost.evil.example:80", "127.0.0.1.nip.io", "1.2.3.4.evil"} {
		if literalHost(hp) {
			t.Errorf("literalHost(%q) = true", hp)
		}
	}
}

// Hostname:port in the host field is refused; IPv6 still works.
func TestValidURLHostRejectsHostPort(t *testing.T) {
	if validURLHost("example.com:8080") {
		t.Fatal("hostname:port accepted")
	}
	if !validURLHost("example.com") || !validURLHost("2001:db8::1") || !validURLHost("1.1.1.1") {
		t.Fatal("valid host refused")
	}
}

// No-login reads refuse a non-literal Host (DNS rebinding).
func TestNoLoginReadRefusesRebindingHost(t *testing.T) {
	s := newTestStore(t)
	mux := newMux(&Config{Editable: true}, s, NewRunner(ProbeCfg{IntervalSec: 60, Packets: 1, TimeoutMs: 50}, s, NewDetector(s)), nil)
	req := httptest.NewRequest("GET", "/api/targets", nil)
	req.Host = "rebind.attacker.example:8518"
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("rebinding read: %d, want 403", w.Code)
	}
	req = httptest.NewRequest("GET", "/api/targets", nil)
	req.Host = "127.0.0.1:8518"
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("localhost read: %d, want 200", w.Code)
	}
}

func TestNumericButNotIPHostsAreRefused(t *testing.T) {
	for _, bad := range []string{"999.999.999.999", "1.2.3", "300.1.1.1", "123", "1.2.3.4.5"} {
		tg := TargetCfg{Type: typeICMP, Host: bad}
		if err := normalizeTarget(&tg); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	for _, ok := range []string{"10.0.0.1", "example.org", "1e100.net", "::1", "2001:db8::1", "a1.example"} {
		tg := TargetCfg{Type: typeICMP, Host: ok}
		if err := normalizeTarget(&tg); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
}

// rawCall posts a body with an explicit Content-Type (empty means none at all).
func rawCall(h http.Handler, method, path string, body io.Reader, contentType string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://127.0.0.1:8518"+path, body)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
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
