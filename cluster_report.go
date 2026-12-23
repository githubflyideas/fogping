package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"mime"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Follower reporting and multi-site read endpoints.
//
// A follower pushes its unreported rounds (rounds.reported = 0) every 20s,
// together with a complete snapshot of its targets (stopped ones marked inactive). The snapshot
// doubles as a heartbeat and propagates target deletions. The leader stores
// follower data in node_targets / node_rounds and serves it through
// /api/sites, /api/summary?node=, /api/series?node= and /api/series/peers.

const (
	reportEvery      = 20 * time.Second
	reportBatchMax   = 200
	reportCatchupMax = 6 * time.Hour
	reportBodyMax    = 2 << 20 // 2 MiB
	reportTargetsMax = 2000
	reportSamplesMax = 4096
	reportFutureSkew = 300 // seconds of follower clock skew tolerated
	reportOldestAge  = 7 * 24 * 3600

	nodeOnlineSec  = 60
	nodeDelayedSec = 300
)

type reportTarget struct {
	UID         string `json:"uid"`
	Name        string `json:"name"`
	Type        string `json:"type"`
	Host        string `json:"host"`
	Port        int    `json:"port"`
	IntervalSec int    `json:"interval_sec"`
	Pace        string `json:"pace"`
	Group       string `json:"group,omitempty"`
	Origin      string `json:"origin"`
	// Active is false for a target stopped on the follower: it stays in the
	// snapshot so the leader keeps its history. Absent means deleted.
	// Pointers distinguish old followers (no field, treat as active).
	Active *bool `json:"active,omitempty"`
}

var errNodeRevoked = errors.New("node has been revoked")

// sampleList is a JSON array of RTT samples that refuses null entries
// (plain []float64 silently decodes JSON null as 0.0 ms).
type sampleList []float64

func (s *sampleList) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		*s = nil
		return nil
	}
	var raw []*float64
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	out := make([]float64, len(raw))
	for i, v := range raw {
		if v == nil {
			return fmt.Errorf("sample %d is null", i)
		}
		out[i] = *v
	}
	*s = out
	return nil
}

type reportRound struct {
	UID string      `json:"uid"`
	T   int64       `json:"t"`
	S   int         `json:"s"`
	R   int         `json:"r"`
	MS  sampleList  `json:"ms,omitempty"`
	B   bool        `json:"b,omitempty"`
	Z   float64     `json:"z,omitempty"`
	E   string      `json:"e,omitempty"`
	C   int64       `json:"c,omitempty"`
	Ph  *HTTPPhases `json:"ph,omitempty"`
}

type reportPayload struct {
	Protocol        int            `json:"protocol"`
	Targets         []reportTarget `json:"targets"`
	TargetsComplete bool           `json:"targets_complete,omitempty"`
	Rounds          []reportRound  `json:"rounds"`
	// Dropped counts rounds the follower gave up on (older than the catch-up
	// window) since its last successful report, so the loss is visible on
	// both ends instead of silent.
	Dropped int64 `json:"dropped,omitempty"`
}

type reportKey struct {
	targetID, t       int64
	sent, recv, burst int
	samples           []byte
	z                 float64
	errText           string
}

type siteInfo struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	Self            bool   `json:"self"`
	Role            string `json:"role"`
	Status          string `json:"status"` // online, delayed, offline
	Version         string `json:"version"`
	Addr            string `json:"addr,omitempty"`
	LastSeen        int64  `json:"last_seen"`
	LastReportAt    int64  `json:"last_report_at"`
	AppliedRevision int64  `json:"applied_revision,omitempty"`
	TargetCount     int    `json:"target_count"`
}

type peerSeries struct {
	ID           int64   `json:"id"`
	Name         string  `json:"name"`
	Self         bool    `json:"self"`
	Status       string  `json:"status"`
	LastReportAt int64   `json:"last_report_at"`
	HasTarget    bool    `json:"has_target"`
	Series       *Series `json:"series,omitempty"`
}

type peerSeriesResp struct {
	UID   string       `json:"uid"`
	From  int64        `json:"from"`
	To    int64        `json:"to"`
	Peers []peerSeries `json:"peers"`
}

func nodeStatus(lastReport, now int64) string {
	if lastReport <= 0 {
		return "offline"
	}
	age := now - lastReport
	if age <= nodeOnlineSec {
		return "online"
	}
	if age <= nodeDelayedSec {
		return "delayed"
	}
	return "offline"
}

func (c *Cluster) reportLoop(store *Store, stop <-chan struct{}) {
	ctx := doneContext(stop)
	t := time.NewTicker(reportEvery)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			// Drain a backlog without waiting for the next tick: a full
			// batch means more is queued behind it.
			for ctx.Err() == nil { // checked per batch: a node that left sends nothing more
				n, err := c.reportOnceContext(ctx, store)
				if err != nil {
					log.Printf("cluster: report: %v", err)
					break
				}
				if n < reportBatchMax {
					break
				}
			}
		}
	}
}

func (c *Cluster) reportOnce(store *Store) (int, error) {
	return c.reportOnceContext(context.Background(), store)
}

func (c *Cluster) reportOnceContext(ctx context.Context, store *Store) (int, error) {
	if c.left() {
		return 0, nil
	}
	now := time.Now().Unix()
	floor := now - int64(reportCatchupMax/time.Second)
	payload, keys, err := store.collectReportBatch(floor, reportBatchMax)
	if err != nil {
		return 0, err
	}
	// Always send, even with no rounds: the target snapshot is the heartbeat
	// that keeps an idle follower "online" and propagates deletions.
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.file.Leader+"/api/cluster/report", bytes.NewReader(raw))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+c.file.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(hdrVersion, version)
	resp, err := c.client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("leader %s unreachable: %w", c.file.Leader, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return 0, fmt.Errorf("leader answered with a redirect (%d)", resp.StatusCode)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return 0, errors.New("leader no longer accepts this node (revoked?)")
	}
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("leader: %s", apiErrorText(resp.StatusCode, body))
	}
	accepted, dropped, ok := parseReportAck(body, len(payload.Rounds))
	if !ok {
		// The leader counts every round it was sent, kept or dropped; an
		// answer that does not is not its acknowledgement.
		// Keep the rounds and send them again.
		return 0, errors.New("the leader's answer to the report was not understood; the rounds will be sent again")
	}
	if dropped > 0 {
		log.Printf("cluster: report: leader dropped %d of %d rounds (accepted %d)", dropped, len(payload.Rounds), accepted)
	}
	if err := store.markReported(keys); err != nil {
		// The leader has the data; re-sending is idempotent (REPLACE), so a
		// failed mark only costs a duplicate batch, never a loss.
		log.Printf("cluster: mark reported: %v", err)
		// Returned, not swallowed: a full batch that "succeeded" would be sent
		// again at once by the drain loop, over and over, until the mark works.
		return 0, fmt.Errorf("mark reported: %w", err)
	}
	if payload.Dropped > 0 {
		store.clearReportDropped()
	}
	return len(payload.Rounds), nil
}

// parseReportAck validates the leader's report acknowledgement: each
// count is bounded by the rounds sent before they are added, so no
// pair of counts can wrap or otherwise add up to the sent total
// without each being a real count of those rounds.
func parseReportAck(body []byte, sent int) (accepted, dropped int, ok bool) {
	var ack struct {
		OK       bool `json:"ok"`
		Accepted *int `json:"accepted"`
		Dropped  int  `json:"dropped"`
	}
	if err := json.Unmarshal(body, &ack); err != nil || !ack.OK || ack.Accepted == nil {
		return 0, 0, false
	}
	if *ack.Accepted < 0 || *ack.Accepted > sent || ack.Dropped < 0 || ack.Dropped > sent {
		return 0, 0, false
	}
	if *ack.Accepted+ack.Dropped != sent {
		return 0, 0, false
	}
	return *ack.Accepted, ack.Dropped, true
}

const reportDroppedKey = "cluster_report_dropped"

// collectReportBatch builds one report: the complete active-target snapshot
// plus up to limit unreported rounds at or after floor. Rounds are tracked by
// the reported flag, not a timestamp cursor, so same-second batches and
// late-flushed rounds (t behind already-reported ones) are never skipped.
// Unreported rounds older than floor are given up on: counted, logged, and
// reported to the leader in the payload instead of dropped silently.
func (s *Store) collectReportBatch(floor int64, limit int) (reportPayload, []reportKey, error) {
	out := reportPayload{Protocol: clusterProtocol, Targets: []reportTarget{}, TargetsComplete: true, Rounds: []reportRound{}}
	// A paused target still sends rounds collected before the pause.
	// Its snapshot entry remains inactive so the history stays hidden.
	if _, err := s.db.Exec(`UPDATE rounds SET reported = 1 WHERE reported = 0
		AND target_id IN (SELECT id FROM targets WHERE (active = 0 AND stopped = 0) OR uid = '')`); err != nil {
		return out, nil, err
	}
	res, err := s.db.Exec(`UPDATE rounds SET reported = 1 WHERE reported = 0 AND t < ?`, floor)
	if err != nil {
		return out, nil, err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		log.Printf("cluster: report: dropping %d rounds older than the %v catch-up window (leader unreachable too long?)", n, reportCatchupMax)
		s.addReportDropped(n)
	}
	out.Dropped = s.getReportDropped()

	tx, err := s.ro.Begin()
	if err != nil {
		return out, nil, err
	}
	defer tx.Rollback()

	held := map[string]bool{} // set aside by a sync conflict, still the leader's (saveHeld)
	var heldJSON string
	if err := tx.QueryRow(`SELECT v FROM settings WHERE k = ?`, syncHeldKey).Scan(&heldJSON); err == nil {
		var uids []string
		if json.Unmarshal([]byte(heldJSON), &uids) == nil {
			for _, u := range uids {
				held[u] = true
			}
		}
	}
	trows, err := tx.Query(`
		SELECT uid, name, type, host, port, interval_sec, pace, grp, origin, active, stopped
		  FROM targets WHERE (active = 1 OR stopped = 1 OR origin = 'synced') AND uid != '' ORDER BY id`)
	if err != nil {
		return out, nil, err
	}
	for trows.Next() {
		var rt reportTarget
		var act, stopped bool
		if err := trows.Scan(&rt.UID, &rt.Name, &rt.Type, &rt.Host, &rt.Port, &rt.IntervalSec, &rt.Pace, &rt.Group, &rt.Origin, &act, &stopped); err != nil {
			trows.Close()
			return out, nil, err
		}
		if !act && !stopped && !held[rt.UID] {
			continue // deleted here
		}
		rt.Active = &act
		out.Targets = append(out.Targets, rt)
	}
	if err := trows.Err(); err != nil {
		trows.Close()
		return out, nil, err
	}
	trows.Close()

	rows, err := tx.Query(`
		SELECT r.target_id, t.uid, r.t, r.sent, r.recv, r.samples, r.burst, r.z, r.err, r.cert, r.phases
		  FROM rounds r
		  JOIN targets t ON t.id = r.target_id
		 WHERE r.reported = 0 AND r.t >= ? AND (t.active = 1 OR t.stopped = 1) AND t.uid != ''
		 ORDER BY r.t ASC, r.target_id ASC
		 LIMIT ?`, floor, limit)
	if err != nil {
		return out, nil, err
	}
	defer rows.Close()
	var keys []reportKey
	for rows.Next() {
		var rr reportRound
		var blob []byte
		var b int
		var phases string
		var key reportKey
		if err := rows.Scan(&key.targetID, &rr.UID, &rr.T, &rr.S, &rr.R, &blob, &b, &rr.Z, &rr.E, &rr.C, &phases); err != nil {
			return out, nil, err
		}
		key.t = rr.T
		key.sent, key.recv, key.burst = rr.S, rr.R, b
		key.samples, key.z, key.errText = blob, rr.Z, rr.E
		rr.MS = unpackSamples(blob)
		rr.B = b != 0
		rr.Ph = decodePhases(phases)
		out.Rounds = append(out.Rounds, rr)
		keys = append(keys, key)
	}
	return out, keys, rows.Err()
}

func (s *Store) markReported(keys []reportKey) error {
	if len(keys) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// A same-second replacement can commit while the request is in flight.
	// Match the exact stored measurement, including nullable sample bytes.
	stmt, err := tx.Prepare(`UPDATE rounds SET reported = 1
		WHERE target_id = ? AND t = ? AND sent = ? AND recv = ?
		  AND samples IS ? AND burst = ? AND z = ? AND err = ?`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, k := range keys {
		if _, err := stmt.Exec(k.targetID, k.t, k.sent, k.recv, k.samples, k.burst, k.z, k.errText); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) addReportDropped(n int64) {
	if _, err := s.db.Exec(`INSERT INTO settings(k, v) VALUES(?, ?)
		ON CONFLICT(k) DO UPDATE SET v = CAST(v AS INTEGER) + excluded.v`,
		reportDroppedKey, strconv.FormatInt(n, 10)); err != nil {
		log.Printf("cluster: save dropped count: %v", err)
	}
}

func (s *Store) getReportDropped() int64 {
	var v string
	if err := s.db.QueryRow(`SELECT v FROM settings WHERE k = ?`, reportDroppedKey).Scan(&v); err != nil {
		return 0
	}
	n, _ := strconv.ParseInt(v, 10, 64)
	return n
}

func (s *Store) clearReportDropped() {
	s.db.Exec(`DELETE FROM settings WHERE k = ?`, reportDroppedKey)
}

// validateReport rejects structurally impossible reports whole, so a broken
// or hostile follower cannot fill the leader's disk. Per-round clock problems
// (future/ancient timestamps, unknown uid) are handled in applyReport by
// dropping just that round, so one skewed round cannot poison every batch.
func validateReport(p reportPayload) error {
	if len(p.Targets) > reportTargetsMax {
		return fmt.Errorf("too many targets: %d (max %d)", len(p.Targets), reportTargetsMax)
	}
	if len(p.Rounds) > reportBatchMax {
		return fmt.Errorf("too many rounds: %d (max %d)", len(p.Rounds), reportBatchMax)
	}
	if p.Dropped < 0 || p.Dropped > 1_000_000_000 {
		return fmt.Errorf("dropped out of range: %d", p.Dropped)
	}
	seen := map[string]bool{}
	for _, rt := range p.Targets {
		switch {
		case rt.UID == "" || len(rt.UID) > 128:
			return errors.New("target uid empty or too long")
		case seen[rt.UID]:
			return fmt.Errorf("duplicate target uid %q", rt.UID)
		case rt.Name == "" || len(rt.Name) > 255:
			return errors.New("target name empty or too long")
		case len(rt.Type) > 32 || len(rt.Host) > 255 || len(rt.Pace) > 32 || len(rt.Group) > 128:
			return errors.New("target field too long")
		case rt.Port < 0 || rt.Port > 65535:
			return fmt.Errorf("target port out of range: %d", rt.Port)
		case rt.IntervalSec < 0 || rt.IntervalSec > 86400:
			return fmt.Errorf("target interval out of range: %d", rt.IntervalSec)
		case rt.Origin != "" && rt.Origin != originLocal && rt.Origin != originSynced:
			return fmt.Errorf("unknown target origin %q", rt.Origin)
		}
		seen[rt.UID] = true
	}
	for _, rr := range p.Rounds {
		switch {
		case rr.UID == "" || len(rr.UID) > 128:
			return errors.New("round uid empty or too long")
		case rr.T <= 0:
			return fmt.Errorf("round timestamp out of range: %d", rr.T)
		case rr.S < 0 || rr.S > 10000 || rr.R < 0 || rr.R > rr.S:
			return fmt.Errorf("round sent/recv out of range: %d/%d", rr.S, rr.R)
		case len(rr.MS) > reportSamplesMax || len(rr.MS) > rr.R:
			return fmt.Errorf("too many samples: %d for %d replies", len(rr.MS), rr.R)
		case len(rr.E) > 512:
			return errors.New("round error text too long")
		case math.IsNaN(rr.Z) || math.IsInf(rr.Z, 0) || math.Abs(rr.Z) > 1e6:
			return fmt.Errorf("round z out of range: %v", rr.Z)
		}
		for _, ms := range rr.MS {
			if math.IsNaN(ms) || math.IsInf(ms, 0) || ms < 0 || ms > 600000 {
				return fmt.Errorf("sample out of range: %v", ms)
			}
		}
	}
	return nil
}

// applyReport stores one validated report. It returns how many rounds were
// accepted and how many were dropped individually (future/ancient timestamp
// or a uid outside the snapshot); the caller logs the drops.
func (s *Store) applyReport(nodeID int64, p reportPayload, now time.Time) (accepted, dropped int, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()

	var revoked int
	if err := tx.QueryRow(`SELECT revoked FROM cluster_nodes WHERE id = ?`, nodeID).Scan(&revoked); err != nil || revoked != 0 {
		return 0, 0, errNodeRevoked
	}

	tStmt, err := tx.Prepare(`
		INSERT INTO node_targets(node_id, uid, name, type, host, port, interval_sec, pace, grp, origin, last_t, active)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(node_id, uid) DO UPDATE SET
		  name = excluded.name,
		  type = excluded.type,
		  host = excluded.host,
		  port = excluded.port,
		  interval_sec = excluded.interval_sec,
		  pace = excluded.pace,
		  grp = excluded.grp,
		  origin = excluded.origin,
		  active = excluded.active,
		  last_t = CASE WHEN excluded.last_t > node_targets.last_t THEN excluded.last_t ELSE node_targets.last_t END`)
	if err != nil {
		return 0, 0, err
	}
	defer tStmt.Close()

	known := map[string]bool{}
	for _, rt := range p.Targets {
		known[rt.UID] = true
		if rt.Origin == "" {
			rt.Origin = originSynced
		}
		act := 1
		if rt.Active != nil && !*rt.Active {
			act = 0
		}
		if _, err := tStmt.Exec(nodeID, rt.UID, rt.Name, rt.Type, rt.Host, rt.Port, rt.IntervalSec, rt.Pace, rt.Group, rt.Origin, int64(0), act); err != nil {
			return 0, 0, err
		}
	}

	rStmt, err := tx.Prepare(`
		INSERT OR REPLACE INTO node_rounds(node_id, target_uid, t, sent, recv, samples, burst, z, err, cert, phases)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return 0, 0, err
	}
	defer rStmt.Close()

	if p.TargetsComplete {
		// The snapshot is the follower's whole set, stopped targets
		// included (active=false): anything it lacks was truly deleted
		// there, so it goes here too, history included.
		if len(p.Targets) == 0 {
			for _, q := range []string{`DELETE FROM node_rounds WHERE node_id = ?`, `DELETE FROM node_rounds_hourly WHERE node_id = ?`} {
				if _, err := tx.Exec(q, nodeID); err != nil {
					return 0, 0, err
				}
			}
			if _, err := tx.Exec(`DELETE FROM node_targets WHERE node_id = ?`, nodeID); err != nil {
				return 0, 0, err
			}
		} else {
			ph := make([]string, len(p.Targets))
			args := make([]any, 0, len(p.Targets)+1)
			args = append(args, nodeID)
			for i, rt := range p.Targets {
				ph[i] = "?"
				args = append(args, rt.UID)
			}
			in := "(" + strings.Join(ph, ",") + ")"
			for _, q := range []string{`DELETE FROM node_rounds WHERE node_id = ? AND target_uid NOT IN `, `DELETE FROM node_rounds_hourly WHERE node_id = ? AND target_uid NOT IN `} {
				if _, err := tx.Exec(q+in, args...); err != nil {
					return 0, 0, err
				}
			}
			if _, err := tx.Exec(`DELETE FROM node_targets WHERE node_id = ? AND uid NOT IN `+in, args...); err != nil {
				return 0, 0, err
			}
		}
	}

	archived, err := tx.Prepare(`SELECT 1 FROM node_rounds_hourly WHERE node_id = ? AND target_uid = ? AND t = ?`)
	if err != nil {
		return 0, 0, err
	}
	defer archived.Close()
	maxByUID := map[string]int64{}
	for _, rr := range p.Rounds {
		if !known[rr.UID] || rr.T > now.Unix()+reportFutureSkew || rr.T < now.Unix()-reportOldestAge {
			dropped++
			continue
		}
		// An hour already rolled up is closed: one late round would otherwise
		// stand in for the whole hour on reads and replace its bucket at the
		// next roll-up.
		var one int
		switch err := archived.QueryRow(nodeID, rr.UID, rr.T/bucketSec*bucketSec).Scan(&one); {
		case err == nil:
			dropped++
			continue
		case !errors.Is(err, sql.ErrNoRows):
			return 0, 0, err
		}
		b := 0
		if rr.B {
			b = 1
		}
		if _, err := rStmt.Exec(nodeID, rr.UID, rr.T, rr.S, rr.R, packSamples(rr.MS), b, rr.Z, rr.E, rr.C, encodePhases(rr.Ph)); err != nil {
			return 0, 0, err
		}
		if rr.T > maxByUID[rr.UID] {
			maxByUID[rr.UID] = rr.T
		}
		accepted++
	}

	for uid, ts := range maxByUID {
		if _, err := tx.Exec(`UPDATE node_targets SET last_t = CASE WHEN ? > last_t THEN ? ELSE last_t END WHERE node_id = ? AND uid = ?`, ts, ts, nodeID, uid); err != nil {
			return 0, 0, err
		}
	}
	unix := now.Unix()
	if _, err := tx.Exec(`UPDATE cluster_nodes SET last_report_at = ?, last_seen = ? WHERE id = ?`, unix, unix, nodeID); err != nil {
		return 0, 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	return accepted, dropped, nil
}

func (s *Store) deleteNodeData(nodeID int64) {
	for _, q := range []string{`DELETE FROM node_rounds WHERE node_id = ?`, `DELETE FROM node_rounds_hourly WHERE node_id = ?`, `DELETE FROM node_targets WHERE node_id = ?`} {
		if _, err := s.db.Exec(q, nodeID); err != nil {
			log.Printf("cluster: deleting data of node %d: %v", nodeID, err)
		}
	}
}

// retainNodeRounds rolls followers' raw rounds older than cut into hourly
// buckets and deletes them, in one transaction. cut is rounded down to the
// hour, so an hour is only ever rolled up once, from all its rounds.
func (s *Store) retainNodeRounds(cut int64) {
	cut = cut / bucketSec * bucketSec
	n, err := s.rollupNodeRounds(cut)
	if err != nil {
		log.Printf("retention: follower rounds: %v", err)
		return // nothing changed; the next run tries again
	}
	if n > 0 {
		log.Printf("retention: rolled up and dropped %d follower rounds older than cutoff", n)
	}
}

func localSiteName() string {
	h, err := os.Hostname()
	if err != nil || strings.TrimSpace(h) == "" {
		return "local"
	}
	return strings.TrimSpace(h)
}

func (s *Store) listSites(role string, localCount int, now time.Time) ([]siteInfo, error) {
	unix := now.Unix()
	rLabel := role
	if rLabel == "" {
		rLabel = "standalone"
	}
	out := []siteInfo{{
		ID:           0,
		Name:         localSiteName(),
		Self:         true,
		Role:         rLabel,
		Status:       "online",
		Version:      version,
		LastSeen:     unix,
		LastReportAt: unix,
		TargetCount:  localCount,
	}}
	if role != roleLeader {
		return out, nil
	}
	rows, err := s.db.Query(`
		SELECT n.id, n.name, n.version, n.addr, n.last_seen, n.last_report_at, n.applied_revision,
		       (SELECT COUNT(*) FROM node_targets nt WHERE nt.node_id = n.id AND nt.active = 1)
		  FROM cluster_nodes n
		 WHERE n.revoked = 0
		 ORDER BY n.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var si siteInfo
		if err := rows.Scan(&si.ID, &si.Name, &si.Version, &si.Addr, &si.LastSeen, &si.LastReportAt, &si.AppliedRevision, &si.TargetCount); err != nil {
			return nil, err
		}
		si.Role = roleFollower
		si.Status = nodeStatus(si.LastReportAt, unix)
		out = append(out, si)
	}
	return out, rows.Err()
}

// nodeTargets, like nodeTargetUID and the count in listSites, covers the targets
// a follower runs: stopped ones keep their rows (and history) but are not shown,
// as on the follower itself.
func (s *Store) nodeTargets(nodeID int64) ([]TargetCfg, error) {
	rows, err := s.db.Query(`
		SELECT uid, name, type, host, port, interval_sec, pace, grp, origin
		  FROM node_targets
		 WHERE node_id = ? AND active = 1
		 ORDER BY name`, nodeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TargetCfg
	for rows.Next() {
		var t TargetCfg
		if err := rows.Scan(&t.UID, &t.Name, &t.Type, &t.Host, &t.Port, &t.IntervalSec, &t.Pace, &t.Group, &t.Origin); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) nodeTargetUID(nodeID int64, nameOrUID string) (string, bool) {
	var uid string
	err := s.db.QueryRow(
		`SELECT uid FROM node_targets WHERE node_id = ? AND active = 1 AND (uid = ? OR name = ?) LIMIT 1`,
		nodeID, nameOrUID, nameOrUID,
	).Scan(&uid)
	return uid, err == nil
}

func (s *Store) localTargetNameByUID(uid string) (string, bool) {
	var name string
	err := s.db.QueryRow(`SELECT name FROM targets WHERE uid = ? AND active = 1 LIMIT 1`, uid).Scan(&name)
	return name, err == nil
}

func (s *Store) readNodeRounds(ctx context.Context, nodeID int64, uid string, from, to int64) []Round {
	rows, err := s.db.QueryContext(ctx, `
		SELECT t, sent, recv, samples, burst, z, err, cert, phases
		  FROM node_rounds
		 WHERE node_id = ? AND target_uid = ? AND t BETWEEN ? AND ?
		 ORDER BY t`, nodeID, uid, from, to)
	if err != nil {
		log.Printf("query node rounds: %v", err)
		return []Round{}
	}
	defer rows.Close()
	out := []Round{}
	for rows.Next() {
		var r Round
		var blob []byte
		var b int
		var phases string
		if err := rows.Scan(&r.T, &r.S, &r.R, &blob, &b, &r.Z, &r.E, &r.C, &phases); err != nil {
			log.Printf("scan node round: %v", err)
			break
		}
		r.MS = unpackSamples(blob)
		r.B = b != 0
		r.Ph = decodePhases(phases)
		out = append(out, r)
	}
	logRowsErr(ctx, "read node rounds", rows)
	return out
}

func (s *Store) ReadNodeRange(ctx context.Context, nodeID int64, uid string, from, to int64) Series {
	if time.Duration(to-from)*time.Second <= hourlyFrom {
		rounds := s.readNodeRounds(ctx, nodeID, uid, from, to)
		// A short past window whose raw rounds rolled up reads hourly below.
		if len(rounds) > 0 || to >= time.Now().Add(-48*time.Hour).Unix() {
			return Series{Tier: "raw", Rounds: rounds}
		}
	}
	// Align down so a straddling leading hour is bucketized whole.
	rounds := s.readNodeRounds(ctx, nodeID, uid, from/bucketSec*bucketSec, to)
	// Hours still held raw win over a stored bucket for the same hour.
	buckets := bucketizeRounds(rounds)
	if stored := s.readNodeHourly(ctx, nodeID, uid, from, to); len(stored) > 0 {
		have := make(map[int64]bool, len(buckets))
		for _, b := range buckets {
			have[b.T] = true
		}
		for _, b := range stored {
			if !have[b.T] {
				buckets = append(buckets, b)
			}
		}
		sort.Slice(buckets, func(i, j int) bool { return buckets[i].T < buckets[j].T })
	}
	return Series{Tier: "hourly", Buckets: buckets}
}

func bucketizeRounds(rounds []Round) []Bucket {
	if len(rounds) == 0 {
		return []Bucket{}
	}
	out := []Bucket{}
	var curT int64
	var group []Round
	flush := func() {
		if len(group) == 0 {
			return
		}
		b := Bucket{T: curT, N: len(group)}
		var jitter float64
		var sent, recv int
		var ms []float64
		var maxLoss float64
		for _, r := range group {
			if j, ok := roundJitter(r.MS); ok {
				jitter += j
				b.JitterN++
			}
			sent += r.S
			recv += r.R
			if r.B {
				b.Bursts++
			}
			ms = append(ms, r.MS...)
			if r.S > 0 {
				if l := float64(r.S-r.R) * 100 / float64(r.S); l > maxLoss {
					maxLoss = l
				}
			}
		}
		if sent > 0 {
			b.Loss = float64(sent-recv) * 100 / float64(sent)
		}
		b.Sent = sent
		if b.JitterN > 0 {
			v := round2(jitter / float64(b.JitterN))
			b.Jitter = &v
		}
		b.MaxLoss = &maxLoss
		if len(ms) > 0 {
			sort.Float64s(ms)
			q := func(p float64) float64 { return pct(ms, math.Round(p*100)) }
			b.Q = []float64{ms[0], q(0.5), q(0.9), q(0.99), ms[len(ms)-1]}
			b.Fog = []float64{q(0.1), q(0.25), q(0.5), q(0.75), q(0.9)}
			p95 := q(0.95)
			b.P95 = &p95
		}
		out = append(out, b)
		group = group[:0]
	}
	for _, r := range rounds {
		if r.S == 0 {
			continue
		}
		bt := (r.T / bucketSec) * bucketSec
		if len(group) == 0 {
			curT = bt
		} else if bt != curT {
			flush()
			curT = bt
		}
		group = append(group, r)
	}
	flush()
	return out
}

func buildNodeSummary(store *Store, nodeID int64, win time.Duration, now time.Time) (Summary, error) {
	ts, err := store.nodeTargets(nodeID)
	if err != nil {
		return Summary{}, err
	}
	out := Summary{Window: int64(win / time.Second), Counts: map[string]int{}, Targets: []summaryItem{}}
	from24 := now.Add(-24 * time.Hour).Unix()
	to := now.Unix()
	for i, t := range ts {
		day := store.readNodeRounds(context.Background(), nodeID, t.UID, from24, to)
		id := t.ID
		if id == 0 {
			id = int64(i + 1)
		}
		it := summaryItem{ID: id, UID: t.UID, Name: t.Name, Group: t.Group, Type: t.Type, Addr: targetAddr(t), IntervalSec: t.IntervalSec, Pace: t.Pace}
		it.Status = targetStatus(since(day, now.Add(-4*time.Hour).Unix()))
		_, it.ProbeError = latestState(day)
		fillWindow(&it, since(day, now.Add(-win).Unix()))
		it.Hours = lossHours(day, now)
		out.Counts[it.Status]++
		out.Targets = append(out.Targets, it)
	}
	sort.SliceStable(out.Targets, func(i, j int) bool {
		a, b := out.Targets[i], out.Targets[j]
		if statusRank[a.Status] != statusRank[b.Status] {
			return statusRank[a.Status] < statusRank[b.Status]
		}
		if la, lb := orNeg(a.LossPct), orNeg(b.LossPct); la != lb {
			return la > lb
		}
		if pa, pb := orNeg(a.P95), orNeg(b.P95); pa != pb {
			return pa > pb
		}
		return a.Name < b.Name
	})
	return out, nil
}

// nodeRate caps reports per node: a follower reports every 20s plus
// catch-up batches; 120 a minute is far above that and bounds a stolen
// token's write rate.
type nodeRate struct {
	mu sync.Mutex
	m  map[int64][]time.Time
}

func newNodeRate() *nodeRate { return &nodeRate{m: map[int64][]time.Time{}} }

func (n *nodeRate) allow(id int64, now time.Time) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	cut := now.Add(-time.Minute)
	ts := n.m[id][:0]
	for _, t := range n.m[id] {
		if t.After(cut) {
			ts = append(ts, t)
		}
	}
	if len(ts) >= 120 {
		n.m[id] = ts
		return false
	}
	n.m[id] = append(ts, now)
	return true
}

// handleReport is POST /api/cluster/report (follower -> leader).
func (a *webApp) handleReport(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.leaderOnly(w); !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	tok, isBearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	var node clusterNode
	ok := false
	if isBearer && tok != "" {
		node, ok = a.store.nodeByToken(tok)
	}
	if !ok {
		key := loginClientKey(r)
		if wait, allowed := a.reportThrottle.begin(key); !allowed {
			w.Header().Set("Retry-After", retryAfter(wait))
			jsonErr(w, http.StatusTooManyRequests, "too many failed attempts, try again later")
			return
		}
		a.reportThrottle.fail(key)
		jsonErr(w, http.StatusUnauthorized, "node token is not valid (revoked, or never issued here)")
		return
	}
	if !a.reportRate.allow(node.ID, time.Now()) {
		w.Header().Set("Retry-After", "30")
		jsonErr(w, http.StatusTooManyRequests, "reporting too fast for this node")
		return
	}
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		jsonErr(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
		return
	}
	var p reportPayload
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, reportBodyMax))
	// Unknown fields are let through on purpose: a follower one release newer
	// may send more than this leader reads, within the same protocol number.
	if err := dec.Decode(&p); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			jsonErr(w, http.StatusRequestEntityTooLarge, "request body is too large")
			return
		}
		jsonErr(w, http.StatusBadRequest, "bad report JSON: "+err.Error())
		return
	}
	if dec.More() {
		jsonErr(w, http.StatusBadRequest, "trailing data after report JSON")
		return
	}
	if p.Protocol != clusterProtocol {
		jsonErr(w, http.StatusBadRequest, fmt.Sprintf("unsupported protocol %d", p.Protocol))
		return
	}
	if err := validateReport(p); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid report: "+err.Error())
		return
	}
	accepted, dropped, err := a.store.applyReport(node.ID, p, time.Now())
	if err != nil {
		if errors.Is(err, errNodeRevoked) {
			jsonErr(w, http.StatusUnauthorized, "node token is not valid (revoked, or never issued here)")
			return
		}
		log.Printf("cluster: apply report from node %d: %v", node.ID, err)
		internalErr(w, err)
		return
	}
	if dropped > 0 {
		log.Printf("cluster: report from node %d: dropped %d rounds (future/ancient timestamp or unknown target)", node.ID, dropped)
	}
	if p.Dropped > 0 {
		log.Printf("cluster: node %d reports %d rounds dropped past the catch-up window", node.ID, p.Dropped)
	}
	writeJSON(w, map[string]any{"ok": true, "accepted": accepted, "dropped": dropped})
}

// handleSites is GET /api/sites (always returns at least the local host).
func (a *webApp) handleSites(w http.ResponseWriter, r *http.Request) {
	role := ""
	if c := a.cfg.cluster(); c != nil {
		role = c.Role
	}
	sites, err := a.store.listSites(role, len(a.run.Targets()), time.Now())
	if err != nil {
		internalErr(w, err)
		return
	}
	writeJSON(w, sites)
}

// handleSeriesPeers is GET /api/series/peers?uid=<uid>&node=<current_node_id>&minutes=<m>.
func (a *webApp) handleSeriesPeers(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	uid := strings.TrimSpace(q.Get("uid"))
	if uid == "" {
		jsonErr(w, http.StatusBadRequest, "uid is required")
		return
	}
	currentID, _ := strconv.ParseInt(q.Get("node"), 10, 64)
	from, to, ok := rangeParams(w, q)
	if !ok {
		return
	}
	if from == 0 || to == 0 {
		minutes, _ := strconv.Atoi(q.Get("minutes"))
		if minutes <= 0 || minutes > maxDays*1440 {
			minutes = 360
		}
		to = time.Now().Unix()
		from = to - int64(minutes)*60
	}
	resp := peerSeriesResp{UID: uid, From: from, To: to, Peers: []peerSeries{}}
	role := ""
	if c := a.cfg.cluster(); c != nil {
		role = c.Role
	}
	sites, err := a.store.listSites(role, len(a.run.Targets()), time.Now())
	if err != nil {
		internalErr(w, err)
		return
	}
	for _, s := range sites {
		if s.ID == currentID {
			continue
		}
		ps := peerSeries{
			ID:           s.ID,
			Name:         s.Name,
			Self:         s.Self,
			Status:       s.Status,
			LastReportAt: s.LastReportAt,
		}
		if s.Self {
			if name, ok := a.store.localTargetNameByUID(uid); ok {
				ps.HasTarget = true
				ser := a.store.ReadRange(r.Context(), name, from, to)
				ps.Series = &ser
			}
		} else {
			if _, ok := a.store.nodeTargetUID(s.ID, uid); ok {
				ps.HasTarget = true
				ser := a.store.ReadNodeRange(r.Context(), s.ID, uid, from, to)
				ps.Series = &ser
			}
		}
		resp.Peers = append(resp.Peers, ps)
	}
	writeJSON(w, resp)
}

// rollupNodeRounds writes the buckets and deletes the raw rounds they were
// made from, in one transaction per node, and returns how many it deleted.
func (s *Store) rollupNodeRounds(cut int64) (int64, error) {
	// One transaction per node keeps the write lock short: flushes and reports
	// wait at most one node's day, not every node's.
	idRows, err := s.db.Query(`SELECT DISTINCT node_id FROM node_rounds WHERE t < ?`, cut)
	if err != nil {
		return 0, err
	}
	var nodes []int64
	for idRows.Next() {
		var id int64
		if err := idRows.Scan(&id); err != nil {
			idRows.Close()
			return 0, err
		}
		nodes = append(nodes, id)
	}
	idRows.Close()
	if err := idRows.Err(); err != nil {
		return 0, err
	}
	var total int64
	for _, id := range nodes {
		n, err := s.rollupNode(id, cut)
		if err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}

func (s *Store) rollupNode(nodeID, cut int64) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT node_id, target_uid, t, sent, recv, samples, burst, z, err
	                         FROM node_rounds WHERE node_id = ? AND t < ? ORDER BY target_uid, t`, nodeID, cut)
	if err != nil {
		return 0, err
	}
	type key struct {
		node int64
		uid  string
	}
	type kb struct {
		k key
		b Bucket
	}
	var out []kb
	var cur key
	var group []Round
	flush := func() {
		for _, b := range bucketizeRounds(group) {
			out = append(out, kb{cur, b})
		}
		group = group[:0]
	}
	for rows.Next() {
		var k key
		var r Round
		var blob []byte
		var b int
		if err := rows.Scan(&k.node, &k.uid, &r.T, &r.S, &r.R, &blob, &b, &r.Z, &r.E); err != nil {
			rows.Close()
			return 0, err
		}
		if k != cur {
			flush()
			cur = k
		}
		r.MS = unpackSamples(blob)
		r.B = b != 0
		group = append(group, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	flush()
	stmt, err := tx.Prepare(`INSERT OR REPLACE INTO node_rounds_hourly(node_id, target_uid, t, bucket) VALUES(?,?,?,?)`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	for _, o := range out {
		js, err := json.Marshal(o.b)
		if err != nil {
			return 0, err
		}
		if _, err := stmt.Exec(o.k.node, o.k.uid, o.b.T, string(js)); err != nil {
			return 0, err
		}
	}
	res, err := tx.Exec(`DELETE FROM node_rounds WHERE node_id = ? AND t < ?`, nodeID, cut)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, tx.Commit()
}

func (s *Store) readNodeHourly(ctx context.Context, nodeID int64, uid string, from, to int64) []Bucket {
	rows, err := s.db.QueryContext(ctx, `SELECT bucket FROM node_rounds_hourly
	   WHERE node_id = ? AND target_uid = ? AND t BETWEEN ? AND ? ORDER BY t`, nodeID, uid, from/bucketSec*bucketSec, to)
	if err != nil {
		log.Printf("query node hourly: %v", err)
		return nil
	}
	defer rows.Close()
	var out []Bucket
	for rows.Next() {
		var js string
		var b Bucket
		if err := rows.Scan(&js); err != nil {
			log.Printf("read node hourly bucket: %v", err)
			continue
		}
		if err := json.Unmarshal([]byte(js), &b); err != nil {
			log.Printf("read node hourly bucket: %v", err)
			continue
		}
		out = append(out, b)
	}
	logRowsErr(ctx, "read node hourly", rows)
	return out
}
