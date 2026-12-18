package main

import (
	"context"
	"testing"
	"time"
)

// A follower's history outlives the raw window as hourly buckets, like the
// leader's own, and goes when the node or the target does.
func TestFollowerHistoryKeptAsHourly(t *testing.T) {
	s := newTestStore(t)
	nodeID, err := s.addNode("tokyo", sha256Hex("tok-1"), time.Now(), 10)
	if err != nil {
		t.Fatal(err)
	}
	const uid = "0123456789abcdef0123456789abcdef"
	now := time.Now().UTC().Truncate(time.Hour)
	old := now.Add(-5 * 24 * time.Hour)
	p := reportPayload{
		Protocol: clusterProtocol,
		Targets:  []reportTarget{{UID: uid, Name: "edge", Type: typeTCP, Host: "1.1.1.1", Port: 443}},
		Rounds: []reportRound{
			{UID: uid, T: old.Unix() + 60, S: 10, R: 10, MS: []float64{10, 12, 14, 16, 18, 10, 12, 14, 16, 18}},
			{UID: uid, T: old.Unix() + 120, S: 10, R: 9, MS: []float64{11, 13, 15, 17, 20, 11, 13, 15, 17}},
			{UID: uid, T: now.Unix() - 60, S: 10, R: 10, MS: []float64{5, 5, 5, 5, 5, 5, 5, 5, 5, 5}},
		},
	}
	if _, _, err := s.applyReport(nodeID, p, now); err != nil {
		t.Fatal(err)
	}
	s.Retention(now, 2, 93)

	var raw int
	s.db.QueryRow(`SELECT COUNT(*) FROM node_rounds WHERE node_id = ?`, nodeID).Scan(&raw)
	if raw != 1 {
		t.Fatalf("raw rounds left: %d, want 1 (the recent one)", raw)
	}
	ser := s.ReadNodeRange(context.Background(), nodeID, uid, now.Add(-7*24*time.Hour).Unix(), now.Unix())
	if ser.Tier != "hourly" || len(ser.Buckets) != 2 {
		t.Fatalf("tier %q, %d buckets, want hourly and 2: %+v", ser.Tier, len(ser.Buckets), ser.Buckets)
	}
	b := ser.Buckets[0]
	if b.T != old.Unix() || b.N != 2 || b.Sent != 20 || b.Loss != 5 {
		t.Errorf("rolled-up bucket: %+v", b)
	}
	// Running retention again does not change or duplicate the bucket.
	s.Retention(now, 2, 93)
	if again := s.ReadNodeRange(context.Background(), nodeID, uid, now.Add(-7*24*time.Hour).Unix(), now.Unix()); len(again.Buckets) != 2 || again.Buckets[0].N != 2 {
		t.Errorf("second retention: %+v", again.Buckets)
	}
	// Past the keep window the bucket goes too.
	s.Retention(now.Add(100*24*time.Hour), 2, 93)
	var hourly int
	s.db.QueryRow(`SELECT COUNT(*) FROM node_rounds_hourly WHERE node_id = ?`, nodeID).Scan(&hourly)
	if hourly != 0 {
		t.Errorf("hourly buckets past keep window: %d", hourly)
	}
}

func TestFollowerHourlyGoesWithNodeAndTarget(t *testing.T) {
	s := newTestStore(t)
	nodeID, _ := s.addNode("osaka", sha256Hex("tok-2"), time.Now(), 10)
	const a, b = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	now := time.Now().UTC().Truncate(time.Hour)
	old := now.Add(-3 * 24 * time.Hour).Unix()
	tg := func(uid string) reportTarget {
		return reportTarget{UID: uid, Name: uid[:1], Type: typeTCP, Host: "1.1.1.1", Port: 443}
	}
	p := reportPayload{Protocol: clusterProtocol, Targets: []reportTarget{tg(a), tg(b)},
		Rounds: []reportRound{{UID: a, T: old, S: 1, R: 1, MS: []float64{1}}, {UID: b, T: old, S: 1, R: 1, MS: []float64{1}}}}
	if _, _, err := s.applyReport(nodeID, p, now); err != nil {
		t.Fatal(err)
	}
	s.Retention(now, 2, 93)
	count := func() (n int) {
		s.db.QueryRow(`SELECT COUNT(*) FROM node_rounds_hourly WHERE node_id = ?`, nodeID).Scan(&n)
		return
	}
	if count() != 2 {
		t.Fatalf("hourly rows: %d, want 2", count())
	}
	p = reportPayload{Protocol: clusterProtocol, Targets: []reportTarget{tg(a)}, TargetsComplete: true}
	if _, _, err := s.applyReport(nodeID, p, now); err != nil {
		t.Fatal(err)
	}
	if count() != 1 {
		t.Fatalf("after the follower dropped a target: %d, want 1", count())
	}
	s.deleteNodeData(nodeID)
	if count() != 0 {
		t.Fatalf("after the node was removed: %d", count())
	}
}

// A round that arrives late for an hour already kept as a bucket is refused
// (counted as dropped): it would replace the whole hour with itself.
func TestLateRoundDoesNotOverwriteArchivedHour(t *testing.T) {
	s := newTestStore(t)
	nodeID, _ := s.addNode("sendai", sha256Hex("tok-3"), time.Now(), 10)
	const uid = "cccccccccccccccccccccccccccccccc"
	now := time.Now().UTC().Truncate(time.Hour)
	hour := now.Add(-4 * 24 * time.Hour).Unix()
	tg := []reportTarget{{UID: uid, Name: "c", Type: typeTCP, Host: "1.1.1.1", Port: 443}}
	var rounds []reportRound
	for i := int64(0); i < 60; i++ {
		rounds = append(rounds, reportRound{UID: uid, T: hour + i*60, S: 1, R: 1, MS: []float64{10}})
	}
	if _, _, err := s.applyReport(nodeID, reportPayload{Protocol: clusterProtocol, Targets: tg, Rounds: rounds}, now); err != nil {
		t.Fatal(err)
	}
	s.Retention(now, 2, 93)
	late := reportPayload{Protocol: clusterProtocol, Targets: tg, Rounds: []reportRound{{UID: uid, T: hour + 30, S: 1, R: 0}}}
	acc, drop, err := s.applyReport(nodeID, late, now)
	if err != nil || acc != 0 || drop != 1 {
		t.Fatalf("late round into an archived hour: accepted %d dropped %d %v", acc, drop, err)
	}
	s.Retention(now.Add(24*time.Hour), 2, 93)
	ser := s.ReadNodeRange(context.Background(), nodeID, uid, hour, now.Unix())
	if len(ser.Buckets) != 1 || ser.Buckets[0].N != 60 {
		t.Fatalf("archived hour after a late round: %+v", ser.Buckets)
	}
}

func TestEveryNodeIsRolledUp(t *testing.T) {
	s := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Hour)
	old := now.Add(-3 * 24 * time.Hour).Unix()
	const uid = "dddddddddddddddddddddddddddddddd"
	for i, name := range []string{"a", "b", "c"} {
		id, err := s.addNode(name, sha256Hex("tok-n"+name), time.Now(), 10)
		if err != nil {
			t.Fatal(err)
		}
		p := reportPayload{Protocol: clusterProtocol, Targets: []reportTarget{{UID: uid, Name: "x", Type: typeTCP, Host: "1.1.1.1", Port: 443}},
			Rounds: []reportRound{{UID: uid, T: old + int64(i), S: 1, R: 1, MS: []float64{1}}}}
		if _, _, err := s.applyReport(id, p, now); err != nil {
			t.Fatal(err)
		}
	}
	s.Retention(now, 2, 93)
	var raw, hourly int
	s.db.QueryRow(`SELECT COUNT(*) FROM node_rounds`).Scan(&raw)
	s.db.QueryRow(`SELECT COUNT(*) FROM node_rounds_hourly`).Scan(&hourly)
	if raw != 0 || hourly != 3 {
		t.Fatalf("raw %d hourly %d, want 0 and 3", raw, hourly)
	}
}
