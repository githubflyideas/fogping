package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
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

func TestReportOnceRefusesOKFalseAck(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":false,"accepted":0,"dropped":0}`))
	}))
	defer srv.Close()

	s := newTestStore(t)
	tgt, err := s.CreateTarget(tcpTarget("alpha"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureTarget(tgt); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(tgt.Name, Round{T: time.Now().Unix() - 10, S: 4, R: 4, MS: []float64{1, 2, 3, 4}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}

	c := newFollower(clusterFile{Leader: srv.URL, Token: "tok"})
	if _, err := c.reportOnce(s); err == nil {
		t.Fatal("expected error when leader answers ok:false")
	}

	// The round must remain unreported so it will be retried.
	var unreported int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM rounds WHERE reported = 0`).Scan(&unreported); err != nil {
		t.Fatal(err)
	}
	if unreported != 1 {
		t.Fatalf("expected 1 unreported round, got %d", unreported)
	}
}

func TestApplyReportRejectsRevokedNodeInsideTx(t *testing.T) {
	s := newTestStore(t)
	now := time.Now()
	nodeID, err := s.addNode("edge-1", sha256Hex("secret-tok"), now, 10)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.revokeNode(nodeID); err != nil {
		t.Fatal(err)
	}

	p := reportPayload{
		Protocol: clusterProtocol,
		Targets: []reportTarget{{
			UID: "uid-1", Name: "alpha", Type: "tcp", Host: "1.1.1.1", Port: 443, IntervalSec: 60, Origin: "local",
		}},
		Rounds: []reportRound{{
			UID: "uid-1", T: now.Unix() - 5, S: 4, R: 4, MS: sampleList{5, 6, 7, 8},
		}},
	}
	if _, _, err := s.applyReport(nodeID, p, now); !errors.Is(err, errNodeRevoked) {
		t.Fatalf("expected errNodeRevoked, got %v", err)
	}

	var nr, nt int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM node_rounds WHERE node_id = ?`, nodeID).Scan(&nr)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM node_targets WHERE node_id = ?`, nodeID).Scan(&nt)
	if nr != 0 || nt != 0 {
		t.Fatalf("revoked node wrote zombie rows: node_rounds=%d node_targets=%d", nr, nt)
	}
}

func TestClusterTokenThrottleBlocksLockedIPBeforeValidToken(t *testing.T) {
	s := newTestStore(t)
	cfg := Config{DataDir: t.TempDir()}
	cfg.setCluster(newLeader())
	mux := newMux(&cfg, s, NewRunner(ProbeCfg{IntervalSec: 60, Packets: 1, TimeoutMs: 50}, s, NewDetector(s)), nil)

	validTok := "valid-node-token-123456"
	if _, err := s.addNode("edge-1", sha256Hex(validTok), time.Now(), 10); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"config", http.MethodGet, "/api/cluster/config", ""},
		{"report", http.MethodPost, "/api/cluster/report", `{"protocol":1,"targets":[],"rounds":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ip := "198.51.100.77:12345"
			// Trigger lockout with bad tokens (5 free fails + 1 lock fail = 6 bad attempts).
			for i := 0; i < loginFreeFails+1; i++ {
				req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
				req.RemoteAddr = ip
				req.Header.Set("Authorization", "Bearer bad-token")
				if tc.body != "" {
					req.Header.Set("Content-Type", "application/json")
				}
				w := httptest.NewRecorder()
				mux.ServeHTTP(w, req)
				if w.Code != http.StatusUnauthorized {
					t.Fatalf("attempt %d: want 401, got %d", i+1, w.Code)
				}
			}
			// A VALID token from the same locked IP is never locked out (shared NAT).
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.RemoteAddr = ip
			req.Header.Set("Authorization", "Bearer "+validTok)
			if tc.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("locked IP with valid token: want 200, got %d (%s)", w.Code, w.Body.String())
			}
		})
	}
}

func TestReportRejectsNullRTTSample(t *testing.T) {
	s := newTestStore(t)
	cfg := Config{DataDir: t.TempDir()}
	cfg.setCluster(newLeader())
	mux := newMux(&cfg, s, NewRunner(ProbeCfg{IntervalSec: 60, Packets: 1, TimeoutMs: 50}, s, NewDetector(s)), nil)

	tok := "node-tok-null-sample"
	if _, err := s.addNode("edge-null", sha256Hex(tok), time.Now(), 10); err != nil {
		t.Fatal(err)
	}

	body := `{"protocol":1,"targets":[{"uid":"u1","name":"a","type":"tcp","host":"1.1.1.1","port":443,"interval_sec":60}],"rounds":[{"uid":"u1","t":1700000000,"s":1,"r":1,"ms":[null]}]}`
	req := httptest.NewRequest(http.MethodPost, "/api/cluster/report", bytes.NewBufferString(body))
	req.RemoteAddr = "203.0.113.10:9000"
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for null RTT sample, got %d (%s)", w.Code, w.Body.String())
	}
}

func TestSeriesPeersOmitsSeriesWhenNoTarget(t *testing.T) {
	s := newTestStore(t)
	cfg := Config{DataDir: t.TempDir()}
	cfg.setCluster(newLeader())
	mux := newMux(&cfg, s, NewRunner(ProbeCfg{IntervalSec: 60, Packets: 1, TimeoutMs: 50}, s, NewDetector(s)), nil)

	tgt, err := s.CreateTarget(tcpTarget("alpha"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.addNode("peer-without-target", sha256Hex("tok-peer"), time.Now(), 10); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8518/api/series/peers?uid="+tgt.UID+"&from=1700000000&to=1700003600", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d (%s)", w.Code, w.Body.String())
	}
	var raw struct {
		Peers []map[string]any `json:"peers"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if len(raw.Peers) != 1 {
		t.Fatalf("expected 1 peer, got %d", len(raw.Peers))
	}
	if _, hasSeries := raw.Peers[0]["series"]; hasSeries {
		t.Fatalf("expected series omitted when has_target=false, got %v", raw.Peers[0]["series"])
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

// DNS rebinding: a page on an attacker's domain that resolves to 127.0.0.1
// sends Origin and Host both set to that domain, so sameOrigin passes. Without
// a login, writes must then still be refused unless the Host is an IP literal
// or localhost; with a login the session cookie never reaches such a domain.
func TestWritesWithoutLoginRefuseDomainHosts(t *testing.T) {
	s, _ := NewStore(t.TempDir(), nil)
	defer s.Close()
	run := NewRunner(ProbeCfg{Packets: 1, TimeoutMs: 50}, s, NewDetector(s))
	h := newMux(&Config{Editable: true, Listen: "127.0.0.1:8518"}, s, run, nil)
	body := `{"name":"x","type":"tcp","host":"127.0.0.1","port":1,"interval_sec":3600}`
	for _, tc := range []struct {
		host string
		want int
	}{
		{"evil.example:8518", http.StatusForbidden},
		{"fogping.lan", http.StatusForbidden},
		{"localhost:8518", http.StatusOK},
		{"127.0.0.1:8518", http.StatusOK},
		{"[::1]:8518", http.StatusOK},
		{"192.168.1.20:8518", http.StatusOK},
	} {
		req := httptest.NewRequest("POST", "/api/targets", strings.NewReader(strings.Replace(body, `"x"`, `"`+strings.NewReplacer(":", "", "[", "", "]", "", ".", "").Replace(tc.host)+`"`, 1)))
		req.Host = tc.host
		req.Header.Set("Origin", "http://"+tc.host)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("Host %s: got %d, want %d (%s)", tc.host, w.Code, tc.want, w.Body)
		}
	}
	for _, hp := range []string{"", "localhost", "LOCALHOST:1", "10.0.0.1", "[fe80::1]:80"} {
		if !literalHost(hp) {
			t.Errorf("literalHost(%q) = false", hp)
		}
	}
	for _, hp := range []string{"evil.example", "localhost.evil.example:80", "127.0.0.1.nip.io", "1.2.3.4.evil"} {
		if literalHost(hp) {
			t.Errorf("literalHost(%q) = true", hp)
		}
	}
}
