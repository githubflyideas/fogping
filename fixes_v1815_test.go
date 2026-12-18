package main

import (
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
