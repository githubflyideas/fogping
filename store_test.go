package main

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// The documented default ./fogping uses relative ./data; the read-only
// pool must work there, not only under absolute test directories.
func TestStoreRelativeDataDirReadOnlyPool(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(wd)
	s, err := NewStore("./data", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.CreateTarget(tcpTarget("rel-host")); err != nil {
		t.Fatal(err)
	}
	cfg, err := s.leaderConfig()
	if err != nil {
		t.Fatalf("leaderConfig with relative ./data: %v", err)
	}
	if len(cfg.Targets) != 1 {
		t.Fatalf("leaderConfig targets=%d", len(cfg.Targets))
	}
	if _, _, err := s.collectReportBatch(0, 10); err != nil {
		t.Fatalf("collectReportBatch with relative ./data: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "data", "fogping.db")); err != nil {
		t.Fatal(err)
	}
}

// A failed flush requeues buffered rounds instead of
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

func TestStoreFilesAreOwnerOnly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	s, err := NewStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.CreateTarget(tcpTarget("a"))
	for _, name := range []string{"fogping.db", "fogping.db-wal", "fogping.db-shm"} {
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			continue // WAL files exist only while there is something in them
		}
		if fi.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s is %v: others can read it", name, fi.Mode().Perm())
		}
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm()&0o077 != 0 {
		t.Errorf("the new data directory is %v", fi.Mode().Perm())
	}
}

func TestEveryConnectionGetsThePragmas(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	var conns [4]interface{ Close() error }
	for i := range conns {
		c, err := s.db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		conns[i] = c
		var temp, cache int
		if err := c.QueryRowContext(ctx, "PRAGMA temp_store").Scan(&temp); err != nil || temp != 2 {
			t.Errorf("connection %d temp_store = %d, %v; want 2 (memory)", i, temp, err)
		}
		if err := c.QueryRowContext(ctx, "PRAGMA cache_size").Scan(&cache); err != nil || cache != -32000 {
			t.Errorf("connection %d cache_size = %d, %v", i, cache, err)
		}
	}
	for _, c := range conns {
		c.Close()
	}
}

// Flushes from the loop, a full buffer and Close can meet; every round must land once.
func TestConcurrentFlushLosesNothing(t *testing.T) {
	s := newTestStore(t)
	tg := tcpTarget("busy")
	if err := s.EnsureTarget(tg); err != nil {
		t.Fatal(err)
	}
	const writers, each = 8, 60
	var wg sync.WaitGroup
	base := time.Now().Unix() - 100000
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < each; i++ {
				s.Append(tg.Name, Round{T: base + int64(w*each+i), S: 1, R: 1, MS: []float64{1}})
				if i%7 == 0 {
					s.Flush()
				}
			}
		}(w)
	}
	wg.Wait()
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM rounds`).Scan(&n)
	if n != writers*each {
		t.Errorf("%d rounds stored, want %d", n, writers*each)
	}
}

// Reading the follower configuration must not wait for a writer: it is a
// read-only snapshot. (A report batch's snapshot is read the same way; the
// batch also writes, and that part waits its turn.)
func TestSnapshotReadsDoNotWaitForWriters(t *testing.T) {
	s := newTestStore(t)
	w, err := s.db.Begin() // BEGIN IMMEDIATE: holds the write lock
	if err != nil {
		t.Fatal(err)
	}
	defer w.Rollback()
	start := time.Now()
	if _, err := s.leaderConfig(); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("snapshot reads waited %v for a writer", d)
	}
}
