package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func boolp(b bool) *bool { return &b }

// Item 2: a stopped target stays in the snapshot (active=false) and the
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

// Item 4: 24h at 15s intervals is 5760 rounds, not the 1440 ring cap.
func TestRecentCoversFull24hAtFastInterval(t *testing.T) {
	s := newTestStore(t)
	tgt, err := s.CreateTarget(tcpTarget("ring"))
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.ids["ring"] = tgt.ID
	s.mu.Unlock()
	base := time.Now().Add(-24 * time.Hour).Unix()
	for i := 0; i < 5760; i++ {
		if err := s.Append("ring", Round{T: base + int64(i*15), S: 1, R: 1, MS: []float64{1}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	if rec := s.Recent("ring", base); len(rec) != 5760 {
		t.Fatalf("Recent=%d, want 5760", len(rec))
	}
}

// Item 5: hostname:port in the host field is refused; IPv6 still works.
func TestValidURLHostRejectsHostPort(t *testing.T) {
	if validURLHost("example.com:8080") {
		t.Fatal("hostname:port accepted")
	}
	if !validURLHost("example.com") || !validURLHost("2001:db8::1") || !validURLHost("1.1.1.1") {
		t.Fatal("valid host refused")
	}
}

// Item 6: no-login reads refuse a non-literal Host (DNS rebinding).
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

// Item 12: pages gzip when accepted.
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

// Item 14: per-node report cap.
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

// Diff 4a: delete A, rename B->A, rename C->B in one batch.
func TestSyncDeleteAndChainedRename(t *testing.T) {
	s := newTestStore(t)
	uidA, uidB, uidC := strings.Repeat("a", 32), strings.Repeat("b", 32), strings.Repeat("c", 32)
	wt := func(uid, name, host string) wireTarget {
		return wireTarget{UID: uid, Name: name, Type: "tcp", Host: host, Port: 443, Pace: "normal"}
	}
	if _, err := s.applyLeaderConfig(leaderConfig{Protocol: 1, Revision: 1, Targets: []wireTarget{
		wt(uidA, "alpha", "1.1.1.1"), wt(uidB, "beta", "8.8.8.8"), wt(uidC, "gamma", "9.9.9.9")}}); err != nil {
		t.Fatal(err)
	}
	res, err := s.applyLeaderConfig(leaderConfig{Protocol: 1, Revision: 2, Targets: []wireTarget{
		wt(uidC, "beta", "9.9.9.9"), wt(uidB, "alpha", "8.8.8.8")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Conflicts) != 0 {
		t.Fatalf("conflicts: %+v", res.Conflicts)
	}
	active, _ := s.ActiveTargets()
	got := map[string]string{}
	for _, tgt := range active {
		got[tgt.Name] = tgt.UID
	}
	if got["alpha"] != uidB || got["beta"] != uidC || len(active) != 2 {
		t.Fatalf("mapping: %+v", got)
	}
}

// Diff 4b: dropped future round must not poison last_t.
func TestApplyReportDroppedFutureRoundDoesNotPoisonLastT(t *testing.T) {
	s := newTestStore(t)
	now := time.Unix(1750000000, 0).UTC()
	nodeID, err := s.addNode("edge", sha256Hex("tok"), now, maxFreeNodes)
	if err != nil {
		t.Fatal(err)
	}
	uid := strings.Repeat("d", 32)
	goodT := now.Unix() - 10
	accepted, dropped, err := s.applyReport(nodeID, reportPayload{
		Protocol: clusterProtocol, TargetsComplete: true,
		Targets: []reportTarget{{UID: uid, Name: "dns", Type: "tcp", Host: "1.1.1.1", Port: 53, Origin: originSynced}},
		Rounds: []reportRound{
			{UID: uid, T: goodT, S: 3, R: 3, MS: sampleList{10, 11, 12}},
			{UID: uid, T: now.Unix() + reportFutureSkew + 3600, S: 3, R: 3, MS: sampleList{10, 11, 12}},
		}}, now)
	if err != nil || accepted != 1 || dropped != 1 {
		t.Fatalf("accepted=%d dropped=%d err=%v", accepted, dropped, err)
	}
	var lastT int64
	s.db.QueryRow(`SELECT last_t FROM node_targets WHERE node_id=? AND uid=?`, nodeID, uid).Scan(&lastT)
	if lastT != goodT {
		t.Fatalf("last_t=%d want %d", lastT, goodT)
	}
}

// Diff 4c: hourly tier aligns the leading boundary hour.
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

// Diff 4d: renaming onto a stopped synced name reports errNameSynced.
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

// Item 15: a conflicted rename must not leave the park name stored.
func TestParkNameNotStoredOnConflict(t *testing.T) {
	s := newTestStore(t)
	uidA, uidB := strings.Repeat("a", 32), strings.Repeat("b", 32)
	wt := func(uid, name string) wireTarget {
		return wireTarget{UID: uid, Name: name, Type: "tcp", Host: "1.1.1.1", Port: 443, Pace: "normal"}
	}
	if _, err := s.applyLeaderConfig(leaderConfig{Protocol: 1, Revision: 1, Targets: []wireTarget{
		wt(uidA, "alpha"), wt(uidB, "beta")}}); err != nil {
		t.Fatal(err)
	}
	// Leader sends two targets named beta: B renamed alpha->beta conflicts,
	// A parked for the rename must come back as alpha.
	if _, err := s.applyLeaderConfig(leaderConfig{Protocol: 1, Revision: 2, Targets: []wireTarget{
		wt(uidB, "beta"), wt(uidA, "beta")}}); err != nil {
		t.Fatal(err)
	}
	var parked int
	s.db.QueryRow(`SELECT COUNT(*) FROM targets WHERE name LIKE char(0)||'park:%'`).Scan(&parked)
	if parked != 0 {
		t.Fatalf("park name stored on %d rows", parked)
	}
}
