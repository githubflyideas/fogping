package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

// Regression: join-code guessing and node-token polling use separate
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

// Regression: chained (B->C, A->B) and swapped (A->B, B->A) renames in
// one leader configuration apply cleanly instead of clashing on names.
func TestChainedAndSwappedRenames(t *testing.T) {
	s := newTestStore(t)
	apply := func(ws ...wireTarget) applyResult {
		t.Helper()
		res, err := s.applyLeaderConfig(leaderConfig{Protocol: 1, Targets: ws})
		if err != nil {
			t.Fatalf("apply: %v", err)
		}
		if len(res.Conflicts) != 0 {
			t.Fatalf("conflicts: %+v", res.Conflicts)
		}
		return res
	}
	nameOf := func(u byte) string {
		t.Helper()
		var name string
		if err := s.db.QueryRow(`SELECT name FROM targets WHERE uid=?`, uid(u)).Scan(&name); err != nil {
			t.Fatalf("uid %c: %v", u, err)
		}
		return name
	}

	apply(wire('a', "alpha"), wire('b', "beta"))
	// Chained: beta -> gamma, alpha -> beta in one batch.
	apply(wire('a', "beta"), wire('b', "gamma"))
	if nameOf('a') != "beta" || nameOf('b') != "gamma" {
		t.Fatalf("chained rename: a=%s b=%s", nameOf('a'), nameOf('b'))
	}
	// Swapped: beta <-> gamma in one batch.
	apply(wire('a', "gamma"), wire('b', "beta"))
	if nameOf('a') != "gamma" || nameOf('b') != "beta" {
		t.Fatalf("swapped rename: a=%s b=%s", nameOf('a'), nameOf('b'))
	}
	var parked int
	s.db.QueryRow(`SELECT COUNT(*) FROM targets WHERE name LIKE char(0) || 'park:%'`).Scan(&parked)
	if parked != 0 {
		t.Fatalf("%d rows left parked", parked)
	}
}

// Regression: a failed flush requeues buffered rounds instead of
// dropping them; the next successful flush writes them all.
func TestFlushRequeuesOnTransientError(t *testing.T) {
	s, err := NewStore(t.TempDir(), []TargetCfg{tcpTarget("t1")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	for i := 0; i < 3; i++ {
		if err := s.Append("t1", Round{T: 1700000000 + int64(i*60), S: 10, R: 10, MS: []float64{1}}); err != nil {
			t.Fatal(err)
		}
	}
	// Break the rounds table so the flush fails transiently.
	if _, err := s.db.Exec(`ALTER TABLE rounds RENAME TO rounds_gone`); err != nil {
		t.Fatal(err)
	}
	if err := s.Flush(); err == nil {
		t.Fatal("flush against missing table succeeded")
	}
	s.wmu.Lock()
	pending := len(s.pending)
	s.wmu.Unlock()
	if pending != 3 {
		t.Fatalf("pending after failed flush = %d, want 3 (rounds dropped)", pending)
	}
	if _, err := s.db.Exec(`ALTER TABLE rounds_gone RENAME TO rounds`); err != nil {
		t.Fatal(err)
	}
	if err := s.Flush(); err != nil {
		t.Fatalf("flush after recovery: %v", err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM rounds`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("rounds written = %d, want 3", n)
	}
}

func TestStripIPv4Header(t *testing.T) {
	if _, ok := stripIPv4Header(make([]byte, 19)); ok {
		t.Error("accepted packet shorter than 20 bytes")
	}
	// IHL = 0 (0 bytes) and IHL = 4 (16 bytes) are invalid IPv4 header lengths.
	for _, ihl := range []byte{0, 4} {
		pkt := make([]byte, 32)
		pkt[0] = 0x40 | ihl
		if _, ok := stripIPv4Header(pkt); ok {
			t.Errorf("accepted invalid IHL=%d", ihl)
		}
	}
	// Exact header length with zero payload bytes must be rejected.
	empty := make([]byte, 20)
	empty[0] = 0x45
	if _, ok := stripIPv4Header(empty); ok {
		t.Error("accepted packet with zero payload after IPv4 header")
	}
	// Standard 20-byte header and 24-byte header with options.
	std := make([]byte, 28)
	std[0] = 0x45
	std[20] = 0xAA
	payload, ok := stripIPv4Header(std)
	if !ok || len(payload) != 8 || payload[0] != 0xAA {
		t.Fatalf("standard 20-byte header: ok=%v len=%d", ok, len(payload))
	}
	opts := make([]byte, 30)
	opts[0] = 0x46 // 24 bytes
	opts[24] = 0xBB
	payload, ok = stripIPv4Header(opts)
	if !ok || len(payload) != 6 || payload[0] != 0xBB {
		t.Fatalf("24-byte header with options: ok=%v len=%d", ok, len(payload))
	}
}

// Regression: when one revision drops a synced target and sends a new one
// under the same name (another uid), the new one is applied at once instead
// of being reported as a clash with the target being dropped, which left
// neither probed until the leader's next revision.
func TestSyncReplacesTargetUnderTheSameName(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.applyLeaderConfig(leaderConfig{Protocol: 1, Targets: []wireTarget{wire('a', "x")}}); err != nil {
		t.Fatal(err)
	}
	res, err := s.applyLeaderConfig(leaderConfig{Protocol: 1, Targets: []wireTarget{wire('b', "x")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Conflicts) != 0 {
		t.Fatalf("conflicts: %+v", res.Conflicts)
	}
	var uid string
	var active int
	if err := s.db.QueryRow(`SELECT uid, active FROM targets WHERE name='x'`).Scan(&uid, &active); err != nil {
		t.Fatal(err)
	}
	if uid != wire('b', "x").UID || active != 1 {
		t.Fatalf("x is uid %s active %d, want the new target active", uid, active)
	}
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM targets WHERE active=1`).Scan(&n)
	if n != 1 {
		t.Fatalf("%d active targets, want 1", n)
	}
}
