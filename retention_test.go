package main

import (
	"context"
	"testing"
	"time"
)

func TestRetentionArchivesLocalRoundsAfterLongDowntime(t *testing.T) {
	s := newTestStore(t)
	tgt, err := s.CreateTarget(tcpTarget("downtime-host"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureTarget(tgt); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Hour)
	oldHour := now.Add(-5 * 24 * time.Hour).Unix()

	// Write raw rounds older than HotDays (2 days) with no prior Rollup.
	if err := s.Append(tgt.Name, Round{T: oldHour + 60, S: 4, R: 4, MS: []float64{10, 12, 14, 16}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(tgt.Name, Round{T: oldHour + 120, S: 4, R: 3, MS: []float64{20, 22, 24}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}

	// Simulate restart after > HotDays downtime: Retention runs before any Rollup covers oldHour.
	s.Retention(now, 2, 30)

	// Raw rounds older than 2d must be pruned, but the hourly bucket must be preserved.
	var rawCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM rounds WHERE target_id = ?`, tgt.ID).Scan(&rawCount); err != nil {
		t.Fatal(err)
	}
	if rawCount != 0 {
		t.Fatalf("expected 0 raw rounds after retention, got %d", rawCount)
	}
	ser := s.ReadRange(context.Background(), tgt.Name, oldHour-bucketSec, now.Unix())
	if ser.Tier != "hourly" || len(ser.Buckets) != 1 {
		t.Fatalf("expected 1 archived hourly bucket after long downtime, got tier=%q len=%d", ser.Tier, len(ser.Buckets))
	}
	if ser.Buckets[0].T != oldHour || ser.Buckets[0].N != 2 {
		t.Fatalf("unexpected bucket: %+v", ser.Buckets[0])
	}
}

func TestRetentionPreservesPartialBoundaryHour(t *testing.T) {
	s := newTestStore(t)
	tgt, err := s.CreateTarget(tcpTarget("boundary-host"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureTarget(tgt); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Hour).Add(35 * time.Minute)
	boundaryHour := now.AddDate(0, 0, -2).Truncate(time.Hour).Unix()
	priorHour := boundaryHour - bucketSec
	if err := s.Append(tgt.Name, Round{T: priorHour + 60, S: 4, R: 4, MS: []float64{10, 11, 12, 13}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(tgt.Name, Round{T: boundaryHour + 15*60, S: 4, R: 4, MS: []float64{20, 21, 22, 23}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	s.Retention(now, 2, 30)
	var priorRaw, boundaryRaw int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM rounds WHERE target_id = ? AND t < ?`, tgt.ID, boundaryHour).Scan(&priorRaw)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM rounds WHERE target_id = ? AND t >= ?`, tgt.ID, boundaryHour).Scan(&boundaryRaw)
	if priorRaw != 0 {
		t.Fatalf("expected 0 raw rounds in prior hour, got %d", priorRaw)
	}
	if boundaryRaw != 1 {
		t.Fatalf("partial boundary hour raw round was dropped without archiving (got %d, want 1)", boundaryRaw)
	}
	var archived int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM rounds_hourly WHERE target_id = ? AND t = ?`, tgt.ID, priorHour).Scan(&archived)
	if archived != 1 {
		t.Fatalf("expected prior hour archived in rounds_hourly, got %d", archived)
	}
}

func TestRetentionPrunesOrphanedHourlyRows(t *testing.T) {
	s := newTestStore(t)
	now := time.Now().Truncate(time.Hour)
	oldT := now.AddDate(0, 0, -40).Unix()
	if _, err := s.db.Exec(`INSERT INTO rounds_hourly(target_id,t,lo,p50,p90,p99,hi,loss_pct,bursts,n) VALUES(9999,?,1,2,3,4,5,0,0,1)`, oldT); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO node_rounds_hourly(node_id,target_uid,t,bucket) VALUES(8888,'orphan-uid',?,'{"t":1}')`, oldT); err != nil {
		t.Fatal(err)
	}
	s.Retention(now, 2, 30)
	var localLeft, nodeLeft int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM rounds_hourly WHERE target_id = 9999`).Scan(&localLeft)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM node_rounds_hourly WHERE node_id = 8888`).Scan(&nodeLeft)
	if localLeft != 0 || nodeLeft != 0 {
		t.Fatalf("orphaned hourly rows survived retention: local=%d node=%d", localLeft, nodeLeft)
	}
}

func TestRetentionRunsOnceADayEvenIfLate(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 12, 18, h, m, 0, 0, time.Local) }
	if _, due := retentionDue("", at(0, 4)); due {
		t.Error("ran before 00:05")
	}
	day, due := retentionDue("", at(0, 7)) // the 00:05 check was missed
	if !due {
		t.Fatal("a missed 00:05 skipped the day")
	}
	if _, due := retentionDue(day, at(13, 0)); due {
		t.Error("ran twice in a day")
	}
	if _, due := retentionDue("", at(10, 0)); !due {
		t.Error("a restart during the day never cleans up that day")
	}
}
