package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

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

func TestSeriesPeersOmitsSeriesWhenNoTarget(t *testing.T) {
	s := newTestStore(t)
	cfg := Config{DataDir: t.TempDir()}
	cfg.setCluster(newLeader())
	mux := newMux(&cfg, s, NewRunner(ProbeCfg{IntervalSec: 60, Packets: 1, TimeoutMs: 50}, s, NewDetector(s)), nil)

	tgt, err := s.CreateTarget(tcpTarget("alpha"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.addNode("peer-without-target", sha256Hex("tok-peer"), time.Now(), 10); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8518/api/series/peers?uid="+tgt.UID+"&from=1700000000&to=1700003600", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d (%s)", w.Code, w.Body.String())
	}
	var raw struct {
		Peers []map[string]any `json:"peers"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if len(raw.Peers) != 1 {
		t.Fatalf("expected 1 peer, got %d", len(raw.Peers))
	}
	if _, hasSeries := raw.Peers[0]["series"]; hasSeries {
		t.Fatalf("expected series omitted when has_target=false, got %v", raw.Peers[0]["series"])
	}
}

func boolp(b bool) *bool { return &b }

// A stopped target stays in the snapshot (active=false) and the
// leader keeps its history; only absence (true deletion) clears it.
func TestStoppedTargetKeepsLeaderHistory(t *testing.T) {
	s := newTestStore(t)
	now := time.Now()
	nodeID, err := s.addNode("n1", sha256Hex("tok"), now, maxFreeNodes)
	if err != nil {
		t.Fatal(err)
	}
	uid := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	mk := func(active *bool, rounds []reportRound) reportPayload {
		return reportPayload{Protocol: clusterProtocol, TargetsComplete: true,
			Targets: []reportTarget{{UID: uid, Name: "x", Type: "tcp", Host: "1.1.1.1", Port: 443, Origin: originSynced, Active: active}},
			Rounds:  rounds}
	}
	if _, _, err := s.applyReport(nodeID, mk(boolp(true), []reportRound{{UID: uid, T: now.Unix() - 10, S: 1, R: 1, MS: sampleList{5}}}), now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.applyReport(nodeID, mk(boolp(false), nil), now); err != nil {
		t.Fatal(err)
	}
	var rounds, act int
	s.db.QueryRow(`SELECT COUNT(*) FROM node_rounds WHERE node_id=?`, nodeID).Scan(&rounds)
	s.db.QueryRow(`SELECT active FROM node_targets WHERE node_id=? AND uid=?`, nodeID, uid).Scan(&act)
	if rounds != 1 || act != 0 {
		t.Fatalf("stopped: rounds=%d active=%d, want 1/0", rounds, act)
	}
	// True deletion: absent from snapshot.
	p := reportPayload{Protocol: clusterProtocol, TargetsComplete: true}
	if _, _, err := s.applyReport(nodeID, p, now); err != nil {
		t.Fatal(err)
	}
	s.db.QueryRow(`SELECT COUNT(*) FROM node_rounds WHERE node_id=?`, nodeID).Scan(&rounds)
	if rounds != 0 {
		t.Fatalf("deleted: rounds=%d, want 0", rounds)
	}
}

// Per-node report cap.
func TestNodeRateCap(t *testing.T) {
	n := newNodeRate()
	now := time.Now()
	for i := 0; i < 120; i++ {
		if !n.allow(1, now) {
			t.Fatalf("blocked at %d", i)
		}
	}
	if n.allow(1, now) {
		t.Fatal("121st report allowed")
	}
	if !n.allow(2, now) || !n.allow(1, now.Add(61*time.Second)) {
		t.Fatal("other node / later window blocked")
	}
}

// Hourly tier aligns the leading boundary hour.
func TestReadNodeRangeHourlyAlignsLeadingBoundaryHour(t *testing.T) {
	s := newTestStore(t)
	hourStart := int64(1750003200)
	now := time.Unix(hourStart+48*3600, 0).UTC()
	nodeID, err := s.addNode("edge", sha256Hex("tok"), now, maxFreeNodes)
	if err != nil {
		t.Fatal(err)
	}
	uid := strings.Repeat("e", 32)
	_, _, err = s.applyReport(nodeID, reportPayload{
		Protocol: clusterProtocol, TargetsComplete: true,
		Targets: []reportTarget{{UID: uid, Name: "gw", Type: "tcp", Host: "8.8.8.8", Port: 53, Origin: originSynced}},
		Rounds: []reportRound{
			{UID: uid, T: hourStart + 60, S: 10, R: 10, MS: sampleList{10, 10, 10, 10, 10, 10, 10, 10, 10, 10}},
			{UID: uid, T: hourStart + 2400, S: 10, R: 5, MS: sampleList{20, 20, 20, 20, 20}},
		}}, now)
	if err != nil {
		t.Fatal(err)
	}
	ser := s.ReadNodeRange(context.Background(), nodeID, uid, hourStart+1800, hourStart+48*3600)
	if ser.Tier != "hourly" || len(ser.Buckets) != 1 || ser.Buckets[0].T != hourStart ||
		ser.Buckets[0].N != 2 || ser.Buckets[0].Sent != 20 {
		t.Fatalf("bucket: %+v", ser)
	}
}

// Renaming onto a stopped synced name reports errNameSynced.
func TestUpdateTargetReportsStoppedSyncedConflict(t *testing.T) {
	s := newTestStore(t)
	uid := strings.Repeat("f", 32)
	if _, err := s.applyLeaderConfig(leaderConfig{Protocol: 1, Revision: 1, Targets: []wireTarget{
		{UID: uid, Name: "synced-stopped", Type: "tcp", Host: "1.1.1.1", Port: 443, Pace: "normal"}}}); err != nil {
		t.Fatal(err)
	}
	var syncedID int64
	s.db.QueryRow(`SELECT id FROM targets WHERE uid=?`, uid).Scan(&syncedID)
	if err := s.StopTarget(syncedID); err != nil {
		t.Fatal(err)
	}
	local, err := s.CreateTarget(tcpTarget("my-local"))
	if err != nil {
		t.Fatal(err)
	}
	local.Name = "synced-stopped"
	if _, err := s.UpdateTarget(local); !errors.Is(err, errNameSynced) {
		t.Fatalf("err=%v want errNameSynced", err)
	}
}
