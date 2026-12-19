package main

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
)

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

// A parked row whose rename failed and whose old name was taken meanwhile
// must still end with a legal name: never the NUL park name.
func TestUnparkNeverStoresTheParkName(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.applyLeaderConfig(leaderConfig{Revision: 1, Targets: []wireTarget{
		wireT(uidA, "foo", "1.1.1.1"), wireT(uidB, "bar", "8.8.8.8"), wireT(uidD, "baz", "9.9.9.9")}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateTarget(tcpTarget("qux")); err != nil { // local C holds qux
		t.Fatal(err)
	}
	// A foo->baz, B bar->foo, D baz->qux (clashes with local qux).
	if _, err := s.applyLeaderConfig(leaderConfig{Revision: 2, Targets: []wireTarget{
		wireT(uidA, "baz", "1.1.1.1"), wireT(uidB, "foo", "8.8.8.8"), wireT(uidD, "qux", "9.9.9.9")}}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.db.Query(`SELECT name FROM targets`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var n string
		rows.Scan(&n)
		if n == "" || utf8.RuneCountInString(n) > 64 || strings.ContainsFunc(n, unicode.IsControl) {
			t.Errorf("stored name %q", n)
		}
		if seen[n] {
			t.Errorf("name %q twice", n)
		}
		seen[n] = true
	}
	rows.Close()
	// Once the clash is gone, the next sync gives every row the leader's name.
	if _, err := s.applyLeaderConfig(leaderConfig{Revision: 3, Targets: []wireTarget{
		wireT(uidA, "baz", "1.1.1.1"), wireT(uidB, "foo", "8.8.8.8"), wireT(uidD, "quux", "9.9.9.9")}}); err != nil {
		t.Fatal(err)
	}
	got := activeByUID(t, s)
	if got[uidA].Name != "baz" || got[uidB].Name != "foo" || got[uidD].Name != "quux" {
		t.Errorf("after the clash is gone: %+v", got)
	}
}

// Delete A, rename B->A, rename C->B in one batch.
func TestSyncDeleteAndChainedRename(t *testing.T) {
	s := newTestStore(t)
	uidA, uidB, uidC := strings.Repeat("a", 32), strings.Repeat("b", 32), strings.Repeat("c", 32)
	wt := func(uid, name, host string) wireTarget {
		return wireTarget{UID: uid, Name: name, Type: "tcp", Host: host, Port: 443, Pace: "normal"}
	}
	if _, err := s.applyLeaderConfig(leaderConfig{Protocol: 1, Revision: 1, Targets: []wireTarget{
		wt(uidA, "alpha", "1.1.1.1"), wt(uidB, "beta", "8.8.8.8"), wt(uidC, "gamma", "9.9.9.9")}}); err != nil {
		t.Fatal(err)
	}
	res, err := s.applyLeaderConfig(leaderConfig{Protocol: 1, Revision: 2, Targets: []wireTarget{
		wt(uidC, "beta", "9.9.9.9"), wt(uidB, "alpha", "8.8.8.8")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Conflicts) != 0 {
		t.Fatalf("conflicts: %+v", res.Conflicts)
	}
	active, _ := s.ActiveTargets()
	got := map[string]string{}
	for _, tgt := range active {
		got[tgt.Name] = tgt.UID
	}
	if got["alpha"] != uidB || got["beta"] != uidC || len(active) != 2 {
		t.Fatalf("mapping: %+v", got)
	}
}

// A conflicted rename must not leave the park name stored.
func TestParkNameNotStoredOnConflict(t *testing.T) {
	s := newTestStore(t)
	uidA, uidB := strings.Repeat("a", 32), strings.Repeat("b", 32)
	wt := func(uid, name string) wireTarget {
		return wireTarget{UID: uid, Name: name, Type: "tcp", Host: "1.1.1.1", Port: 443, Pace: "normal"}
	}
	if _, err := s.applyLeaderConfig(leaderConfig{Protocol: 1, Revision: 1, Targets: []wireTarget{
		wt(uidA, "alpha"), wt(uidB, "beta")}}); err != nil {
		t.Fatal(err)
	}
	// Leader sends two targets named beta: B renamed alpha->beta conflicts,
	// A parked for the rename must come back as alpha.
	if _, err := s.applyLeaderConfig(leaderConfig{Protocol: 1, Revision: 2, Targets: []wireTarget{
		wt(uidB, "beta"), wt(uidA, "beta")}}); err != nil {
		t.Fatal(err)
	}
	var parked int
	s.db.QueryRow(`SELECT COUNT(*) FROM targets WHERE name LIKE char(0)||'park:%'`).Scan(&parked)
	if parked != 0 {
		t.Fatalf("park name stored on %d rows", parked)
	}
}

// Chained (B->C, A->B) and swapped (A->B, B->A) renames in
// one leader configuration apply cleanly instead of clashing on names.
func TestChainedAndSwappedRenames(t *testing.T) {
	s := newTestStore(t)
	apply := func(ws ...wireTarget) applyResult {
		t.Helper()
		res, err := s.applyLeaderConfig(leaderConfig{Protocol: 1, Targets: ws})
		if err != nil {
			t.Fatalf("apply: %v", err)
		}
		if len(res.Conflicts) != 0 {
			t.Fatalf("conflicts: %+v", res.Conflicts)
		}
		return res
	}
	nameOf := func(u byte) string {
		t.Helper()
		var name string
		if err := s.db.QueryRow(`SELECT name FROM targets WHERE uid=?`, uid(u)).Scan(&name); err != nil {
			t.Fatalf("uid %c: %v", u, err)
		}
		return name
	}

	apply(wire('a', "alpha"), wire('b', "beta"))
	// Chained: beta -> gamma, alpha -> beta in one batch.
	apply(wire('a', "beta"), wire('b', "gamma"))
	if nameOf('a') != "beta" || nameOf('b') != "gamma" {
		t.Fatalf("chained rename: a=%s b=%s", nameOf('a'), nameOf('b'))
	}
	// Swapped: beta <-> gamma in one batch.
	apply(wire('a', "gamma"), wire('b', "beta"))
	if nameOf('a') != "gamma" || nameOf('b') != "beta" {
		t.Fatalf("swapped rename: a=%s b=%s", nameOf('a'), nameOf('b'))
	}
	var parked int
	s.db.QueryRow(`SELECT COUNT(*) FROM targets WHERE name LIKE char(0) || 'park:%'`).Scan(&parked)
	if parked != 0 {
		t.Fatalf("%d rows left parked", parked)
	}
}
