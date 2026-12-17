package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func withPublicOnly(t *testing.T, on bool) {
	t.Helper()
	old := publicOnly.Load()
	publicOnly.Store(on)
	t.Cleanup(func() { publicOnly.Store(old) })
}

func TestCheckPublic(t *testing.T) {
	withPublicOnly(t, true)
	refused := []string{
		"169.254.169.254", "127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1",
		"100.64.0.1", "0.0.0.0", "224.0.0.1", "255.255.255.255", "198.18.0.1", "240.0.0.1",
		"::1", "fe80::1", "fc00::1", "::", "ff02::1", "2002:a00:1::1", "64:ff9b::a00:1", "2001:db8::1",
		"::ffff:10.0.0.1", "::ffff:169.254.169.254", "fd00:ec2::254",
	}
	for _, s := range refused {
		if err := checkPublic(net.ParseIP(s)); !errors.Is(err, errNotPublic) {
			t.Errorf("%s must be refused, got %v", s, err)
		}
	}
	for _, s := range []string{"8.8.8.8", "1.1.1.1", "93.184.216.34", "2606:4700:4700::1111", "::ffff:8.8.8.8"} {
		if err := checkPublic(net.ParseIP(s)); err != nil {
			t.Errorf("%s must be allowed: %v", s, err)
		}
	}
	if err := checkPublic(nil); !errors.Is(err, errNotPublic) {
		t.Errorf("a missing address must be refused, got %v", err)
	}
}

func TestCheckPublicOffAllowsEverything(t *testing.T) {
	withPublicOnly(t, false)
	if err := checkPublic(net.ParseIP("127.0.0.1")); err != nil {
		t.Fatal(err)
	}
	if err := guardConnect("tcp", "169.254.169.254:80", nil); err != nil {
		t.Fatal(err)
	}
}

func TestGuardConnectChecksTheDialedAddress(t *testing.T) {
	withPublicOnly(t, true)
	for _, a := range []string{"127.0.0.1:80", "[::1]:80", "169.254.169.254:80", "nonsense"} {
		if err := guardConnect("tcp", a, nil); !errors.Is(err, errNotPublic) {
			t.Errorf("%s: want refusal, got %v", a, err)
		}
	}
	if err := guardConnect("tcp", "8.8.8.8:53", nil); err != nil {
		t.Errorf("public address refused: %v", err)
	}
}

func TestPublicOnlyRefusesLoopbackTargets(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	defer srv.Close()
	host, ps, _ := net.SplitHostPort(srv.Listener.Addr().String())
	port := 0
	for _, c := range ps {
		port = port*10 + int(c-'0')
	}
	ctx := context.Background()

	// Mode off: the same targets work.
	withPublicOnly(t, false)
	if r, err := tcpRound(ctx, host, port, 2, time.Millisecond, time.Second); err != nil || r.R != 2 {
		t.Fatalf("mode off, tcp: %+v %v", r, err)
	}
	if r := httpRoundOf(t, httpTarget(t, srv, map[string]any{"scheme": "http"})); r.R != 3 {
		t.Fatalf("mode off, http: %+v", r)
	}

	withPublicOnly(t, true)
	if _, err := tcpRound(ctx, host, port, 2, time.Millisecond, time.Second); !errors.Is(err, errNotPublic) {
		t.Errorf("tcp: want refusal, got %v", err)
	}
	if _, err := icmpRound(ctx, host, 2, time.Millisecond, time.Second); !errors.Is(err, errNotPublic) {
		t.Errorf("icmp: want refusal, got %v", err)
	}
	r, err := httpRound(ctx, httpTarget(t, srv, map[string]any{"scheme": "http"}), 2, time.Millisecond, time.Second)
	if err == nil && r.R != 0 {
		t.Errorf("http reached a loopback server in public-only mode: %+v", r)
	}
}

func TestPublicOnlyRefusedWithExternalProbers(t *testing.T) {
	_, problems := prepare(startFlags{days: 30, probe: true, publicOnly: true}, nil, func(string) string { return "" })
	found := false
	for _, p := range problems {
		if containsStr(p.Error(), "--public-only") {
			found = true
		}
	}
	if !found {
		t.Fatalf("--public-only with --probes must be refused: %v", problems)
	}
	st, problems := prepare(startFlags{days: 30}, nil, func(k string) string {
		if k == "FOGPING_PUBLIC_ONLY" {
			return "1"
		}
		return ""
	})
	if !st.publicOnly {
		t.Fatalf("the environment variable must turn it on: %v", problems)
	}
}

func containsStr(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
