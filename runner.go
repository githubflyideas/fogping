package main

import (
	"log"
	"sort"
	"sync"
	"time"
)

// Runner owns the set of running probe loops, keyed by target id. Every change
// goes through Reload, which diffs the DB against what is
// running. One mutex, one writer path; the web handlers only read snapshots.
type Runner struct {
	reloadMu sync.Mutex
	mu       sync.Mutex
	probe    ProbeCfg
	store    *Store
	det      *Detector
	live     map[int64]liveTarget
	stopped  bool           // after Stop nothing starts again
	loops    sync.WaitGroup // running probe loops
}

type liveTarget struct {
	cfg  TargetCfg
	stop chan struct{}
}

func NewRunner(p ProbeCfg, s *Store, d *Detector) *Runner {
	return &Runner{probe: p, store: s, det: d, live: map[int64]liveTarget{}}
}

// Reload re-reads active targets from the DB and applies the difference.
func (r *Runner) Reload() error {
	r.reloadMu.Lock()
	defer r.reloadMu.Unlock()
	ts, err := r.store.ActiveTargets()
	if err != nil {
		return err
	}
	r.apply(ts)
	return nil
}

func (r *Runner) apply(fresh []TargetCfg) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return // shutting down: a late sync must not restart probes
	}
	want := map[int64]TargetCfg{}
	for _, t := range fresh {
		want[t.ID] = t
	}
	// Removals go first and renames are applied as one batch: the store keys
	// its live state by name, so doing them one by one in map order could let
	// a rename land on a name another target still held (A->B before B->C, or
	// B renamed to the name of a target removed later in the loop).
	renames := map[string]string{}
	for id, lt := range r.live {
		t, ok := want[id]
		if ok && sameTarget(t, lt.cfg) {
			// Same probe: keep it running, but take the labels that do not change
			// what is probed (group), so the console shows the new ones.
			lt.cfg = t
			r.live[id] = lt
			continue
		}
		close(lt.stop)
		delete(r.live, id)
		switch {
		case !ok:
			r.store.RemoveTarget(lt.cfg.Name)
			log.Printf("[%s] target removed (history kept)", lt.cfg.Name)
		case t.Name != lt.cfg.Name:
			renames[lt.cfg.Name] = t.Name
			log.Printf("[%s] renamed to %q", lt.cfg.Name, t.Name)
		}
	}
	r.store.RenameTargets(renames)
	for id, t := range want {
		if _, ok := r.live[id]; ok {
			continue
		}
		if err := r.store.EnsureTarget(t); err != nil {
			log.Printf("[%s] init failed: %v", t.Name, err)
			continue
		}
		stop := make(chan struct{})
		r.live[id] = liveTarget{cfg: t, stop: stop}
		r.loops.Add(1)
		go func() {
			defer r.loops.Done()
			probeLoop(t, r.probe, r.store, r.det, stop)
		}()
		log.Printf("[%s] probing %s", t.Name, targetAddr(t))
	}
}

// Targets is a snapshot of what is running, in creation order.
// Stop ends every probe loop. Reload and the web handlers must not be used after.
func (r *Runner) Stop() {
	r.reloadMu.Lock()
	defer r.reloadMu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopped = true
	for id, lt := range r.live {
		close(lt.stop)
		delete(r.live, id)
	}
}

// Wait waits up to d for the probe loops Stop ended to return, so their last
// rounds are in the store before it closes.
func (r *Runner) Wait(d time.Duration) bool { return waitGroup(&r.loops, d) }

// background counts the long-lived goroutines main and the web UI start
// (flush, housekeeping, cluster loops), so shutdown can wait for them.
var background sync.WaitGroup

func goBackground(f func()) {
	background.Add(1)
	go func() {
		defer background.Done()
		f()
	}()
}

func waitGroup(wg *sync.WaitGroup, d time.Duration) bool {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

func (r *Runner) Targets() []TargetCfg {
	r.mu.Lock()
	out := make([]TargetCfg, 0, len(r.live))
	for _, lt := range r.live {
		out = append(out, lt.cfg)
	}
	r.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
