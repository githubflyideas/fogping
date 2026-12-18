package main

import (
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Same-second rounds past one batch, and rounds flushed late with an old
// timestamp, must both be reported: the reported flag, not a time cursor.
func TestCollectReportSameSecondAndLateFlush(t *testing.T) {
	s := newTestStore(t)
	now := time.Now().Unix()
	for i := 0; i < 250; i++ {
		name := fmt.Sprintf("t%03d", i)
		if _, err := s.CreateTarget(tcpTarget(name)); err != nil {
			t.Fatal(err)
		}
		insertRound(t, s, name, now)
	}
	floor := now - int64(reportCatchupMax/time.Second)
	p, keys, err := s.collectReportBatch(floor, reportBatchMax)
	if err != nil || len(p.Rounds) != 200 || len(p.Targets) != 250 || !p.TargetsComplete {
		t.Fatalf("first batch: rounds=%d targets=%d err=%v", len(p.Rounds), len(p.Targets), err)
	}
	if err := s.markReported(keys); err != nil {
		t.Fatal(err)
	}
	p, keys, err = s.collectReportBatch(floor, reportBatchMax)
	if err != nil || len(p.Rounds) != 50 {
		t.Fatalf("same-second remainder: rounds=%d err=%v", len(p.Rounds), err)
	}
	if err := s.markReported(keys); err != nil {
		t.Fatal(err)
	}
	// A round flushed late, timestamped before already-reported ones.
	insertRound(t, s, "t000", now-600)
	p, _, err = s.collectReportBatch(floor, reportBatchMax)
	if err != nil || len(p.Rounds) != 1 || p.Rounds[0].T != now-600 {
		t.Fatalf("late flush: %+v err=%v", p.Rounds, err)
	}
}

// Rounds older than the catch-up window are counted and carried in the
// payload, not dropped silently.
func TestCollectReportDroppedCounted(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateTarget(tcpTarget("a")); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Unix() - int64(reportCatchupMax/time.Second) - 60
	insertRound(t, s, "a", old)
	floor := time.Now().Unix() - int64(reportCatchupMax/time.Second)
	p, _, err := s.collectReportBatch(floor, reportBatchMax)
	if err != nil || len(p.Rounds) != 0 || p.Dropped != 1 {
		t.Fatalf("dropped: rounds=%d dropped=%d err=%v", len(p.Rounds), p.Dropped, err)
	}
	// Still counted until a successful report clears it.
	p, _, _ = s.collectReportBatch(floor, reportBatchMax)
	if p.Dropped != 1 {
		t.Fatalf("dropped not sticky: %d", p.Dropped)
	}
	s.clearReportDropped()
	p, _, _ = s.collectReportBatch(floor, reportBatchMax)
	if p.Dropped != 0 {
		t.Fatalf("dropped not cleared: %d", p.Dropped)
	}
}

func TestValidateReport(t *testing.T) {
	good := reportPayload{Protocol: clusterProtocol, TargetsComplete: true,
		Targets: []reportTarget{{UID: "u1", Name: "a", Type: "tcp", Host: "127.0.0.1", Port: 80, Origin: originLocal}},
		Rounds:  []reportRound{{UID: "u1", T: 100, S: 4, R: 2, MS: []float64{1, 2}}}}
	if err := validateReport(good); err != nil {
		t.Fatalf("good report rejected: %v", err)
	}
	bad := []func(*reportPayload){
		func(p *reportPayload) { p.Rounds = make([]reportRound, reportBatchMax+1) },
		func(p *reportPayload) { p.Targets = make([]reportTarget, reportTargetsMax+1) },
		func(p *reportPayload) { p.Targets = append(p.Targets, p.Targets[0]) },
		func(p *reportPayload) { p.Targets[0].Port = 70000 },
		func(p *reportPayload) { p.Targets[0].Name = strings.Repeat("x", 256) },
		func(p *reportPayload) { p.Targets[0].Origin = "evil" },
		func(p *reportPayload) { p.Rounds[0].S = -1 },
		func(p *reportPayload) { p.Rounds[0].R = 99 },
		func(p *reportPayload) { p.Rounds[0].MS = []float64{1, 2, 3} },
		func(p *reportPayload) { p.Rounds[0].MS = []float64{math.NaN(), 1} },
		func(p *reportPayload) { p.Rounds[0].MS = []float64{-1, 1} },
		func(p *reportPayload) { p.Rounds[0].E = strings.Repeat("x", 513) },
		func(p *reportPayload) { p.Rounds[0].T = 0 },
		func(p *reportPayload) { p.Dropped = -1 },
	}
	for i, mutate := range bad {
		p := good
		p.Targets = append([]reportTarget(nil), good.Targets...)
		p.Rounds = append([]reportRound(nil), good.Rounds...)
		mutate(&p)
		if err := validateReport(p); err == nil {
			t.Fatalf("bad report %d accepted", i)
		}
	}
}

// Future/ancient/unknown rounds drop individually; deletion propagates via
// the complete snapshot, including delete-everything.
func TestApplyReportDropsAndDeletion(t *testing.T) {
	s := newTestStore(t)
	now := time.Now()
	// A node row for last_report_at updates.
	if _, err := s.db.Exec(`INSERT INTO cluster_nodes(name, token_sha256, created) VALUES('n','x',?)`, now.Unix()); err != nil {
		t.Fatal(err)
	}
	p := reportPayload{Protocol: clusterProtocol, TargetsComplete: true,
		Targets: []reportTarget{{UID: "u1", Name: "a"}, {UID: "u2", Name: "b"}},
		Rounds: []reportRound{
			{UID: "u1", T: now.Unix() - 10, S: 1, R: 1, MS: []float64{1}},
			{UID: "u1", T: now.Unix() + 3600, S: 1, R: 1, MS: []float64{1}},
			{UID: "u2", T: now.Unix() - reportOldestAge - 60, S: 1, R: 1, MS: []float64{1}},
			{UID: "nope", T: now.Unix() - 10, S: 1, R: 1, MS: []float64{1}},
		}}
	accepted, dropped, err := s.applyReport(1, p, now)
	if err != nil || accepted != 1 || dropped != 3 {
		t.Fatalf("accepted=%d dropped=%d err=%v", accepted, dropped, err)
	}
	// u2 deleted on the follower: snapshot without it removes it here.
	p.Targets = p.Targets[:1]
	p.Rounds = nil
	if _, _, err := s.applyReport(1, p, now); err != nil {
		t.Fatal(err)
	}
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM node_targets WHERE node_id=1`).Scan(&n)
	if n != 1 {
		t.Fatalf("after deletion node_targets=%d, want 1", n)
	}
	// Empty complete snapshot deletes everything (heartbeat, no targets).
	p.Targets = nil
	if _, _, err := s.applyReport(1, p, now); err != nil {
		t.Fatal(err)
	}
	s.db.QueryRow(`SELECT COUNT(*) FROM node_targets WHERE node_id=1`).Scan(&n)
	if n != 0 {
		t.Fatalf("after delete-all node_targets=%d, want 0", n)
	}
	s.db.QueryRow(`SELECT COUNT(*) FROM node_rounds WHERE node_id=1`).Scan(&n)
	if n != 0 {
		t.Fatalf("after delete-all node_rounds=%d, want 0", n)
	}
	var lastReport int64
	s.db.QueryRow(`SELECT last_report_at FROM cluster_nodes WHERE id=1`).Scan(&lastReport)
	if lastReport != now.Unix() {
		t.Fatalf("heartbeat last_report_at=%d, want %d", lastReport, now.Unix())
	}
}

// An idle follower (no rounds) still heartbeats, and a target deleted on the
// follower disappears on the leader.
func TestReportHeartbeatAndDeletionEndToEnd(t *testing.T) {
	h := newClusterHarness(t)
	f, err := h.join(t, "idle", h.code(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	c := newFollower(f)
	fs := newTestStore(t)
	tgt, err := fs.CreateTarget(tcpTarget("edge"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	insertRound(t, fs, "edge", now-10)
	if n, err := c.reportOnce(fs); err != nil || n != 1 {
		t.Fatalf("first report n=%d err=%v", n, err)
	}
	// Age the leader's view, then heartbeat with no new rounds.
	if _, err := h.leader.db.Exec(`UPDATE cluster_nodes SET last_report_at = ?`, now-10000); err != nil {
		t.Fatal(err)
	}
	if n, err := c.reportOnce(fs); err != nil || n != 0 {
		t.Fatalf("heartbeat n=%d err=%v", n, err)
	}
	var lastReport int64
	h.leader.db.QueryRow(`SELECT last_report_at FROM cluster_nodes`).Scan(&lastReport)
	if lastReport < now {
		t.Fatalf("heartbeat did not refresh last_report_at: %d", lastReport)
	}
	// Delete on the follower; next heartbeat propagates it.
	if err := fs.DeactivateTarget(tgt.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := c.reportOnce(fs); err != nil {
		t.Fatal(err)
	}
	var n int
	h.leader.db.QueryRow(`SELECT COUNT(*) FROM node_targets`).Scan(&n)
	if n != 0 {
		t.Fatalf("deleted target still on leader: %d", n)
	}
}

// Bad report tokens lock only the report throttle: config polling stays usable
// from the same address, while the locked address cannot bypass the report
// lockout even with a valid token.
func TestReportThrottleIsolated(t *testing.T) {
	h := newClusterHarness(t)
	f, err := h.join(t, "node-a", h.code(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	post := func(path, token, body string) int {
		req, _ := http.NewRequest("POST", h.srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	// Before lockout, an invalid (but authenticated) report returns 400.
	body := fmt.Sprintf(`{"protocol":%d,"targets":[],"targets_complete":true,"rounds":[{"uid":"x","t":1,"s":-1,"r":0}]}`, clusterProtocol)
	if got := post("/api/cluster/report", f.Token, body); got != http.StatusBadRequest {
		t.Fatalf("invalid report: %d, want 400", got)
	}
	locked := false
	for i := 0; i < loginFreeFails+3; i++ {
		if post("/api/cluster/report", "wrong", `{}`) == http.StatusTooManyRequests {
			locked = true
			break
		}
	}
	if !locked {
		t.Fatal("report throttle never locked")
	}
	req, _ := http.NewRequest("GET", h.srv.URL+"/api/cluster/config", nil)
	req.Header.Set("Authorization", "Bearer "+f.Token)
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	if r.StatusCode != 200 {
		t.Fatalf("config after report lockout: %d, want 200", r.StatusCode)
	}
	// Once locked, even a valid token from the same address receives 429
	// before any SQLite lookup or payload validation.
	if got := post("/api/cluster/report", f.Token, body); got != http.StatusTooManyRequests {
		t.Fatalf("report after lockout: %d, want 429", got)
	}
}

func insertRound(t *testing.T, s *Store, name string, ts int64) {
	t.Helper()
	var id int64
	if err := s.db.QueryRow(`SELECT id FROM targets WHERE name = ?`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO rounds(target_id,t,sent,recv,samples) VALUES(?,?,1,1,?)`,
		id, ts, packSamples([]float64{1})); err != nil {
		t.Fatal(err)
	}
}
