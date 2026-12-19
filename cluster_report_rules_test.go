package main

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A synced target resumed here stays in the report snapshot from the moment
// it is resumed: a report sent before the next sync must not tell the leader
// it was deleted (which removes its history there for good).
func TestResumedTargetStaysInTheReportSnapshot(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.applyLeaderConfig(leaderConfig{Revision: 1, Targets: []wireTarget{wireT(uidA, "alpha", "1.1.1.1")}}); err != nil {
		t.Fatal(err)
	}
	id := activeByUID(t, s)[uidA].ID
	if err := s.StopTarget(id); err != nil {
		t.Fatal(err)
	}
	if err := s.ResumeTarget(id); err != nil {
		t.Fatal(err)
	}
	p, _, err := s.collectReportBatch(0, 100)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, rt := range p.Targets {
		if rt.UID == uidA {
			found = rt.Active != nil && *rt.Active
		}
	}
	if !found {
		t.Fatalf("resumed target missing or inactive in the snapshot: %+v", p.Targets)
	}
	// The next sync still brings the leader's version, and a target the
	// leader dropped meanwhile goes as usual.
	if _, err := s.applyLeaderConfig(leaderConfig{Revision: 2, Targets: []wireTarget{wireT(uidA, "alpha2", "2.2.2.2")}}); err != nil {
		t.Fatal(err)
	}
	if got := activeByUID(t, s)[uidA]; got.Name != "alpha2" || got.Host != "2.2.2.2" || got.ID != id {
		t.Fatalf("after sync: %+v", got)
	}
}

// An acknowledgement that does not account for every round sent is not the
// leader's: the rounds stay unreported and go again.
func TestReportAckMustCountEveryRound(t *testing.T) {
	for _, ack := range []string{`{"ok":true,"accepted":0,"dropped":0}`, `{"ok":true,"accepted":1,"dropped":1}`, `{"ok":true,"accepted":-1,"dropped":2}`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(ack)) }))
		s := newTestStore(t)
		tgt, _ := s.CreateTarget(tcpTarget("alpha"))
		s.EnsureTarget(tgt)
		s.Append(tgt.Name, Round{T: time.Now().Unix() - 10, S: 1, R: 1, MS: []float64{1}})
		s.Flush()
		c := newFollower(clusterFile{Leader: srv.URL, Token: "tok"})
		if _, err := c.reportOnce(s); err == nil {
			t.Errorf("%s: accepted", ack)
		}
		var left int
		s.db.QueryRow(`SELECT COUNT(*) FROM rounds WHERE reported = 0`).Scan(&left)
		if left != 1 {
			t.Errorf("%s: %d rounds left unreported, want 1", ack, left)
		}
		srv.Close()
	}
}

// A synced target set aside by a name conflict is still the leader's: the
// report lists it (inactive), so the leader keeps its history from here, and
// it drops out once the leader really removes it.
func TestConflictedTargetStaysInTheReportSnapshot(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.applyLeaderConfig(leaderConfig{Revision: 1, Targets: []wireTarget{wireT(uidA, "alpha", "1.1.1.1")}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateTarget(tcpTarget("beta")); err != nil { // local beta
		t.Fatal(err)
	}
	res, err := s.applyLeaderConfig(leaderConfig{Revision: 2, Targets: []wireTarget{wireT(uidA, "beta", "1.1.1.1")}})
	if err != nil || len(res.Conflicts) != 1 {
		t.Fatalf("want one conflict: %+v %v", res, err)
	}
	listed := func() (bool, bool) {
		p, _, err := s.collectReportBatch(0, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, rt := range p.Targets {
			if rt.UID == uidA {
				return true, rt.Active != nil && *rt.Active
			}
		}
		return false, false
	}
	if in, act := listed(); !in || act {
		t.Fatalf("conflicted target: listed=%v active=%v, want listed inactive", in, act)
	}
	// The leader drops it: gone from the snapshot.
	if _, err := s.applyLeaderConfig(leaderConfig{Revision: 3}); err != nil {
		t.Fatal(err)
	}
	if in, _ := listed(); in {
		t.Fatal("a target the leader removed is still listed")
	}
}

func TestReportOnceRefusesOKFalseAck(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":false,"accepted":0,"dropped":0}`))
	}))
	defer srv.Close()

	s := newTestStore(t)
	tgt, err := s.CreateTarget(tcpTarget("alpha"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureTarget(tgt); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(tgt.Name, Round{T: time.Now().Unix() - 10, S: 4, R: 4, MS: []float64{1, 2, 3, 4}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}

	c := newFollower(clusterFile{Leader: srv.URL, Token: "tok"})
	if _, err := c.reportOnce(s); err == nil {
		t.Fatal("expected error when leader answers ok:false")
	}

	// The round must remain unreported so it will be retried.
	var unreported int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM rounds WHERE reported = 0`).Scan(&unreported); err != nil {
		t.Fatal(err)
	}
	if unreported != 1 {
		t.Fatalf("expected 1 unreported round, got %d", unreported)
	}
}

func TestApplyReportRejectsRevokedNodeInsideTx(t *testing.T) {
	s := newTestStore(t)
	now := time.Now()
	nodeID, err := s.addNode("edge-1", sha256Hex("secret-tok"), now, 10)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.revokeNode(nodeID); err != nil {
		t.Fatal(err)
	}

	p := reportPayload{
		Protocol: clusterProtocol,
		Targets: []reportTarget{{
			UID: "uid-1", Name: "alpha", Type: "tcp", Host: "1.1.1.1", Port: 443, IntervalSec: 60, Origin: "local",
		}},
		Rounds: []reportRound{{
			UID: "uid-1", T: now.Unix() - 5, S: 4, R: 4, MS: sampleList{5, 6, 7, 8},
		}},
	}
	if _, _, err := s.applyReport(nodeID, p, now); !errors.Is(err, errNodeRevoked) {
		t.Fatalf("expected errNodeRevoked, got %v", err)
	}

	var nr, nt int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM node_rounds WHERE node_id = ?`, nodeID).Scan(&nr)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM node_targets WHERE node_id = ?`, nodeID).Scan(&nt)
	if nr != 0 || nt != 0 {
		t.Fatalf("revoked node wrote zombie rows: node_rounds=%d node_targets=%d", nr, nt)
	}
}

func TestReportRejectsNullRTTSample(t *testing.T) {
	s := newTestStore(t)
	cfg := Config{DataDir: t.TempDir()}
	cfg.setCluster(newLeader())
	mux := newMux(&cfg, s, NewRunner(ProbeCfg{IntervalSec: 60, Packets: 1, TimeoutMs: 50}, s, NewDetector(s)), nil)

	tok := "node-tok-null-sample"
	if _, err := s.addNode("edge-null", sha256Hex(tok), time.Now(), 10); err != nil {
		t.Fatal(err)
	}

	body := `{"protocol":1,"targets":[{"uid":"u1","name":"a","type":"tcp","host":"1.1.1.1","port":443,"interval_sec":60}],"rounds":[{"uid":"u1","t":1700000000,"s":1,"r":1,"ms":[null]}]}`
	req := httptest.NewRequest(http.MethodPost, "/api/cluster/report", bytes.NewBufferString(body))
	req.RemoteAddr = "203.0.113.10:9000"
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for null RTT sample, got %d (%s)", w.Code, w.Body.String())
	}
}

// Dropped future round must not poison last_t.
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

func TestReportBodyIsChecked(t *testing.T) {
	h := newClusterHarness(t)
	f, err := h.join(t, "osaka", h.code(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	post := func(ct, body string) int {
		req, _ := http.NewRequest("POST", h.srv.URL+"/api/cluster/report", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+f.Token)
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if c := post("text/plain", `{"protocol":1,"targets":[],"rounds":[]}`); c != http.StatusUnsupportedMediaType {
		t.Errorf("text/plain: %d, want 415", c)
	}
	if c := post("application/json", `{"protocol":1,"pad":"`+strings.Repeat("x", reportBodyMax+10)+`"}`); c != http.StatusRequestEntityTooLarge {
		t.Errorf("oversize: %d, want 413", c)
	}
	if c := post("application/json", `{"protocol":1,"targets":[],"rounds":[]}`); c != http.StatusOK {
		t.Errorf("an empty report: %d, want 200", c)
	}
}

// A follower that has left sends no more reports, even with a backlog.
func TestNoReportAfterLeaving(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Write([]byte(`{"ok":true,"accepted":0,"dropped":0}`))
	}))
	defer srv.Close()
	c := newFollower(clusterFile{Leader: srv.URL, Token: "t"})
	c.quitOnce.Do(func() { close(c.quit) })
	if _, err := c.reportOnce(newTestStore(t)); err != nil {
		t.Fatal(err)
	}
	if hits != 0 {
		t.Fatalf("%d reports sent after leaving", hits)
	}
}

// A 200 that is not the leader's answer (a proxy's maintenance page, a
// captive portal) is not an acknowledgement: nothing is marked reported.
func TestReportNeedsTheLeadersAck(t *testing.T) {
	for _, body := range []string{"down for maintenance", `{"ok":true}`, `{}`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(body))
		}))
		c := newFollower(clusterFile{Leader: srv.URL, Token: "t"})
		if _, err := c.reportOnce(newTestStore(t)); err == nil {
			t.Errorf("answer %q taken as an acknowledgement", body)
		}
		srv.Close()
	}
}
