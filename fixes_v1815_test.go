package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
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

// A join code's lost-reply retry may only hand a fresh token to a node that
// never used its first one, and never one that was revoked; a multi-use code
// remembers every node it admitted, not only the last.
func TestJoinRetryNeverTakesOverALiveNode(t *testing.T) {
	h := newClusterHarness(t)
	if _, err := h.reg.install(goldenLicense, time.Now()); err != nil { // 10 nodes: room for every step
		t.Fatal(err)
	}
	type joined struct {
		NodeID int64  `json:"node_id"`
		Token  string `json:"token"`
	}
	join := func(code, name string) (int, joined) {
		resp := h.call(t, "POST", "/api/cluster/join", `{"code":"`+code+`","node_name":"`+name+`"}`)
		var j joined
		json.NewDecoder(resp.Body).Decode(&j)
		return resp.StatusCode, j
	}
	pull := func(token string) int {
		req, _ := http.NewRequest("GET", h.srv.URL+"/api/cluster/config", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}

	// One-use code, node in service: a replay must not replace its token.
	code := h.code(t, `{"uses":1,"ttl_minutes":10}`)
	st, a := join(code, "n1")
	if st != 200 || pull(a.Token) != 200 {
		t.Fatalf("first join: %d", st)
	}
	if st, _ := join(code, "n1"); st != http.StatusForbidden {
		t.Errorf("replay after use: %d, want 403", st)
	}
	if pull(a.Token) != 200 {
		t.Error("the live node's token was replaced")
	}

	// Multi-use code: a live same-name node is a name clash.
	multi := h.code(t, `{"uses":5,"ttl_minutes":10}`)
	st, b := join(multi, "n2")
	if st != 200 || pull(b.Token) != 200 {
		t.Fatalf("n2 join: %d", st)
	}
	if st, _ := join(multi, "n2"); st != http.StatusConflict {
		t.Errorf("second n2 after use: %d, want 409", st)
	}
	if pull(b.Token) != 200 {
		t.Error("n2's token was replaced")
	}

	// Lost replies for two nodes of one code: both retries work.
	st, c := join(multi, "n3")
	st2, _ := join(multi, "n4")
	if st != 200 || st2 != 200 {
		t.Fatalf("n3/n4: %d %d", st, st2)
	}
	st, c2 := join(multi, "n3")
	if st != 200 || c2.NodeID != c.NodeID || pull(c2.Token) != 200 || pull(c.Token) == 200 {
		t.Errorf("n3 retry: %d %+v (first %+v)", st, c2, c)
	}

	// Revoked before it ever pulled: a replay gets no token.
	st, d := join(multi, "n5")
	if st != 200 {
		t.Fatalf("n5: %d", st)
	}
	if err := h.leader.revokeNode(d.NodeID); err != nil {
		t.Fatal(err)
	}
	if st, d2 := join(multi, "n5"); st == 200 && d2.NodeID == d.NodeID {
		t.Errorf("replay after revoke returned a token for the revoked node")
	}
}

func TestJoinCodesForgetSpentEntries(t *testing.T) {
	j := newJoinCodes()
	now := time.Unix(1_700_000_000, 0)
	ok := func() (int64, error) { return 1, nil }
	for i := 0; i < 10; i++ {
		code, _ := j.issue(time.Minute, 1, now)
		j.use(code, "n", now, ok, func(int64) (bool, error) { return true, nil })
	}
	j.issue(time.Minute, 1, now.Add(2*time.Minute))
	if len(j.spent) != 0 {
		t.Errorf("%d expired spent entries kept", len(j.spent))
	}
}

// A target stopped on a follower stays in node_targets (its history is
// kept), but the leader neither counts, lists nor resolves it as running.
func TestLeaderHidesStoppedFollowerTargets(t *testing.T) {
	s := newTestStore(t)
	now := time.Now()
	id, err := s.addNode("sh-01", sha256Hex("t"), now, 3)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []struct {
		uid, name string
		active    int
	}{{"u-run", "running", 1}, {"u-stop", "stopped", 0}} {
		if _, err := s.db.Exec(`INSERT INTO node_targets(node_id, uid, name, type, host, port, interval_sec, pace, grp, origin, last_t, active)
			VALUES (?, ?, ?, 'tcp', '192.0.2.1', 80, 60, 0, '', 'local', 0, ?)`, id, r.uid, r.name, r.active); err != nil {
			t.Fatal(err)
		}
	}
	sites, err := s.listSites(roleLeader, 0, now)
	if err != nil || len(sites) != 2 || sites[1].TargetCount != 1 {
		t.Errorf("sites: %+v %v", sites, err)
	}
	ts, err := s.nodeTargets(id)
	if err != nil || len(ts) != 1 || ts[0].Name != "running" {
		t.Errorf("node targets: %+v %v", ts, err)
	}
	if _, ok := s.nodeTargetUID(id, "stopped"); ok {
		t.Error("a stopped target resolved by name")
	}
	if _, ok := s.nodeTargetUID(id, "u-stop"); ok {
		t.Error("a stopped target resolved by uid")
	}
	if uid, ok := s.nodeTargetUID(id, "running"); !ok || uid != "u-run" {
		t.Errorf("running: %q %v", uid, ok)
	}
}

// A parked row whose rename failed and whose old name was taken meanwhile
// must still end with a legal name: never the NUL park name.
func TestUnparkNeverStoresTheParkName(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.applyLeaderConfig(leaderConfig{Revision: 1, Targets: []wireTarget{
		wireT(uidA, "foo", "1.1.1.1"), wireT(uidB, "bar", "8.8.8.8"), wireT(uidD, "baz", "9.9.9.9")}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateTarget(tcpTarget("qux")); err != nil { // local C holds qux
		t.Fatal(err)
	}
	// A foo->baz, B bar->foo, D baz->qux (clashes with local qux).
	if _, err := s.applyLeaderConfig(leaderConfig{Revision: 2, Targets: []wireTarget{
		wireT(uidA, "baz", "1.1.1.1"), wireT(uidB, "foo", "8.8.8.8"), wireT(uidD, "qux", "9.9.9.9")}}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.db.Query(`SELECT name FROM targets`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var n string
		rows.Scan(&n)
		if n == "" || utf8.RuneCountInString(n) > 64 || strings.ContainsFunc(n, unicode.IsControl) {
			t.Errorf("stored name %q", n)
		}
		if seen[n] {
			t.Errorf("name %q twice", n)
		}
		seen[n] = true
	}
	rows.Close()
	// Once the clash is gone, the next sync gives every row the leader's name.
	if _, err := s.applyLeaderConfig(leaderConfig{Revision: 3, Targets: []wireTarget{
		wireT(uidA, "baz", "1.1.1.1"), wireT(uidB, "foo", "8.8.8.8"), wireT(uidD, "quux", "9.9.9.9")}}); err != nil {
		t.Fatal(err)
	}
	got := activeByUID(t, s)
	if got[uidA].Name != "baz" || got[uidB].Name != "foo" || got[uidD].Name != "quux" {
		t.Errorf("after the clash is gone: %+v", got)
	}
}

// Recent answers from memory when the ring covers the window (the dashboard
// asks every few seconds per target), and from the database when it does not.
func TestRecentReadsTheDatabaseOnlyWhenTheRingFallsShort(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if err := s.EnsureTarget(tcpTarget("fast")); err != nil {
		t.Fatal(err)
	}
	const n = 2 * ringCap // every 30 s for 24 h: twice what the ring holds
	for i := 0; i < n; i++ {
		s.Append("fast", Round{T: now - int64(n-i)*30, S: 1, R: 1, MS: []float64{1}})
	}
	before := s.rawReads.Load()
	if got := s.Recent("fast", now-600); len(got) != 20 {
		t.Errorf("last 10 minutes: %d rounds", len(got))
	}
	if s.rawReads.Load() != before {
		t.Error("a window inside the ring read the database")
	}
	if got := s.Recent("fast", now-int64(n)*30); len(got) != n {
		t.Errorf("full day before restart: %d rounds, want %d", len(got), n)
	}
	s.Close()

	// After a restart the ring is replayed from the database (cut to its cap).
	s, err = NewStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.EnsureTarget(tcpTarget("fast")); err != nil {
		t.Fatal(err)
	}
	before = s.rawReads.Load()
	if got := s.Recent("fast", now-600); len(got) != 20 {
		t.Errorf("after restart, last 10 minutes: %d", len(got))
	}
	if s.rawReads.Load() != before {
		t.Error("after restart, a window inside the replayed ring read the database")
	}
	if got := s.Recent("fast", now-int64(n)*30); len(got) != n {
		t.Errorf("after restart, full day: %d rounds, want %d", len(got), n)
	}
	if s.rawReads.Load() == before {
		t.Error("a window beyond the ring did not read the database")
	}

	// A renamed target keeps its fast path.
	s.RenameTargets(map[string]string{"fast": "quick"})
	before = s.rawReads.Load()
	if got := s.Recent("quick", now-600); len(got) != 20 || s.rawReads.Load() != before {
		t.Errorf("after rename: %d rounds, reads %d", len(got), s.rawReads.Load()-before)
	}
}
