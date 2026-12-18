package main

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// H1: the documented default ./fogping uses relative ./data; the read-only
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

func wireT(uid, name, host string) wireTarget {
	return wireTarget{UID: uid, Name: name, Type: "tcp", Host: host, Port: 443, Pace: "normal"}
}

func activeByUID(t *testing.T, s *Store) map[string]TargetCfg {
	t.Helper()
	act, err := s.ActiveTargets()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]TargetCfg{}
	for _, a := range act {
		out[a.UID] = a
	}
	return out
}

const (
	uidA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	uidB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	uidC = "cccccccccccccccccccccccccccccccc"
	uidD = "dddddddddddddddddddddddddddddddd"
)

// Rename/delete/add combinations in one sync revision: no false conflicts,
// each uid keeps its row id (history) and ends with the leader's name.
func TestSyncRenameMatrix(t *testing.T) {
	cases := []struct {
		name string
		rev2 []wireTarget
		want map[string]string // uid -> name
	}{
		{"swap", []wireTarget{wireT(uidA, "beta", "1.1.1.1"), wireT(uidB, "alpha", "8.8.8.8")},
			map[string]string{uidA: "beta", uidB: "alpha"}},
		{"chain", []wireTarget{wireT(uidA, "beta", "1.1.1.1"), wireT(uidB, "gamma", "8.8.8.8"), wireT(uidC, "alpha", "9.9.9.9")},
			map[string]string{uidA: "beta", uidB: "gamma", uidC: "alpha"}},
		{"delete+rename", []wireTarget{wireT(uidB, "alpha", "8.8.8.8")},
			map[string]string{uidB: "alpha"}},
		{"rename+new takes old name", []wireTarget{wireT(uidD, "alpha", "4.4.4.4"), wireT(uidA, "alpha2", "1.1.1.1"), wireT(uidB, "beta", "8.8.8.8")},
			map[string]string{uidA: "alpha2", uidB: "beta", uidD: "alpha"}},
		{"same-name replace", []wireTarget{wireT(uidD, "alpha", "4.4.4.4"), wireT(uidB, "beta", "8.8.8.8")},
			map[string]string{uidB: "beta", uidD: "alpha"}},
		{"delete all", nil, map[string]string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestStore(t)
			rev1 := []wireTarget{wireT(uidA, "alpha", "1.1.1.1"), wireT(uidB, "beta", "8.8.8.8"), wireT(uidC, "gamma", "9.9.9.9")}
			if _, err := s.applyLeaderConfig(leaderConfig{Revision: 1, Targets: rev1}); err != nil {
				t.Fatal(err)
			}
			before := activeByUID(t, s)
			res, err := s.applyLeaderConfig(leaderConfig{Revision: 2, Targets: tc.rev2})
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Conflicts) != 0 {
				t.Fatalf("conflicts: %+v", res.Conflicts)
			}
			after := activeByUID(t, s)
			if len(after) != len(tc.want) {
				t.Fatalf("active=%v want %v", after, tc.want)
			}
			for uid, name := range tc.want {
				got, ok := after[uid]
				if !ok || got.Name != name {
					t.Fatalf("uid %s = %+v want name %s", uid, got, name)
				}
				if old, existed := before[uid]; existed && old.ID != got.ID {
					t.Fatalf("uid %s row id changed %d -> %d (history lost)", uid, old.ID, got.ID)
				}
			}
		})
	}
}

// Random permutations of names across uids, many rounds: history never crosses.
func TestSyncRenameRandomPermutations(t *testing.T) {
	s := newTestStore(t)
	uids := []string{uidA, uidB, uidC, uidD}
	names := []string{"alpha", "beta", "gamma", "delta"}
	hosts := []string{"1.1.1.1", "8.8.8.8", "9.9.9.9", "4.4.4.4"}
	mk := func(perm []int) []wireTarget {
		var out []wireTarget
		for i, uid := range uids {
			out = append(out, wireT(uid, names[perm[i]], hosts[i]))
		}
		return out
	}
	if _, err := s.applyLeaderConfig(leaderConfig{Revision: 1, Targets: mk([]int{0, 1, 2, 3})}); err != nil {
		t.Fatal(err)
	}
	ids := map[string]int64{}
	for uid, a := range activeByUID(t, s) {
		ids[uid] = a.ID
	}
	rng := rand.New(rand.NewSource(1813))
	for rev := int64(2); rev < 62; rev++ {
		perm := rng.Perm(4)
		// shuffle batch order too
		batch := mk(perm)
		rng.Shuffle(len(batch), func(i, j int) { batch[i], batch[j] = batch[j], batch[i] })
		res, err := s.applyLeaderConfig(leaderConfig{Revision: rev, Targets: batch})
		if err != nil {
			t.Fatalf("rev %d perm %v: %v", rev, perm, err)
		}
		if len(res.Conflicts) != 0 {
			t.Fatalf("rev %d perm %v conflicts %+v", rev, perm, res.Conflicts)
		}
		after := activeByUID(t, s)
		for i, uid := range uids {
			got := after[uid]
			if got.Name != names[perm[i]] || got.ID != ids[uid] {
				t.Fatalf("rev %d uid %s = name %s id %d, want %s id %d", rev, uid, got.Name, got.ID, names[perm[i]], ids[uid])
			}
		}
	}
}

// Runner live state: swapped names and delete+rename in one reload keep
// each target's ring with its own id.
func TestRunnerBatchRenameSwapAndDeleteRename(t *testing.T) {
	s := newTestStore(t)
	a, err := s.CreateTarget(tcpTarget("alpha"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.CreateTarget(tcpTarget("beta"))
	if err != nil {
		t.Fatal(err)
	}
	run := NewRunner(ProbeCfg{IntervalSec: 3600, Packets: 1, TimeoutMs: 50}, s, NewDetector(s))
	defer func() { run.Stop(); run.Wait(2 * time.Second) }()
	if err := run.Reload(); err != nil {
		t.Fatal(err)
	}
	_ = s.Append("alpha", Round{T: 1700000001, S: 1, R: 1, MS: []float64{11}})
	_ = s.Append("beta", Round{T: 1700000002, S: 1, R: 1, MS: []float64{22}})
	for _, q := range []struct {
		sql string
		id  int64
	}{
		{`UPDATE targets SET name='__tmp__' WHERE id=?`, a.ID},
		{`UPDATE targets SET name='alpha' WHERE id=?`, b.ID},
		{`UPDATE targets SET name='beta' WHERE id=?`, a.ID},
	} {
		if _, err := s.db.Exec(q.sql, q.id); err != nil {
			t.Fatal(err)
		}
	}
	if err := run.Reload(); err != nil {
		t.Fatal(err)
	}
	s.mu.RLock()
	idAlpha, ringAlpha := s.ids["alpha"], append([]Round(nil), s.rings["alpha"]...)
	idBeta, ringBeta := s.ids["beta"], append([]Round(nil), s.rings["beta"]...)
	s.mu.RUnlock()
	if idAlpha != b.ID || idBeta != a.ID {
		t.Fatalf("swap ids alpha=%d beta=%d want %d/%d", idAlpha, idBeta, b.ID, a.ID)
	}
	has := func(ring []Round, ts int64) bool {
		for _, r := range ring {
			if r.T == ts {
				return true
			}
		}
		return false
	}
	if !has(ringAlpha, 1700000002) || has(ringAlpha, 1700000001) ||
		!has(ringBeta, 1700000001) || has(ringBeta, 1700000002) {
		t.Fatalf("rings crossed: alpha=%+v beta=%+v", ringAlpha, ringBeta)
	}
	if _, err := s.db.Exec(`UPDATE targets SET active=0, name='__del__' WHERE id=?`, b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE targets SET name='alpha' WHERE id=?`, a.ID); err != nil {
		t.Fatal(err)
	}
	if err := run.Reload(); err != nil {
		t.Fatal(err)
	}
	s.mu.RLock()
	idAlpha, _, okBeta := s.ids["alpha"], s.ids["beta"], false
	_, okBeta = s.ids["beta"]
	s.mu.RUnlock()
	if idAlpha != a.ID || okBeta {
		t.Fatalf("delete+rename alpha id=%d beta present=%v", idAlpha, okBeta)
	}
	fmt.Println("runner rename ok")
}
