package main

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestFollowerReportingAndSites(t *testing.T) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	h := newClusterHarness(t)
	a, err := h.leader.CreateTarget(tcpTarget("alpha"))
	must(err)

	f, err := h.join(t, "tokyo", h.code(t, ""))
	must(err)
	c := newFollower(f)
	fs := newTestStore(t)
	frun := NewRunner(ProbeCfg{IntervalSec: 60, Packets: 1, TimeoutMs: 50}, fs, NewDetector(fs))
	defer frun.apply(nil)

	// Sync target so follower has the same UID locally.
	c.syncOnce(fs, frun)
	localOnly, err := fs.CreateTarget(tcpTarget("local-edge"))
	must(err)
	must(frun.Reload())

	// Append rounds on both leader and follower.
	now := time.Now().Unix()
	must(h.leader.Append(a.Name, Round{T: now - 40, S: 4, R: 4, MS: []float64{10, 11, 12, 13}}))
	must(h.leader.Flush())
	must(fs.Append(a.Name, Round{T: now - 30, S: 4, R: 3, MS: []float64{20, 21, 22}}))
	must(fs.Append(localOnly.Name, Round{T: now - 20, S: 4, R: 4, MS: []float64{5, 6, 7, 8}}))
	must(fs.Flush())

	// First push sends 2 rounds; immediate second push sends 0 (cursor persisted).
	n, err := c.reportOnce(fs)
	must(err)
	if n < 2 {
		t.Fatalf("expected 2 reported rounds, got %d", n)
	}
	n, err = c.reportOnce(fs)
	must(err)
	if n != 0 {
		t.Fatalf("expected 0 rounds on duplicate push, got %d", n)
	}

	// Build leader web mux to verify HTTP endpoints.
	mux := h.srv.Config.Handler

	// 1. GET /api/sites returns local host + tokyo (online).
	req := httptest.NewRequest("GET", "http://127.0.0.1:8518/api/sites", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("sites status %d: %s", rec.Code, rec.Body.String())
	}
	var sites []siteInfo
	must(json.Unmarshal(rec.Body.Bytes(), &sites))
	if len(sites) != 2 || !sites[0].Self || sites[1].Name != "tokyo" || sites[1].Status != "online" || sites[1].TargetCount != 2 {
		t.Fatalf("unexpected sites: %+v", sites)
	}
	nodeID := strconv.FormatInt(sites[1].ID, 10)

	// 2. GET /api/summary?node=<id> returns follower's targets including local-edge.
	req = httptest.NewRequest("GET", "http://127.0.0.1:8518/api/summary?window=1h&node="+nodeID, nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("node summary status %d: %s", rec.Code, rec.Body.String())
	}
	var sum Summary
	must(json.Unmarshal(rec.Body.Bytes(), &sum))
	if len(sum.Targets) != 2 {
		t.Fatalf("expected 2 targets in follower summary, got %+v", sum.Targets)
	}
	seenIDs := map[int64]bool{}
	for _, it := range sum.Targets {
		if it.ID == 0 || seenIDs[it.ID] {
			t.Fatalf("follower summary target must have a unique non-zero ID, got %+v", sum.Targets)
		}
		seenIDs[it.ID] = true
		if it.IntervalSec != 3600 {
			t.Fatalf("follower summary must carry the follower interval, got %+v", it)
		}
	}

	// 3. GET /api/series?target=alpha&node=<id> returns follower round.
	req = httptest.NewRequest("GET", "http://127.0.0.1:8518/api/series?target=alpha&minutes=60&node="+nodeID, nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("node series status %d: %s", rec.Code, rec.Body.String())
	}
	var ser Series
	must(json.Unmarshal(rec.Body.Bytes(), &ser))
	if ser.Tier != "raw" || len(ser.Rounds) < 1 || ser.Rounds[0].R != 3 {
		t.Fatalf("unexpected follower series: %+v", ser)
	}

	// 4. GET /api/series/peers?uid=<alpha.UID>&node=0 returns tokyo.
	req = httptest.NewRequest("GET", "http://127.0.0.1:8518/api/series/peers?uid="+a.UID+"&node=0&minutes=60", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("peers status %d: %s", rec.Code, rec.Body.String())
	}
	var peers peerSeriesResp
	must(json.Unmarshal(rec.Body.Bytes(), &peers))
	if len(peers.Peers) != 1 || peers.Peers[0].Name != "tokyo" || !peers.Peers[0].HasTarget || len(peers.Peers[0].Series.Rounds) < 1 {
		t.Fatalf("unexpected peers response: %+v", peers)
	}

	// 5. Standalone GET /api/sites still returns self (1 item).
	alone := newTestStore(t)
	arun := NewRunner(ProbeCfg{IntervalSec: 60, Packets: 1, TimeoutMs: 50}, alone, NewDetector(alone))
	defer arun.apply(nil)
	amux := newMux(&Config{}, alone, arun, nil)
	req = httptest.NewRequest("GET", "http://127.0.0.1:8518/api/sites", nil)
	rec = httptest.NewRecorder()
	amux.ServeHTTP(rec, req)
	var asites []siteInfo
	must(json.Unmarshal(rec.Body.Bytes(), &asites))
	if len(asites) != 1 || !asites[0].Self {
		t.Fatalf("unexpected standalone sites: %+v", asites)
	}

	// 6. Revoking a node deletes its reported data.
	must(h.leader.revokeNode(sites[1].ID))
	var cnt int
	must(h.leader.db.QueryRow(`SELECT COUNT(*) FROM node_rounds WHERE node_id = ?`, sites[1].ID).Scan(&cnt))
	if cnt != 0 {
		t.Fatalf("expected 0 node_rounds after revoke, got %d", cnt)
	}
}

// The leader's report ack carries accepted/dropped counts; a dropped round
// must be visible in the follower log, never silent.
func TestReportOnceLogsLeaderDropped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"accepted":1,"dropped":3}`))
	}))
	defer srv.Close()
	store := newTestStore(t)
	tgt, err := store.CreateTarget(tcpTarget("alpha"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.EnsureTarget(tgt); err != nil {
		t.Fatal(err)
	}
	if err := store.Append(tgt.Name, Round{T: time.Now().Unix() - 10, S: 4, R: 4, MS: []float64{1, 2, 3, 4}}); err != nil {
		t.Fatal(err)
	}
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	c := newFollower(clusterFile{Leader: srv.URL, Token: "tok"})
	if _, err := c.reportOnce(store); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "leader dropped 3 of 1 rounds (accepted 1)") {
		t.Fatalf("expected dropped-count log line, got %q", buf.String())
	}
}
