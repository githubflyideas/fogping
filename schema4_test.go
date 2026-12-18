package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A version-3 database (fogping 1.6) opens with every target given its own
// identity, nothing marked synced or stopped, and its old hourly buckets still
// readable without the columns they never had.
func TestMigrateV4FromV3KeepsEverything(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite3", filepath.Join(dir, "fogping.db"))
	if err != nil {
		t.Fatal(err)
	}
	tx, _ := db.Begin()
	for _, m := range migrations[:3] {
		if err := m(tx); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		`INSERT INTO targets(name,host,active) VALUES('a','192.0.2.1',1),('b','192.0.2.2',1),('gone','192.0.2.3',0)`,
		`INSERT INTO rounds_hourly(target_id,t,lo,p50,p90,p99,hi,loss_pct,bursts,n) VALUES(1,3600,1,2,3,4,5,0.5,0,60)`,
		`PRAGMA user_version = 3`,
	} {
		if _, err := tx.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s, err := NewStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rows, err := s.db.Query(`SELECT name, uid, origin, stopped, grp FROM targets ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	n := 0
	for rows.Next() {
		var name, uid, origin, grp string
		var stopped int
		if err := rows.Scan(&name, &uid, &origin, &stopped, &grp); err != nil {
			t.Fatal(err)
		}
		n++
		if !validUID(uid) || seen[uid] {
			t.Errorf("%s: uid %q is not a fresh 32-hex identity", name, uid)
		}
		seen[uid] = true
		if origin != "local" || stopped != 0 || grp != "" {
			t.Errorf("%s: origin=%q stopped=%d grp=%q, want local/0/empty", name, origin, stopped, grp)
		}
	}
	rows.Close()
	if n != 3 {
		t.Fatalf("%d targets after upgrade, want 3 (deleted ones too)", n)
	}
	if err := s.EnsureTarget(TargetCfg{Name: "a"}); err != nil {
		t.Fatal(err)
	}
	b := s.queryHourly(context.Background(), "a", 0, 7200)
	if len(b) != 1 || len(b[0].Q) != 5 || b[0].Q[1] != 2 {
		t.Fatalf("old bucket lost or changed: %+v", b)
	}
	if b[0].Fog != nil || b[0].P95 != nil || b[0].Jitter != nil || b[0].MaxLoss != nil {
		t.Fatalf("an old bucket must not invent the new numbers: %+v", b[0])
	}
	// A uid can never be shared: the index refuses it.
	if _, err := s.db.Exec(`UPDATE targets SET uid=(SELECT uid FROM targets WHERE name='a') WHERE name='b'`); err == nil {
		t.Fatal("two targets were allowed one uid")
	}
}

// One hour of known rounds rolls up to the exact new columns.
func TestRollupKeepsFogPercentilesJitterAndWorstRound(t *testing.T) {
	s, err := NewStore(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.EnsureTarget(TargetCfg{Name: "x"})
	h := time.Now().Add(-3*time.Hour).Unix() / bucketSec * bucketSec
	// Samples 1..100 spread over ten rounds; jitter inside each round is 1 ms.
	for i := 0; i < 10; i++ {
		ms := make([]float64, 10)
		for j := range ms {
			ms[j] = float64(i*10 + j + 1)
		}
		s.Append("x", Round{T: h + int64(i)*60, S: 10, R: 10, MS: ms})
	}
	// A round losing 4 of 10 sets the worst-round loss; a failed probe is ignored.
	s.Append("x", Round{T: h + 900, S: 10, R: 6, MS: []float64{50, 50, 50, 50, 50, 50}})
	s.Append("x", Round{T: h + 960, E: "dns failed"})
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := s.Rollup(h, h); err != nil {
		t.Fatal(err)
	}
	b := s.queryHourly(context.Background(), "x", h, h+bucketSec)
	if len(b) != 1 {
		t.Fatalf("buckets: %+v", b)
	}
	// 106 samples sorted: 1..49, seven 50s, 51..100. Index int(105*p).
	want := []float64{11, 27, 50, 73, 89} // p10, p25, p50, p75, p90
	for i, v := range want {
		if b[0].Fog == nil || b[0].Fog[i] != v {
			t.Fatalf("fog = %v, want %v", b[0].Fog, want)
		}
	}
	if b[0].P95 == nil || *b[0].P95 != 94 {
		t.Errorf("p95 = %v, want 94", b[0].P95)
	}
	// Ten rounds of 1 ms and one of 0 ms.
	if b[0].Jitter == nil || *b[0].Jitter != round2(10.0/11) {
		t.Errorf("jitter = %v, want %v", b[0].Jitter, round2(10.0/11))
	}
	if b[0].MaxLoss == nil || *b[0].MaxLoss != 40 {
		t.Errorf("max_loss = %v, want 40", b[0].MaxLoss)
	}
}

// steady is a healthy link with ordinary noise: latency and jitter both vary a
// little from round to round, so the baseline has a real spread (MAD > 0).
func steady(n int, t0 int64, ms float64) []Round {
	out := make([]Round, n)
	for i := range out {
		m, d := ms+0.3*float64(i%5), 0.2+0.05*float64(i%4)
		out[i] = Round{T: t0 + int64(i)*60, S: 5, R: 5, MS: []float64{m, m + d, m - d, m + d/2, m}}
	}
	return out
}

func TestTargetStatus(t *testing.T) {
	base := steady(40, 0, 20)
	with := func(tail ...Round) []Round { return append(append([]Round(nil), base...), tail...) }
	slow := Round{S: 5, R: 5, MS: []float64{60, 61, 59, 60, 62}}
	cases := []struct {
		name string
		rec  []Round
		want string
	}{
		{"nothing yet", nil, statusNoData},
		{"only probe errors", []Round{{E: "dns"}, {E: "dns"}}, statusNoData},
		{"steady", base, statusOK},
		{"latest round unanswered", with(Round{S: 5, R: 0}), statusDown},
		{"a probe error after an unanswered round is still down", with(Round{S: 5, R: 0}, Round{E: "x"}), statusDown},
		{"three lossy rounds", with(Round{S: 5, R: 4, MS: []float64{20, 20, 20, 20}}, Round{S: 5, R: 3, MS: []float64{20, 20, 20}}, Round{S: 5, R: 4, MS: []float64{20, 20, 20, 20}}), statusLoss},
		{"two lossy rounds are not yet loss", with(Round{S: 5, R: 4, MS: []float64{20, 20, 20, 20}}, Round{S: 5, R: 4, MS: []float64{20, 20, 20, 20}}), statusOK},
		{"lossy rounds interrupted by a clean one", with(Round{S: 5, R: 4, MS: []float64{20}}, Round{S: 5, R: 5, MS: []float64{20}}, Round{S: 5, R: 4, MS: []float64{20}}), statusOK},
		{"latency far above the baseline", with(slow, slow, slow), statusJitter},
		{"one slow round is not enough", with(base[0], base[1], slow), statusOK},
		{"too little history to judge latency", append(steady(10, 0, 20), slow, slow, slow), statusOK},
		// Replies swing between 1 and 20 ms: p95 is no higher than usual, but
		// consecutive replies differ by 19 ms.
		{"jitter far above the baseline, latency not", with(
			Round{S: 5, R: 5, MS: []float64{1, 20, 1, 20, 1}},
			Round{S: 5, R: 5, MS: []float64{1, 20, 1, 20, 1}},
			Round{S: 5, R: 5, MS: []float64{1, 20, 1, 20, 1}}), statusJitter},
		{"history mostly unanswered rounds is too little to judge", append(append(lost(20), steady(13, 0, 20)...), slow, slow, slow), statusOK},
		{"under a millisecond above a quiet line is not degraded", append(quiet(40, 1.0), flatR(1.5), flatR(1.5), flatR(1.5)), statusOK},
		{"far above a flat line is degraded", append(flat(40, 10), flatR(30), flatR(30), flatR(30)), statusJitter},
	}
	for _, c := range cases {
		if got := targetStatus(c.rec); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

// lost is n rounds that each got some reply, none timed (a prober that reports
// counts only), so they carry no latency to compare.
func lost(n int) []Round {
	out := make([]Round, n)
	for i := range out {
		out[i] = Round{S: 5, R: 5}
	}
	return out
}

func flatR(ms float64) Round { return Round{S: 3, R: 3, MS: []float64{ms, ms, ms}} }

// quiet varies by a few hundredths of a millisecond: a tiny MAD, so any
// rise has a huge z-score.
func quiet(n int, ms float64) []Round {
	out := make([]Round, n)
	for i := range out {
		out[i] = flatR(ms + float64(i%3)*0.01)
	}
	return out
}

func flat(n int, ms float64) []Round {
	out := make([]Round, n)
	for i := range out {
		out[i] = flatR(ms)
	}
	return out
}

func TestSummary(t *testing.T) {
	s, err := NewStore(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now()
	t0 := now.Add(-50 * time.Minute).Unix()
	ts := []TargetCfg{
		{ID: 1, UID: "u1", Name: "calm", Host: "192.0.2.1", Type: typeICMP, Group: "core"},
		{ID: 2, Name: "dead", Host: "192.0.2.2", Type: typeICMP},
		{ID: 3, Name: "fresh", Host: "192.0.2.3", Type: typeICMP},
		{ID: 4, Name: "lossy", Host: "192.0.2.4", Type: typeICMP},
		{ID: 5, Name: "lossier", Host: "192.0.2.5", Type: typeICMP},
	}
	for _, tg := range ts {
		s.EnsureTarget(tg)
	}
	for _, r := range steady(45, t0, 20) {
		s.Append("calm", r)
	}
	// Two hours ago "calm" lost a whole round: that hour's worst is 100%.
	// A clean round later in that hour must not hide it.
	two := now.Add(-2*time.Hour).Unix() / bucketSec * bucketSec
	s.rings["calm"] = append([]Round{{T: two + 60, S: 5, R: 0}, {T: two + 120, S: 5, R: 5, MS: []float64{20, 20, 20, 20, 20}}}, s.rings["calm"]...)
	for _, r := range steady(5, t0, 30) {
		s.Append("dead", r)
	}
	s.Append("dead", Round{T: now.Unix() - 10, S: 5, R: 0})
	for i := 0; i < 3; i++ {
		s.Append("lossy", Round{T: t0 + int64(i)*60, S: 10, R: 9, MS: []float64{20, 20, 20, 20, 20, 20, 20, 20, 20}})
		s.Append("lossier", Round{T: t0 + int64(i)*60, S: 10, R: 5, MS: []float64{20, 20, 20, 20, 20}})
	}

	sum := buildSummary(s, ts, time.Hour, now)
	var order []string
	for _, it := range sum.Targets {
		order = append(order, it.Name+":"+it.Status)
	}
	if got := strings.Join(order, " "); got != "dead:down lossier:loss lossy:loss calm:ok fresh:nodata" {
		t.Fatalf("order: %s", got)
	}
	if sum.Window != 3600 || sum.Counts[statusLoss] != 2 || sum.Counts[statusDown] != 1 || sum.Counts[statusOK] != 1 || sum.Counts[statusNoData] != 1 {
		t.Fatalf("window/counts: %d %v", sum.Window, sum.Counts)
	}
	byName := map[string]summaryItem{}
	for _, it := range sum.Targets {
		byName[it.Name] = it
	}
	calm, fresh := byName["calm"], byName["fresh"]
	if calm.UID != "u1" || calm.Group != "core" || calm.Addr != "192.0.2.1" || calm.Rounds != 45 {
		t.Fatalf("calm identity/rounds: %+v", calm)
	}
	// steady(…, 20) spans 19.8 to 21.6 ms.
	if calm.P50 == nil || *calm.P50 < 20 || *calm.P50 > 21 || calm.P95 == nil || *calm.P95 <= *calm.P50 || *calm.P95 > 21.6 ||
		calm.LossPct == nil || *calm.LossPct != 0 {
		t.Fatalf("calm numbers: p50=%v p95=%v loss=%v", calm.P50, calm.P95, calm.LossPct)
	}
	if calm.Jitter == nil || *calm.Jitter <= 0 {
		t.Fatalf("calm jitter: %v", calm.Jitter)
	}
	if fresh.P50 != nil || fresh.P95 != nil || fresh.Jitter != nil || fresh.LossPct != nil || fresh.Rounds != 0 {
		t.Fatalf("no data must be null, not zero: %+v", fresh)
	}
	if len(calm.Hours) != 24 || calm.Hours[21] == nil || *calm.Hours[21] != 100 {
		t.Fatalf("hours: two hours ago should be 100%%: %v", fmtHours(calm.Hours))
	}
	if calm.Hours[0] != nil || calm.Hours[23] == nil && calm.Hours[22] == nil {
		t.Fatalf("hours: %v", fmtHours(calm.Hours))
	}
	if h := byName["lossier"].Hours; h[23] == nil && h[22] == nil {
		t.Fatalf("lossier hours: %v", fmtHours(h))
	}
}

func fmtHours(h []*float64) string {
	b, _ := json.Marshal(h)
	return string(b)
}

func TestSummaryEndpointWindow(t *testing.T) {
	s, _ := NewStore(t.TempDir(), nil)
	defer s.Close()
	run := NewRunner(ProbeCfg{Packets: 1, TimeoutMs: 50}, s, NewDetector(s))
	h := newMux(&Config{}, s, run, nil)
	get := func(q string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1:8518/api/summary"+q, nil))
		return w
	}
	for q, want := range map[string]int{"": 200, "?window=1h": 200, "?window=24h": 200,
		"?window=25h": 400, "?window=30s": 400, "?window=soon": 400} {
		w := get(q)
		if w.Code != want {
			t.Errorf("%q: %d, want %d", q, w.Code, want)
			continue
		}
		if want == 200 {
			var sum Summary
			if err := json.Unmarshal(w.Body.Bytes(), &sum); err != nil || sum.Targets == nil || sum.Counts == nil {
				t.Errorf("%q: %s", q, w.Body)
			}
		}
	}
	var sum Summary
	json.Unmarshal(get("").Body.Bytes(), &sum)
	if sum.Window != int64(summaryDefault/time.Second) {
		t.Errorf("default window %d", sum.Window)
	}
}

// Group travels through the editor, the list and the file; uid is the server's
// to give and survives export and import, unless the importing host has it.
func TestGroupAndUID(t *testing.T) {
	s, _ := NewStore(t.TempDir(), nil)
	defer s.Close()
	run := NewRunner(ProbeCfg{Packets: 1, TimeoutMs: 50}, s, NewDetector(s))
	h := newMux(&Config{Editable: true}, s, run, nil)
	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://127.0.0.1:8518"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	w := call("POST", "/api/targets", `{"name":"a","type":"tcp","host":"127.0.0.1","port":1,"interval_sec":3600,"group":"  Tokyo   IX ","uid":"00000000000000000000000000000000"}`)
	if w.Code != 200 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var made TargetCfg
	json.Unmarshal(w.Body.Bytes(), &made)
	if made.Group != "Tokyo IX" {
		t.Errorf("group not normalized: %q", made.Group)
	}
	if !validUID(made.UID) || made.UID == strings.Repeat("0", 32) {
		t.Errorf("uid must come from the server: %q", made.UID)
	}
	if w := call("POST", "/api/targets", `{"name":"b","host":"127.0.0.1","group":"`+strings.Repeat("g", 65)+`"}`); w.Code != 400 {
		t.Errorf("65-character group: %d", w.Code)
	}

	// Changing only the group keeps the probe running and shows the new group.
	before := run.live[made.ID].stop
	if w := call("PUT", "/api/targets/"+itoa64(made.ID), `{"name":"a","type":"tcp","host":"127.0.0.1","port":1,"interval_sec":3600,"group":"Osaka"}`); w.Code != 200 {
		t.Fatalf("update: %d %s", w.Code, w.Body)
	}
	if run.live[made.ID].stop != before {
		t.Error("a group change restarted the probe")
	}
	var list []targetItem
	json.Unmarshal(call("GET", "/api/targets", "").Body.Bytes(), &list)
	if len(list) != 1 || list[0].Group != "Osaka" || list[0].UID != made.UID {
		t.Fatalf("list: %+v", list)
	}

	// A deleted target re-added under its name comes back as the same target
	// (same uid) with the group it is given now.
	if w := call("DELETE", "/api/targets/"+itoa64(made.ID), ""); w.Code != 200 {
		t.Fatalf("delete: %d", w.Code)
	}
	w = call("POST", "/api/targets", `{"name":"a","type":"tcp","host":"127.0.0.1","port":1,"interval_sec":3600,"group":"Kobe"}`)
	var back TargetCfg
	json.Unmarshal(w.Body.Bytes(), &back)
	if w.Code != 200 || back.UID != made.UID || back.ID != made.ID {
		t.Fatalf("re-added: %d %+v, want uid %s", w.Code, back, made.UID)
	}
	if got, _ := s.ActiveTargets(); len(got) != 1 || got[0].Group != "Kobe" {
		t.Fatalf("re-added group: %+v", got)
	}
	if w := call("PUT", "/api/targets/"+itoa64(made.ID), `{"name":"a","type":"tcp","host":"127.0.0.1","port":1,"interval_sec":3600,"group":"Osaka"}`); w.Code != 200 {
		t.Fatalf("update back: %d", w.Code)
	}

	// Export carries both; importing the file into another host keeps the uid.
	exp := call("GET", "/api/targets/export", "").Body.String()
	if !strings.Contains(exp, `"group": "Osaka"`) && !strings.Contains(exp, `"group":"Osaka"`) || !strings.Contains(exp, made.UID) {
		t.Fatalf("export lacks group or uid: %s", exp)
	}
	s2, _ := NewStore(t.TempDir(), nil)
	defer s2.Close()
	run2 := NewRunner(ProbeCfg{Packets: 1, TimeoutMs: 50}, s2, NewDetector(s2))
	h2 := newMux(&Config{Editable: true}, s2, run2, nil)
	req := httptest.NewRequest("POST", "http://127.0.0.1:8518/api/targets/import", strings.NewReader(exp))
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	h2.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("import: %d %s", w.Code, w.Body)
	}
	got, _ := s2.ActiveTargets()
	if len(got) != 1 || got[0].UID != made.UID || got[0].Group != "Osaka" {
		t.Fatalf("imported: %+v", got)
	}

	// The same uid under another name on a host that has it: a fresh one is given.
	clash := strings.Replace(exp, `"name": "a"`, `"name": "a2"`, 1)
	clash = strings.Replace(clash, `"name":"a"`, `"name":"a2"`, 1)
	w = call("POST", "/api/targets/import", clash)
	if w.Code != 200 {
		t.Fatalf("clash import: %d %s", w.Code, w.Body)
	}
	all, _ := s.ActiveTargets()
	if len(all) != 2 || all[1].Name != "a2" || all[1].UID == made.UID || !validUID(all[1].UID) {
		t.Fatalf("clashing uid not replaced: %+v", all)
	}

	// A malformed uid makes the row invalid rather than silently dropped.
	bad := `{"format":"netping-targets","version":1,"targets":[{"name":"c","type":"ping","host":"127.0.0.1","uid":"xyz"}]}`
	var p importPlan
	json.Unmarshal(call("POST", "/api/targets/import?dry_run=1", bad).Body.Bytes(), &p)
	if len(p.Invalid) != 1 || !strings.Contains(p.Invalid[0].Error, "uid") {
		t.Fatalf("bad uid: %+v", p)
	}
	_ = http.StatusOK
}
