package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := NewStore(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func tcpTarget(name string) TargetCfg {
	return TargetCfg{Name: name, Type: "tcp", Host: "127.0.0.1", Port: 1, IntervalSec: 3600}
}

// The revision counts changes followers would see, and nothing else.
func TestRevisionCountsOnlyWhatFollowersSee(t *testing.T) {
	s := newTestStore(t)
	rev := s.clusterRevision()
	step := func(label string, want int64) {
		t.Helper()
		if got := s.clusterRevision(); got != rev+want {
			t.Fatalf("%s: revision %d, want %d", label, got, rev+want)
		}
		rev = s.clusterRevision()
	}
	a, err := s.CreateTarget(tcpTarget("a"))
	if err != nil {
		t.Fatal(err)
	}
	step("create", 1)
	if _, err := s.UpdateTarget(a); err != nil {
		t.Fatal(err)
	}
	step("update that changes nothing", 0)
	a.Group = "core"
	s.UpdateTarget(a)
	step("group change", 1)
	a.Name = "a2"
	s.UpdateTarget(a)
	step("rename", 1)
	s.DeactivateTarget(a.ID)
	step("delete", 1)
	s.db.Exec(`INSERT INTO targets(uid,name,origin,active) VALUES('` + strings.Repeat("b", 32) + `','synced-one','synced',1)`)
	step("a synced row (a follower's business)", 0)
	if err := s.ImportTargets([]TargetCfg{tcpTarget("i1"), tcpTarget("i2")}); err != nil {
		t.Fatal(err)
	}
	step("import of two", 2)
	// Every column a follower copies counts, and so does a row leaving the
	// leader's set by any road.
	for _, c := range []struct{ label, sql string }{
		{"host", `UPDATE targets SET host='127.0.0.2' WHERE name='i1'`},
		{"port", `UPDATE targets SET port=9 WHERE name='i1'`},
		{"origin", `UPDATE targets SET origin='synced' WHERE name='i1'`},
		{"row removed", `DELETE FROM targets WHERE name='i2'`},
	} {
		if _, err := s.db.Exec(c.sql); err != nil {
			t.Fatal(err)
		}
		step(c.label, 1)
	}
	s.db.Exec(`DELETE FROM targets WHERE name='synced-one'`)
	step("a synced row removed", 0)
}

type clusterHarness struct {
	leader      *Store
	leaderRun   *Runner
	srv         *httptest.Server
	followerDir string
	reg         *Registration
}

func newClusterHarness(t *testing.T) *clusterHarness {
	t.Helper()
	old := loginFailDelay
	loginFailDelay = 0
	t.Cleanup(func() { loginFailDelay = old })
	h := &clusterHarness{leader: newTestStore(t), followerDir: t.TempDir(), reg: loadRegistration(t.TempDir(), testLicenseKeys)}
	h.leaderRun = NewRunner(ProbeCfg{IntervalSec: 3600, Packets: 1, TimeoutMs: 50}, h.leader, NewDetector(h.leader))
	cfg := &Config{Editable: true, Cluster: newLeader(), Reg: h.reg}
	h.srv = httptest.NewServer(newMux(cfg, h.leader, h.leaderRun, nil))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *clusterHarness) call(t *testing.T, method, path, body string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(method, h.srv.URL+path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func (h *clusterHarness) code(t *testing.T, body string) string {
	t.Helper()
	resp := h.call(t, "POST", "/api/cluster/join-codes", body)
	var got struct {
		Code      string `json:"code"`
		ExpiresAt int64  `json:"expires_at"`
		Uses      int    `json:"uses"`
	}
	json.NewDecoder(resp.Body).Decode(&got)
	if resp.StatusCode != 200 || got.Code == "" {
		t.Fatalf("join code: %d %+v", resp.StatusCode, got)
	}
	return got.Code
}

func (h *clusterHarness) join(t *testing.T, name, code string) (clusterFile, error) {
	t.Helper()
	dir := filepath.Join(h.followerDir, name)
	os.MkdirAll(dir, 0o755)
	return joinCluster(context.Background(), dir, h.srv.URL, name, code, newFollower(clusterFile{}).client)
}

func TestJoinCodesAndNodeLimit(t *testing.T) {
	h := newClusterHarness(t)
	code := h.code(t, `{"uses":5,"ttl_minutes":10}`)

	f, err := h.join(t, "sh-01", code)
	if err != nil || f.NodeID == 0 || len(f.Token) != 64 {
		t.Fatalf("first join: %+v %v", f, err)
	}
	fi, err := os.Stat(filepath.Join(h.followerDir, "sh-01", clusterFileName))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("cluster.json must be owner-only: %v %v", fi.Mode(), err)
	}
	raw, _ := os.ReadFile(filepath.Join(h.followerDir, "sh-01", clusterFileName))
	if !strings.Contains(string(raw), f.Token) {
		t.Fatal("token not saved")
	}
	var stored string
	h.leader.db.QueryRow(`SELECT token_sha256 FROM cluster_nodes WHERE id=?`, f.NodeID).Scan(&stored)
	if stored != sha256Hex(f.Token) || strings.Contains(stored, f.Token) {
		t.Fatalf("leader must keep only the token's hash, got %q", stored)
	}

	// Running the same --join again does nothing: no code needed, same file.
	again, err := h.join(t, "sh-01", "")
	if err != nil || again != f {
		t.Fatalf("repeated join: %+v %v", again, err)
	}
	if _, err := joinCluster(context.Background(), filepath.Join(h.followerDir, "sh-01"), "http://other.example:8518", "sh-01", code, http.DefaultClient); err == nil ||
		!strings.Contains(err.Error(), "--leave") {
		t.Fatalf("joining a second leader must be refused: %v", err)
	}

	// A taken name is refused, from another host too.
	dup := filepath.Join(h.followerDir, "elsewhere")
	os.MkdirAll(dup, 0o755)
	if _, err := joinCluster(context.Background(), dup, h.srv.URL, "sh-01", h.code(t, ""), http.DefaultClient); err == nil ||
		!strings.Contains(err.Error(), "already in the cluster") {
		t.Fatalf("a taken node name must be refused: %v", err)
	}
	sh02, err := h.join(t, "sh-02", code)
	if err != nil {
		t.Fatal(err) // 2 followers now
	}
	if _, err := h.join(t, "sh-03", code); err == nil || !strings.Contains(err.Error(), "registration") {
		t.Fatalf("a fourth node must be refused for registration: %v", err)
	}
	nodes, _ := h.leader.clusterNodes()
	if len(nodes) != 2 {
		t.Fatalf("nodes after the refusal: %+v", nodes)
	}
	// Revoking one makes room; the same code still has uses left.
	if resp := h.call(t, "DELETE", "/api/cluster/nodes/"+itoa64(nodes[0].ID), ""); resp.StatusCode != 200 {
		t.Fatalf("revoke: %d", resp.StatusCode)
	}
	if _, err := h.join(t, "sh-03", code); err != nil {
		t.Fatalf("join after a revoke: %v", err)
	}
	// sh-02 in service (it has pulled): the same code and name again is a
	// clash, not a lost-reply retry that would take its token.
	h.leader.touchNode(sh02.NodeID, 0, "", "", time.Now())
	dir := filepath.Join(h.followerDir, "x")
	os.MkdirAll(dir, 0o755)
	if _, err := joinCluster(context.Background(), dir, h.srv.URL, "sh-02", code, http.DefaultClient); err == nil ||
		!strings.Contains(err.Error(), "already in the cluster") {
		t.Fatalf("expected a refusal, got %v", err)
	}
}

func TestJoinCodeIsSpentAndExpires(t *testing.T) {
	j := newJoinCodes()
	now := time.Now()
	code, _ := j.issue(time.Minute, 1, now)
	ok := func() (int64, error) { return 7, nil }
	reissue := func(id int64) (bool, error) { return true, nil }
	if _, err := j.use(code, "n1", now, ok, reissue); err != nil {
		t.Fatal(err)
	}
	if _, err := j.use(code, "other", now, ok, reissue); err != errBadCode {
		t.Fatalf("one-use code used twice: %v", err)
	}
	if id, err := j.use(code, "n1", now, ok, reissue); err != nil || id != 7 {
		t.Fatalf("lost-reply retry same code+name: id=%d err=%v", id, err)
	}
	code2, _ := j.issue(time.Minute, 3, now)
	if _, err := j.use(code2, "n2", now.Add(2*time.Minute), ok, reissue); err != errBadCode {
		t.Fatalf("expired code accepted: %v", err)
	}
	if _, err := j.use(strings.ToUpper(" "+code2+" "), "n2", now, ok, reissue); err != nil {
		t.Fatalf("a code typed in capitals with spaces: %v", err)
	}
	if _, err := j.use("nope", "n2", now, ok, reissue); err != errBadCode {
		t.Fatal("unknown code accepted")
	}
	// A refused admission keeps the use.
	code3, _ := j.issue(time.Minute, 1, now)
	if _, err := j.use(code3, "n3", now, func() (int64, error) { return 0, errNodeLimit }, reissue); err != errNodeLimit {
		t.Fatal(err)
	}
	if _, err := j.use(code3, "n3", now, ok, reissue); err != nil {
		t.Fatalf("the use went with the refusal: %v", err)
	}
}

func TestJoinCodeLimits(t *testing.T) {
	h := newClusterHarness(t)
	for _, b := range []string{`{"uses":101}`, `{"uses":-1}`, `{"ttl_minutes":1441}`, `{"ttl_minutes":-5}`, `{"bogus":1}`} {
		if resp := h.call(t, "POST", "/api/cluster/join-codes", b); resp.StatusCode != 400 {
			t.Errorf("%s: %d, want 400", b, resp.StatusCode)
		}
	}
	if resp := h.call(t, "POST", "/api/cluster/join", `{"code":"wrong","node_name":"x"}`); resp.StatusCode != 403 {
		t.Errorf("wrong code: %d, want 403", resp.StatusCode)
	}
	if resp := h.call(t, "POST", "/api/cluster/join", `{"code":"x","node_name":"self"}`); resp.StatusCode != 400 {
		t.Errorf(`node name "self": %d, want 400`, resp.StatusCode)
	}
}

// Leader routes on a non-leader say so, and a read-only leader makes no codes.
func TestLeaderRoutesNeedALeader(t *testing.T) {
	s := newTestStore(t)
	run := NewRunner(ProbeCfg{IntervalSec: 3600, Packets: 1, TimeoutMs: 50}, s, NewDetector(s))
	h := newMux(&Config{Editable: true}, s, run, nil)
	for _, c := range [][2]string{{"POST", "/api/cluster/join-codes"}, {"POST", "/api/cluster/join"}, {"GET", "/api/cluster/config"}, {"DELETE", "/api/cluster/nodes/1"}} {
		w := apiCall(h, c[0], c[1], `{}`, "", "")
		if w.Code != 404 || !strings.Contains(w.Body.String(), "--leader") {
			t.Errorf("%s %s on a standalone: %d %s", c[0], c[1], w.Code, w.Body)
		}
	}
	w := apiCall(h, "GET", "/api/cluster", "", "", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"standalone"`) {
		t.Errorf("GET /api/cluster: %d %s", w.Code, w.Body)
	}
	fol := newMux(&Config{Editable: true, Cluster: newFollower(clusterFile{Leader: "http://l.example:8518"})}, s, run, nil)
	if w := apiCall(fol, "POST", "/api/cluster/join-codes", `{}`, "", ""); w.Code != 404 {
		t.Errorf("join code on a follower: %d", w.Code)
	}
	ro := newMux(&Config{Cluster: newLeader()}, s, run, nil)
	if w := apiCall(ro, "POST", "/api/cluster/join-codes", `{}`, "", ""); w.Code != 403 {
		t.Errorf("join code on a read-only leader: %d", w.Code)
	}
}

func TestFollowerPullsTheConfiguration(t *testing.T) {
	h := newClusterHarness(t)
	a, _ := h.leader.CreateTarget(tcpTarget("a"))
	f, err := h.join(t, "sh-01", h.code(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	fs := newTestStore(t)
	frun := NewRunner(ProbeCfg{IntervalSec: 3600, Packets: 1, TimeoutMs: 50}, fs, NewDetector(fs))
	c := newFollower(f)

	c.syncOnce(fs, frun)
	st := c.snapshot()
	if st.LastError != "" || st.AppliedRevision != h.leader.clusterRevision() {
		t.Fatalf("first sync: %+v (leader at %d)", st, h.leader.clusterRevision())
	}
	got := frun.Targets()
	if len(got) != 1 || got[0].UID != a.UID || got[0].Origin != originSynced || got[0].Name != "a" {
		t.Fatalf("follower targets: %+v", got)
	}
	nodes, _ := h.leader.clusterNodes()
	if nodes[0].AppliedRevision != 0 || nodes[0].LastSeen == 0 || nodes[0].Version != version {
		t.Fatalf("leader's view after the first pull: %+v", nodes[0])
	}

	// Unchanged: a 304, nothing applied. The leader now sees the applied revision.
	if _, changed, err := c.pull(context.Background()); err != nil || changed {
		t.Fatalf("unchanged pull: changed=%v err=%v", changed, err)
	}
	nodes, _ = h.leader.clusterNodes()
	if nodes[0].AppliedRevision != h.leader.clusterRevision() {
		t.Fatalf("applied revision not reported: %+v", nodes[0])
	}

	// A rename on the leader follows the uid: same row on the follower.
	id := got[0].ID
	a.Name = "a-renamed"
	h.leader.UpdateTarget(a)
	c.syncOnce(fs, frun)
	got = frun.Targets()
	if len(got) != 1 || got[0].ID != id || got[0].Name != "a-renamed" {
		t.Fatalf("after rename: %+v", got)
	}

	// The version a node reports is cut to a sane length before it is stored.
	req, _ := http.NewRequest("GET", h.srv.URL+"/api/cluster/config", nil)
	req.Header.Set("Authorization", "Bearer "+f.Token)
	req.Header.Set(hdrVersion, strings.Repeat("v", 500))
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != 200 {
		t.Fatalf("pull with a long version: %v", err)
	} else {
		resp.Body.Close()
	}
	if nodes, _ = h.leader.clusterNodes(); len(nodes[0].Version) != 40 {
		t.Fatalf("stored version has %d bytes, want 40", len(nodes[0].Version))
	}

	// Revoked: the follower keeps its targets and reports why.
	h.leader.revokeNode(f.NodeID)
	h.leader.CreateTarget(tcpTarget("b"))
	c.syncOnce(fs, frun)
	if st := c.snapshot(); !strings.Contains(st.LastError, "revoked") || len(frun.Targets()) != 1 {
		t.Fatalf("after revoke: %+v %+v", st, frun.Targets())
	}
}

func TestFollowerRefusesRedirects(t *testing.T) {
	var leaked bool
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = r.Header.Get("Authorization") != ""
	}))
	defer elsewhere.Close()
	bounce := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+r.URL.Path, http.StatusFound)
	}))
	defer bounce.Close()
	c := newFollower(clusterFile{Leader: bounce.URL, Token: "t"})
	_, _, err := c.pull(context.Background())
	if err == nil || !strings.Contains(err.Error(), "redirect") || leaked {
		t.Fatalf("redirect: err=%v leaked=%v", err, leaked)
	}
}

func uid(c byte) string { return strings.Repeat(string(c), 32) }

func wire(u byte, name string) wireTarget {
	return wireTarget{UID: uid(u), Name: name, Type: "tcp", Host: "127.0.0.1", Port: 1, IntervalSec: 3600}
}

func originOf(t *testing.T, s *Store, name string) (origin string, active, stopped bool, id int64) {
	t.Helper()
	if err := s.db.QueryRow(`SELECT origin, active, stopped, id FROM targets WHERE name=?`, name).Scan(&origin, &active, &stopped, &id); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return
}

func TestApplyLeaderConfigRules(t *testing.T) {
	s := newTestStore(t)
	// Already here: a local target, a deleted local row, and a row from a
	// copied database that has a leader uid.
	local, _ := s.CreateTarget(tcpTarget("mine"))
	gone, _ := s.CreateTarget(tcpTarget("old"))
	s.DeactivateTarget(gone.ID)
	copied, _ := s.CreateTarget(tcpTarget("copied"))
	s.db.Exec(`UPDATE targets SET uid=? WHERE id=?`, uid('c'), copied.ID)

	cfg := leaderConfig{Protocol: 1, Revision: 5, Targets: []wireTarget{
		wire('a', "new"),
		wire('b', "mine"), // clashes with the local one
		wire('c', "copied"),
		wire('d', "old"),
		{UID: uid('e'), Name: "broken", Type: "tcp", Host: "127.0.0.1"}, // tcp without a port
		{UID: "short", Name: "baduid", Type: "tcp", Host: "127.0.0.1", Port: 1},
	}}
	res, err := s.applyLeaderConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != 1 || res.Updated != 2 || len(res.Conflicts) != 1 || len(res.Skipped) != 2 {
		t.Fatalf("result: %+v", res)
	}
	if c := res.Conflicts[0]; c.Name != "mine" || c.Kind != clashLocal || !strings.Contains(c.Reason, "local") {
		t.Fatalf("conflict: %+v", res.Conflicts)
	}
	if o, act, _, id := originOf(t, s, "mine"); o != originLocal || !act || id != local.ID {
		t.Fatalf("the local target was touched: %s %v", o, act)
	}
	if o, act, _, id := originOf(t, s, "copied"); o != originSynced || !act || id != copied.ID {
		t.Fatalf("copied row not taken over in place: %s %v %d", o, act, id)
	}
	if o, act, _, id := originOf(t, s, "old"); o != originSynced || !act || id != gone.ID {
		t.Fatalf("deleted row not reused: %s %v %d/%d", o, act, id, gone.ID)
	}
	if o, act, _, _ := originOf(t, s, "new"); o != originSynced || !act {
		t.Fatal("new target not added as synced")
	}

	// Stopped here stays stopped, even when the leader changes it.
	_, _, _, newID := originOf(t, s, "new")
	if err := s.StopTarget(newID); err != nil {
		t.Fatal(err)
	}
	cfg.Targets[0].Host = "127.0.0.2"
	s.applyLeaderConfig(cfg)
	if _, act, stopped, _ := originOf(t, s, "new"); act || !stopped {
		t.Fatalf("a stopped target came back: active=%v stopped=%v", act, stopped)
	}
	// Resumed, it comes back as the leader has it now.
	s.ResumeTarget(newID)
	s.applyLeaderConfig(cfg)
	var host string
	s.db.QueryRow(`SELECT host FROM targets WHERE id=?`, newID).Scan(&host)
	if _, act, stopped, _ := originOf(t, s, "new"); !act || stopped || host != "127.0.0.2" {
		t.Fatalf("after resume: active=%v stopped=%v host=%s", act, stopped, host)
	}

	// Dropped by the leader: not probed, history kept, stop mark cleared.
	s.StopTarget(newID)
	res, _ = s.applyLeaderConfig(leaderConfig{Protocol: 1, Revision: 6, Targets: []wireTarget{wire('c', "copied")}})
	if _, act, stopped, _ := originOf(t, s, "new"); act || stopped {
		t.Fatalf("dropped target: active=%v stopped=%v", act, stopped)
	}
	if _, act, _, _ := originOf(t, s, "old"); act {
		t.Fatal("dropped target still active")
	}
	if _, act, _, _ := originOf(t, s, "mine"); !act {
		t.Fatal("a local target was removed by a sync")
	}
	if res.Removed != 2 {
		t.Fatalf("removed %d, want 2 (old, new)", res.Removed)
	}
	// What is already removed is not removed again.
	if res, _ = s.applyLeaderConfig(leaderConfig{Protocol: 1, Revision: 6, Targets: []wireTarget{wire('c', "copied")}}); res.Removed != 0 {
		t.Fatalf("removed %d on an unchanged configuration", res.Removed)
	}
}

// Names are unique on a host, so a sync must settle every clash before it
// writes: a rename that frees a name, a rename onto a taken name, a name
// held by a stopped or a deleted row, and a uid sent twice.
func TestApplyLeaderConfigNames(t *testing.T) {
	s := newTestStore(t)
	s.CreateTarget(tcpTarget("mine"))
	gone, _ := s.CreateTarget(tcpTarget("old"))
	s.DeactivateTarget(gone.ID)
	apply := func(ws ...wireTarget) applyResult {
		t.Helper()
		res, err := s.applyLeaderConfig(leaderConfig{Protocol: 1, Targets: ws})
		if err != nil {
			t.Fatalf("apply: %v", err)
		}
		return res
	}
	reasons := func(res applyResult) map[string]string {
		m := map[string]string{}
		for _, c := range res.Conflicts {
			m[c.Name] = c.Reason
		}
		return m
	}
	apply(wire('a', "x"), wire('5', "s"), wire('7', "w"))

	// a moves from x to y; a new target takes x, and a later one cannot take y.
	res := apply(wire('a', "y"), wire('b', "x"), wire('c', "y"), wire('5', "s"), wire('7', "w"))
	if res.Added != 1 || !strings.Contains(reasons(res)["y"], "another synced") {
		t.Fatalf("renames: %+v", res)
	}
	if _, act, _, _ := originOf(t, s, "x"); !act {
		t.Fatal("the freed name x was not given to the new target")
	}

	// A uid sent twice is skipped, not inserted twice.
	res = apply(wire('a', "y"), wire('b', "x"), wire('d', "d1"), wire('d', "d2"), wire('5', "s"), wire('7', "w"))
	if len(res.Skipped) != 1 || !strings.Contains(res.Skipped[0].Reason, "twice") {
		t.Fatalf("duplicate uid: %+v", res)
	}

	// A synced target renamed onto a local name, or onto a deleted row's
	// name, is a conflict, and is no longer probed under its old name.
	_, _, _, aID := originOf(t, s, "y")
	_, _, _, bID := originOf(t, s, "x")
	res = apply(wire('a', "mine"), wire('b', "old"), wire('5', "s"), wire('7', "w"))
	r := reasons(res)
	if !strings.Contains(r["mine"], "local") || !strings.Contains(r["old"], "deleted") {
		t.Fatalf("renamed onto taken names: %+v", res)
	}
	var active bool
	for _, id := range []int64{aID, bID} {
		s.db.QueryRow(`SELECT active FROM targets WHERE id=?`, id).Scan(&active)
		if active {
			t.Fatalf("target %d is still probed after its rename was refused", id)
		}
	}
	if _, act, _, id := originOf(t, s, "old"); act || id != gone.ID {
		t.Fatal("the deleted row was handed to a target that already has a row")
	}

	// A name held by a target stopped here is not taken, even when the leader
	// has dropped that target in the same configuration.
	_, _, _, sID := originOf(t, s, "s")
	if err := s.StopTarget(sID); err != nil {
		t.Fatal(err)
	}
	res = apply(wire('9', "s"), wire('7', "w"))
	if !strings.Contains(reasons(res)["s"], "stopped here") {
		t.Fatalf("stopped name: %+v", res)
	}
	var u string
	s.db.QueryRow(`SELECT uid FROM targets WHERE id=?`, sID).Scan(&u)
	if u != uid('5') {
		t.Fatal("the stopped row was taken over")
	}

	// A deleted synced row whose uid the leader still sends keeps it: a new
	// target cannot adopt the row out from under it.
	_, _, _, wID := originOf(t, s, "w")
	s.db.Exec(`UPDATE targets SET active=0 WHERE id=?`, wID)
	// It moves out of the way (its rename is in the same batch), so neither
	// target is held up.
	res = apply(wire('8', "w"), wire('7', "w2"))
	if len(res.Conflicts) != 0 {
		t.Fatalf("wanted row: %+v", res)
	}
	s.db.QueryRow(`SELECT uid FROM targets WHERE id=?`, wID).Scan(&u)
	if o, act, _, id := originOf(t, s, "w2"); u != uid('7') || o != originSynced || !act || id != wID {
		t.Fatalf("w lost its row: uid=%s id=%d/%d", u, id, wID)
	}
	if _, act, _, id := originOf(t, s, "w"); !act || id == wID {
		t.Fatalf("w: active=%v id=%d (the moved row is %d)", act, id, wID)
	}

	// So does a local row from a copied database: it is the leader's target
	// now, and is named as such.
	cp, _ := s.CreateTarget(tcpTarget("cp"))
	s.db.Exec(`UPDATE targets SET uid=? WHERE id=?`, uid('e'), cp.ID)
	res = apply(wire('f', "cp"), wire('e', "cp2"), wire('7', "w2"))
	if !strings.Contains(reasons(res)["cp"], "another synced") {
		t.Fatalf("copied row: %+v", res)
	}
}

// A synced target is the leader's: the follower can stop it but not edit or
// delete it, and cannot take its name while it is stopped.
func TestFollowerWritesRespectOrigin(t *testing.T) {
	s := newTestStore(t)
	s.applyLeaderConfig(leaderConfig{Protocol: 1, Revision: 2, Targets: []wireTarget{wire('a', "synced")}})
	run := NewRunner(ProbeCfg{IntervalSec: 3600, Packets: 1, TimeoutMs: 50}, s, NewDetector(s))
	run.Reload()
	fol := newFollower(clusterFile{Leader: "http://l.example:8518", Token: "t"})
	h := newMux(&Config{Editable: true, Cluster: fol}, s, run, nil)
	_, _, _, sid := originOf(t, s, "synced")
	body := `{"name":"synced","type":"tcp","host":"127.0.0.9","port":1}`
	if w := apiCall(h, "PUT", "/api/targets/"+itoa64(sid), body, "", ""); w.Code != 409 || !strings.Contains(w.Body.String(), "local target") {
		t.Fatalf("PUT on a synced target: %d %s", w.Code, w.Body)
	}
	if w := apiCall(h, "DELETE", "/api/targets/"+itoa64(sid), "", "", ""); w.Code != 409 {
		t.Fatalf("DELETE on a synced target: %d", w.Code)
	}
	w := apiCall(h, "POST", "/api/targets", `{"name":"mine","type":"tcp","host":"127.0.0.1","port":2}`, "", "")
	var mine TargetCfg
	json.Unmarshal(w.Body.Bytes(), &mine)
	if w.Code != 200 || mine.Origin != originLocal {
		t.Fatalf("local add: %d %s", w.Code, w.Body)
	}
	if w := apiCall(h, "POST", "/api/targets/"+itoa64(mine.ID)+"/stop", "", "", ""); w.Code != 409 {
		t.Fatalf("stopping a local target: %d", w.Code)
	}
	if w := apiCall(h, "POST", "/api/targets/"+itoa64(sid)+"/stop", "", "", ""); w.Code != 200 {
		t.Fatalf("stop: %d %s", w.Code, w.Body)
	}
	for _, tg := range run.Targets() {
		if tg.ID == sid {
			t.Fatal("a stopped target is still probed")
		}
	}
	if w := apiCall(h, "POST", "/api/targets", `{"name":"synced","type":"tcp","host":"127.0.0.1","port":3}`, "", ""); w.Code != 409 ||
		!strings.Contains(w.Body.String(), "stopped here") {
		t.Fatalf("taking a stopped target's name: %d %s", w.Code, w.Body)
	}
	if w := apiCall(h, "GET", "/api/cluster", "", "", ""); w.Code != 200 {
		t.Fatal(w.Code)
	}
	stopped, _ := s.stoppedTargets()
	if len(stopped) != 1 || stopped[0].ID != sid {
		t.Fatalf("stopped list: %+v", stopped)
	}
	if err := s.ImportTargets([]TargetCfg{tcpTarget("synced")}); !errors.Is(err, errNameSynced) {
		t.Fatalf("importing a stopped target's name: %v", err)
	}
	if w := apiCall(h, "POST", "/api/targets/"+itoa64(sid)+"/resume", "", "", ""); w.Code != 200 {
		t.Fatalf("resume: %d %s", w.Code, w.Body)
	}
	if len(fol.syncNow) != 1 {
		t.Fatal("resume did not ask for a sync, so the target waits up to a minute")
	}
	if w := apiCall(h, "POST", "/api/targets/"+itoa64(sid)+"/resume", "", "", ""); w.Code != 409 {
		t.Fatalf("resuming twice: %d", w.Code)
	}
	if w := apiCall(h, "POST", "/api/targets/9999/resume", "", "", ""); w.Code != 404 {
		t.Fatalf("resuming nothing: %d", w.Code)
	}
	// Dropped by the leader, its name is free; taking it makes the row local,
	// history included.
	s.applyLeaderConfig(leaderConfig{Protocol: 1, Revision: 3})
	w = apiCall(h, "POST", "/api/targets", `{"name":"synced","type":"tcp","host":"127.0.0.1","port":4}`, "", "")
	if o, act, _, id := originOf(t, s, "synced"); w.Code != 200 || o != originLocal || !act || id != sid {
		t.Fatalf("re-adding a dropped synced name: %d %s origin=%s", w.Code, w.Body, o)
	}
}

func TestLeave(t *testing.T) {
	for _, how := range []string{"keep", "stop"} {
		dir := t.TempDir()
		s, _ := NewStore(dir, nil)
		s.applyLeaderConfig(leaderConfig{Protocol: 1, Revision: 2, Targets: []wireTarget{wire('a', "kept"), wire('b', "parked")}})
		_, _, _, parked := originOf(t, s, "parked")
		s.StopTarget(parked)
		s.CreateTarget(tcpTarget("mine"))
		s.Close()
		writeClusterFile(dir, clusterFile{Leader: "http://l", NodeName: "n", Token: "t"})
		if err := leaveCmd(dir, how); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dir, clusterFileName)); !os.IsNotExist(err) {
			t.Fatalf("%s: cluster.json still there", how)
		}
		s, _ = NewStore(dir, nil)
		o, act, _, _ := originOf(t, s, "kept")
		po, pact, pstopped, _ := originOf(t, s, "parked")
		mo, mact, _, _ := originOf(t, s, "mine")
		s.Close()
		if mo != originLocal || !mact {
			t.Fatalf("%s: the local target changed", how)
		}
		if pact || pstopped {
			t.Fatalf("%s: a stopped target came back or kept its mark", how)
		}
		switch how {
		case "keep":
			if o != originLocal || !act || po != originLocal {
				t.Fatalf("keep: %s %v / %s", o, act, po)
			}
		case "stop":
			if act {
				t.Fatal("stop: still probed")
			}
		}
	}
	if err := leaveCmd(t.TempDir(), "keep"); err == nil || !strings.Contains(err.Error(), "not in a cluster") {
		t.Fatalf("leave outside a cluster: %v", err)
	}
	if err := leaveCmd(t.TempDir(), "maybe"); err == nil {
		t.Fatal("bad --leave value accepted")
	}
}

func TestSetupClusterRoles(t *testing.T) {
	dir := t.TempDir()
	if c, err := setupCluster(dir, false, "", "", ""); c != nil || err != nil {
		t.Fatalf("standalone: %v %v", c, err)
	}
	if c, err := setupCluster(dir, true, "", "", ""); err != nil || c.Role != roleLeader {
		t.Fatalf("leader: %v %v", c, err)
	}
	if _, err := setupCluster(dir, false, "http://l.example", "n", ""); err == nil || !strings.Contains(err.Error(), "FOGPING_JOIN_CODE") {
		t.Fatalf("join without a code: %v", err)
	}
	writeClusterFile(dir, clusterFile{Leader: "http://l.example", NodeName: "n", Token: "t"})
	if c, err := setupCluster(dir, false, "", "", ""); err != nil || !c.isFollower() {
		t.Fatalf("member: %v %v", c, err)
	}
	if _, err := setupCluster(dir, true, "", "", ""); err == nil {
		t.Fatal("--leader on a follower accepted")
	}
	for _, bad := range []string{"leader.example", "ftp://l", "http://", "http://u:p@l", "http://l/path", "http://l?x=1"} {
		if _, err := leaderURL(bad); err == nil {
			t.Errorf("leaderURL(%q) accepted", bad)
		}
	}
	if u, err := leaderURL(" https://l.example:8518/ "); err != nil || u != "https://l.example:8518" {
		t.Errorf("leaderURL: %q %v", u, err)
	}
}

// What a follower does with answers a real leader should not give, and with
// a cluster file or a --leave value it cannot use.
func TestFollowerGuards(t *testing.T) {
	status, body := 200, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	defer srv.Close()
	fs := newTestStore(t)
	frun := NewRunner(ProbeCfg{IntervalSec: 3600, Packets: 1, TimeoutMs: 50}, fs, NewDetector(fs))
	fs.CreateTarget(tcpTarget("mine"))
	c := newFollower(clusterFile{Leader: srv.URL, Token: "t"})

	// The conflicts of the last applied revision are what the status shows.
	body = `{"protocol":1,"revision":3,"targets":[{"uid":"` + uid('a') + `","name":"mine","type":"tcp","host":"127.0.0.1","port":1}]}`
	c.syncOnce(fs, frun)
	if st := c.snapshot(); st.LastError != "" || len(st.Conflicts) != 1 || st.Conflicts[0].Name != "mine" {
		t.Fatalf("conflicts not reported: %+v", st)
	}
	// A leader on another protocol is not applied.
	body = `{"protocol":2,"revision":4,"targets":[]}`
	c.syncOnce(fs, frun)
	if st := c.snapshot(); !strings.Contains(st.LastError, "protocol 2") || st.AppliedRevision != 3 {
		t.Fatalf("protocol mismatch: %+v", st)
	}
	// 401 means this node was revoked or never known.
	status, body = 401, `{"error":"x"}`
	c.syncOnce(fs, frun)
	if st := c.snapshot(); !strings.Contains(st.LastError, "no longer accepts") {
		t.Fatalf("401: %+v", st)
	}

	// A cluster file without its leader or token is an error, not a member.
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, clusterFileName), []byte(`{"leader":"http://l","token":""}`), 0o600)
	if _, member, err := readClusterFile(dir); err == nil || member {
		t.Fatalf("incomplete cluster file: member=%v err=%v", member, err)
	}
	// --leave takes keep or stop, and nothing else leaves.
	writeClusterFile(dir, clusterFile{Leader: "http://l", NodeName: "n", Token: "t"})
	if err := leaveCmd(dir, "drop"); err == nil || !strings.Contains(err.Error(), "keep") {
		t.Fatalf("--leave=drop: %v", err)
	}
	if _, member, _ := readClusterFile(dir); !member {
		t.Fatal("--leave=drop left the cluster")
	}
}

func TestFollowerReapply(t *testing.T) {
	for _, mode := range []string{"resume", "rename", "retry"} {
		t.Run(mode, func(t *testing.T) {
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			h := newClusterHarness(t)
			a, err := h.leader.CreateTarget(tcpTarget("a"))
			must(err)
			f, err := h.join(t, "node", h.code(t, ""))
			must(err)
			c := newFollower(f)
			s := newTestStore(t)
			r := NewRunner(ProbeCfg{IntervalSec: 3600, Packets: 1, TimeoutMs: 50}, s, NewDetector(s))
			defer r.apply(nil)
			switch mode {
			case "resume":
				c.syncOnce(s, r)
				_, _, _, id := originOf(t, s, "a")
				must(s.StopTarget(id))
				must(r.Reload())
				must(s.ResumeTarget(id))
			case "rename":
				local, err := s.CreateTarget(tcpTarget("a"))
				must(err)
				c.syncOnce(s, r)
				if len(c.snapshot().Conflicts) != 1 {
					t.Fatal("expected a conflict")
				}
				local.Name = "other"
				_, err = s.UpdateTarget(local)
				must(err)
			case "retry":
				_, err := s.db.Exec("CREATE TRIGGER fail BEFORE INSERT ON targets BEGIN SELECT RAISE(ABORT, 'temporary'); END")
				must(err)
				c.syncOnce(s, r)
				if c.snapshot().LastError == "" {
					t.Fatal("expected an apply error")
				}
				_, err = s.db.Exec("DROP TRIGGER fail")
				must(err)
			}
			c.syncOnce(s, r)
			st := c.snapshot()
			if st.LastError != "" || len(st.Conflicts) != 0 || st.AppliedRevision != h.leader.clusterRevision() {
				t.Fatalf("sync: %+v", st)
			}
			for _, target := range r.Targets() {
				if target.UID == a.UID && target.Origin == originSynced {
					return
				}
			}
			t.Fatal("synced target not running")
		})
	}
}
