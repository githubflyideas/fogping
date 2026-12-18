package main

import (
	"net/http"
	"net/http/httptest"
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

// A round still waiting for the flush when its target is removed and loaded
// again is in Recent, before and after the flush.
func TestRecentKeepsAPendingRoundAcrossReload(t *testing.T) {
	s := newTestStore(t)
	tgt := tcpTarget("alpha")
	if err := s.EnsureTarget(tgt); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	s.Append("alpha", Round{T: now - 5, S: 1, R: 1, MS: []float64{1}})
	s.RemoveTarget("alpha")
	if err := s.EnsureTarget(tgt); err != nil {
		t.Fatal(err)
	}
	if got := s.Recent("alpha", now-60); len(got) != 1 {
		t.Errorf("before flush: %d rounds", len(got))
	}
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := s.Recent("alpha", now-60); len(got) != 1 {
		t.Errorf("after flush: %d rounds", len(got))
	}
}

// Two rounds of one target in the same second: the database keeps the last
// (INSERT OR REPLACE), and so must memory, or loss differs across a restart.
func TestSameSecondRoundsMatchTheDatabase(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	tgt := tcpTarget("alpha")
	s.EnsureTarget(tgt)
	now := time.Now().Unix()
	s.Append("alpha", Round{T: now - 5, S: 1, R: 0})
	s.Append("alpha", Round{T: now - 5, S: 1, R: 1, MS: []float64{1}})
	mem := s.Recent("alpha", now-60)
	s.Close()
	s, err = NewStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.EnsureTarget(tgt)
	disk := s.Recent("alpha", now-60)
	if len(mem) != 1 || len(disk) != 1 || mem[0].R != disk[0].R {
		t.Errorf("memory %+v, after restart %+v", mem, disk)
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
