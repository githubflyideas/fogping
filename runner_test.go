package main

import (
	"testing"
	"time"
)

func TestRunnerStopEndsEveryLoop(t *testing.T) {
	s := newTestStore(t)
	run := NewRunner(ProbeCfg{IntervalSec: 3600, Packets: 1, TimeoutMs: 50}, s, NewDetector(s))
	if _, err := s.CreateTarget(tcpTarget("one")); err != nil {
		t.Fatal(err)
	}
	if err := run.Reload(); err != nil {
		t.Fatal(err)
	}
	run.Stop()
	run.Stop() // twice is fine
	if len(run.live) != 0 {
		t.Errorf("%d loops still registered", len(run.live))
	}
}

// After Stop nothing restarts the probes (a sync that lands late calls
// Reload), and Wait sees every loop end.
func TestRunnerStaysStoppedAndDrains(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateTarget(TargetCfg{Name: "A", Type: typeTCP, Host: "127.0.0.1", Port: 9}); err != nil {
		t.Fatal(err)
	}
	r := NewRunner(ProbeCfg{IntervalSec: 1, Packets: 1, TimeoutMs: 50}, s, NewDetector(s))
	if err := r.Reload(); err != nil {
		t.Fatal(err)
	}
	if len(r.Targets()) != 1 {
		t.Fatalf("running before Stop: %d, want 1", len(r.Targets()))
	}
	r.Stop()
	if err := r.Reload(); err != nil {
		t.Fatal(err)
	}
	if n := len(r.Targets()); n != 0 {
		t.Fatalf("%d probe loops running after Stop and a late Reload", n)
	}
	if !r.Wait(5 * time.Second) {
		t.Fatal("probe loops did not end")
	}
}
