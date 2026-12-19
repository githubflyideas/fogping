package main

import (
	"testing"
	"time"
)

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

// 24h at 15s intervals is 5760 rounds, not the 1440 ring cap.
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
