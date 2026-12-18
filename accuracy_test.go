package main

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestMeasurementIntegrity(t *testing.T) {
	for _, tail := range []string{"[null]}", "[1]}]"} {
		msg := fmt.Sprintf(`{"protocol":%q,"sent":1,"received":1,"ms":%s`, probeProtocol, tail)
		if _, err := parseRoundResult([]byte(msg), 1, 1); err == nil {
			t.Errorf("accepted %s", msg)
		}
	}
	s, err := NewStore(t.TempDir(), []TargetCfg{{Name: "A"}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now().Unix()
	for i := 0; i < 36; i++ {
		if err := s.Append("A", Round{T: now - 60 + int64(i), S: 20, R: 16 - i%3}); err != nil {
			t.Fatal(err)
		}
	}
	if hit, _ := NewDetector(s).CheckBurst("A", Round{S: 20, R: 18}); hit {
		t.Error("improvement marked as burst")
	}
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("CREATE TRIGGER fail BEFORE INSERT ON rounds BEGIN SELECT RAISE(ABORT,'write failed'); END"); err != nil {
		t.Fatal(err)
	}
	if err := s.Append("A", Round{T: now, S: 1}); err != nil {
		t.Fatal(err)
	}
	if s.Close() == nil {
		t.Error("lost flush error")
	}
}

func TestHourlyWeights(t *testing.T) {
	s := newTestStore(t)
	if err := s.EnsureTarget(TargetCfg{Name: "A"}); err != nil {
		t.Fatal(err)
	}
	rows := []Round{{T: 3600, S: 2, R: 2, MS: []float64{10, 90}}, {T: 7200, S: 18}, {T: 7201, E: "local"}}
	for _, r := range rows {
		if err := s.Append("A", r); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := s.Rollup(3600, 3600); err != nil {
		t.Fatal(err)
	}
	for _, b := range [][]Bucket{s.queryHourly(context.Background(), "A", 3600, 10800), bucketizeRounds(rows)} {
		if len(b) != 2 || b[0].Sent != 2 || b[1].Sent != 18 || b[0].JitterN != 1 || b[0].Fog[2] != 10 || b[1].N != 1 {
			t.Errorf("bad weights: %+v", b)
		}
	}
}
