package main

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"log"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mattn/go-sqlite3"
)

// Storage is SQLite with two tiers. Raw rounds keep every sample for HotDays; the
// hourly rollup keeps the shape (min/p50/p90/p99/max, loss, bursts) for the whole
// retention window. Windows up to a day read raw rounds (real smoke); anything
// longer reads hourly buckets — 93 days is 2232 rows, which the chart handles fine.
//
// There used to be a daily tier as well. It was kept exactly as long as the hourly
// one, so it saved no disk, and deriving it from an unaligned window truncated its
// buckets; it is dropped on startup (see NewStore).
const (
	ringCap          = 1440 // in-memory flight recorder, ~24h at 1/min
	hourlyFrom       = 24 * time.Hour
	bucketSec        = 3600
	flushBatchSize   = 500                    // wake writer immediately once this many rounds queue
	flushInterval    = 500 * time.Millisecond // commit small bursts promptly without holding data
	maxPendingRounds = 10000                  // hard memory cap if SQLite stays unavailable
)

type Store struct {
	ro        *sql.DB     // read-only snapshots, see NewStore
	reconcile atomic.Bool // local edits require a full pull even at the same leader revision

	mu    sync.RWMutex
	db    *sql.DB
	dir   string
	ids   map[string]int64 // target name -> row id
	rings map[string][]Round
	// ringFrom[name] is the time from which rings[name] holds every round of
	// that target (set by replay, raised as the ring is trimmed). A Recent
	// window starting at or after it is answered from memory.
	ringFrom map[string]int64
	rawReads atomic.Int64 // queryRaw calls; lets a test see the fast path
	names    []string
	total    uint64
	start    time.Time

	flushMu  sync.Mutex // one Flush at a time, from taking the batch to committing it
	wmu      sync.Mutex // guards pending, waiters, closing
	wcond    *sync.Cond // signalled when pending drains or the store closes
	pending  []pendingRound
	waiters  int           // Append callers blocked on a full pending buffer
	closing  bool          // Close started: waiters wake and enqueue, nothing is dropped
	flushSig chan struct{} // buffered(1): non-blocking wakeup when pending reaches flushBatchSize
	// Backpressure is never silent: waits are counted here and logged
	// (throttled) by noteWait.
	backpressureWaits atomic.Int64
	lastWaitLog       atomic.Int64 // unix nano
	lastFlushErrLog   atomic.Int64 // unix nano
}

type pendingRound struct {
	id int64
	r  Round
}

// sqliteDriver is the sqlite3 driver with the per-connection settings applied
// to every connection the pool opens, not only the first.
var sqliteDriverOnce sync.Once

func sqliteDriver() string {
	sqliteDriverOnce.Do(func() {
		sql.Register("sqlite3_fogping", &sqlite3.SQLiteDriver{
			ConnectHook: func(c *sqlite3.SQLiteConn) error {
				_, err := c.Exec("PRAGMA temp_store = MEMORY; PRAGMA cache_size = -32000", nil) // 32MB page cache
				return err
			},
		})
	})
	return "sqlite3_fogping"
}

// restrictDB makes the database and its WAL files readable by their owner only:
// they hold every target's address and the nodes' token hashes. SQLite gives
// the -wal and -shm files the mode of the database, so this runs once it exists.
func restrictDB(dbPath string) {
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Chmod(dbPath+suffix, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("store: cannot restrict %s: %v", dbPath+suffix, err)
		}
	}
}

func NewStore(dir string, targets []TargetCfg) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	dbPath := filepath.Join(dir, "fogping.db")
	// _txlock=immediate avoids SQLITE_BUSY lock-upgrade failures across pooled
	// connections in WAL mode; _synchronous=NORMAL applies to every connection.
	db, err := sql.Open(sqliteDriver(), dbPath+"?_busy_timeout=5000&_txlock=immediate&_synchronous=NORMAL")
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			db.Close()
		}
	}()
	// WAL lets the prober write while a long query reads; without it every probe
	// would block on whatever chart someone has open.
	for _, pragma := range []string{
		// INCREMENTAL lets reclaim() hand pages back later; it must be set before any
		// table exists, which is why it leads this list.
		"PRAGMA auto_vacuum = INCREMENTAL",
		"PRAGMA journal_mode = WAL",
		"PRAGMA synchronous = NORMAL",
	} {
		if _, err := db.Exec(pragma); err != nil {
			return nil, err
		}
	}
	restrictDB(dbPath)
	db.SetMaxOpenConns(4)

	if err := backupBeforeUpgrade(db, dir); err != nil {
		return nil, err
	}
	if err := migrate(db); err != nil {
		return nil, err
	}

	// ro serves read-only multi-statement snapshots. BEGIN on db is IMMEDIATE
	// (it takes the write lock); here it is DEFERRED, so a snapshot never waits
	// on a writer, nor a writer on it.
	// The URI needs an absolute path: with the default relative ./data,
	// "file://data/fogping.db" makes SQLite read "data" as a host name and
	// every read-only snapshot fails. Ping now so a bad DSN stops startup
	// instead of the first cluster request.
	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, err
	}
	roURI := (&url.URL{Scheme: "file", Path: filepath.ToSlash(absPath), RawQuery: "mode=ro&_busy_timeout=5000&_txlock=deferred"}).String()
	ro, err := sql.Open(sqliteDriver(), roURI)
	if err != nil {
		return nil, err
	}
	ro.SetMaxOpenConns(2)
	if err := ro.Ping(); err != nil {
		ro.Close()
		return nil, err
	}
	defer func() {
		if !ok {
			ro.Close()
		}
	}()
	s := &Store{
		ro:       ro,
		db:       db,
		dir:      dir,
		ids:      map[string]int64{},
		rings:    map[string][]Round{},
		ringFrom: map[string]int64{},
		start:    time.Now(),
		flushSig: make(chan struct{}, 1),
	}
	s.wcond = sync.NewCond(&s.wmu)
	for _, t := range targets {
		if err := s.EnsureTarget(t); err != nil {
			return nil, err
		}
	}
	ok = true
	return s, nil
}

// Close wakes any Append callers blocked on a full pending buffer, waits
// for them to enqueue, then does the final flush. Nothing is dropped.
func (s *Store) Close() error {
	s.wmu.Lock()
	s.closing = true
	s.wcond.Broadcast()
	for s.waiters > 0 {
		s.wcond.Wait()
	}
	s.wmu.Unlock()
	return errors.Join(s.Flush(), s.ro.Close(), s.db.Close())
}

// EnsureTarget registers a target in the live set (creating a bare row if the name
// is unknown, which only tests rely on) and replays its last 24h into the ring, so
// a target re-added with an old name comes back with its flight recorder intact.
func (s *Store) EnsureTarget(t TargetCfg) error {
	s.mu.RLock()
	_, ok := s.ids[t.Name]
	s.mu.RUnlock()
	if ok {
		return nil
	}
	var id int64
	err := s.db.QueryRow(`SELECT id FROM targets WHERE name = ?`, t.Name).Scan(&id)
	if err == sql.ErrNoRows {
		var res sql.Result
		if res, err = s.db.Exec(`INSERT INTO targets(name, uid) VALUES(?, `+newUID+`)`, t.Name); err == nil {
			id, err = res.LastInsertId()
		}
	}
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.ids[t.Name] = id
	s.rings[t.Name] = nil
	delete(s.ringFrom, t.Name) // incomplete until replay
	s.names = append(s.names, t.Name)
	s.mu.Unlock()
	s.replay(t.Name)
	return nil
}

// RemoveTarget drops it from the live set; stored rows are kept.
func (s *Store) RemoveTarget(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.rings, name)
	delete(s.ringFrom, name)
	delete(s.ids, name)
	for i, n := range s.names {
		if n == name {
			s.names = append(s.names[:i], s.names[i+1:]...)
			break
		}
	}
}

// RenameTarget moves the live state to a new name. History follows automatically:
// rows are keyed by target_id, and the id doesn't change on rename.
func (s *Store) RenameTarget(old, new string) {
	s.RenameTargets(map[string]string{old: new})
}

// RenameTargets applies a batch of renames atomically without clobbering
// swapped (A<->B) or chained (A->B->C) names: every old name is lifted out
// before any new name is put back.
func (s *Store) RenameTargets(renames map[string]string) {
	if len(renames) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	type saved struct {
		newName string
		id      int64
		ring    []Round
		from    int64
		hasFrom bool
	}
	var moved []saved
	for old, nw := range renames {
		if old == nw {
			continue
		}
		id, ok := s.ids[old]
		if !ok {
			continue
		}
		from, hasFrom := s.ringFrom[old]
		moved = append(moved, saved{newName: nw, id: id, ring: s.rings[old], from: from, hasFrom: hasFrom})
		delete(s.ids, old)
		delete(s.rings, old)
		delete(s.ringFrom, old)
	}
	for _, m := range moved {
		s.ids[m.newName] = m.id
		s.rings[m.newName] = m.ring
		if m.hasFrom {
			s.ringFrom[m.newName] = m.from
		}
	}
	for i, n := range s.names {
		if nw, ok := renames[n]; ok {
			s.names[i] = nw
		}
	}
}

func (s *Store) Names() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]string(nil), s.names...)
}

func (s *Store) Counters() (uint64, time.Time) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.total, s.start
}

// packSamples stores RTTs as float32 — 0.01ms resolution is far beyond what any
// network measurement means, and it halves the blob.
func packSamples(ms []float64) []byte {
	b := make([]byte, 4*len(ms))
	for i, v := range ms {
		binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(float32(v)))
	}
	return b
}

func unpackSamples(b []byte) []float64 {
	out := make([]float64, len(b)/4)
	for i := range out {
		out[i] = round2(float64(math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))))
	}
	return out
}

// Append buffers the round and flushes in batches: one fsync per round would cap
// throughput far below what a few dozen targets need.
func (s *Store) Append(name string, r Round) error {
	s.mu.Lock()
	id, ok := s.ids[name]
	if ok {
		ring := s.rings[name]
		if n := len(ring); n > 0 && ring[n-1].T == r.T {
			// Same second as the last: the database keeps this one (INSERT
			// OR REPLACE), so memory does too.
			ring = append(ring[:n-1:n-1], r)
		} else {
			ring = append(ring, r)
		}
		if len(ring) > ringCap {
			ring = append([]Round(nil), ring[len(ring)-ringCap:]...)
			if f, ok := s.ringFrom[name]; ok && ring[0].T > f {
				s.ringFrom[name] = ring[0].T
			}
		}
		s.rings[name] = ring
		s.total++
	}
	s.mu.Unlock()
	if !ok {
		return nil
	}

	s.wmu.Lock()
	waited := false
	for len(s.pending) >= maxPendingRounds && !s.closing {
		// Backpressure: the buffer is full because the database is stalled.
		// Block the caller rather than drop a round; a committed flush
		// broadcasts, and Close broadcasts too. Waiting releases
		// wmu, so the flusher can always make progress.
		if !waited {
			waited = true
			s.waiters++
			s.noteWait()
			s.signalFlush()
		}
		s.wcond.Wait()
	}
	s.pending = append(s.pending, pendingRound{id: id, r: r})
	n := len(s.pending)
	if waited {
		s.waiters--
		if s.waiters == 0 {
			s.wcond.Broadcast() // let Close see waiters drain
		}
	}
	s.wmu.Unlock()
	if n >= flushBatchSize {
		s.signalFlush()
	}
	return nil
}

// signalFlush wakes the flush loop without blocking.
func (s *Store) signalFlush() {
	if s.flushSig == nil {
		return
	}
	select {
	case s.flushSig <- struct{}{}:
	default:
	}
}

// noteWait records a backpressure wait and logs at most once a minute,
// with the running total, so a stalled database is always visible.
func (s *Store) noteWait() {
	total := s.backpressureWaits.Add(1)
	now := time.Now().UnixNano()
	last := s.lastWaitLog.Load()
	if now-last < int64(time.Minute) || !s.lastWaitLog.CompareAndSwap(last, now) {
		return
	}
	log.Printf("store: pending buffer full (%d rounds), probes waiting for the database (total waits %d); database unavailable or too slow", maxPendingRounds, total)
}

// flushLoop commits buffered rounds every flushInterval or immediately when
// flushBatchSize rounds are queued.
func (s *Store) flushLoop(stop <-chan struct{}) {
	tick := time.NewTicker(flushInterval)
	defer tick.Stop()
	flush := func() {
		if err := s.Flush(); err != nil {
			now := time.Now().UnixNano()
			last := s.lastFlushErrLog.Load()
			if now-last >= int64(time.Minute) && s.lastFlushErrLog.CompareAndSwap(last, now) {
				log.Printf("flush: %v", err)
			}
		}
	}
	for {
		select {
		case <-stop:
			return // main calls Close, which does the final flush
		case <-s.flushSig:
			flush()
		case <-tick.C:
			flush()
		}
	}
}

// Flush writes buffered rounds in one transaction. On error, batch is put back
// at the front of pending so transient SQLite errors do not drop rounds.
func (s *Store) Flush() error {
	s.flushMu.Lock() // one flush at a time, whole: the loop, a full buffer and Close can meet
	defer s.flushMu.Unlock()
	s.wmu.Lock()
	batch := s.pending
	s.pending = nil
	if len(batch) == 0 && s.waiters > 0 {
		// Nothing to commit, yet waiters are blocked on a buffer that is
		// now empty: wake them rather than leave them stuck.
		s.wcond.Broadcast()
	}
	s.wmu.Unlock()
	if len(batch) == 0 {
		return nil
	}
	requeue := func(err error) error {
		// Nothing is dropped: the batch goes back whole, even past the cap;
		// Append callers then wait on backpressure until a flush succeeds.
		s.wmu.Lock()
		s.pending = append(batch, s.pending...)
		s.wmu.Unlock()
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return requeue(err)
	}
	stmt, err := tx.Prepare(`INSERT OR REPLACE INTO rounds(target_id,t,sent,recv,samples,burst,z,err,cert,phases)
	                          VALUES(?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		tx.Rollback()
		return requeue(err)
	}
	for _, p := range batch {
		b := 0
		if p.r.B {
			b = 1
		}
		if _, err := stmt.Exec(p.id, p.r.T, p.r.S, p.r.R, packSamples(p.r.MS), b, p.r.Z, p.r.E, p.r.C, encodePhases(p.r.Ph)); err != nil {
			stmt.Close()
			tx.Rollback()
			return requeue(err)
		}
	}
	stmt.Close()
	if err := tx.Commit(); err != nil {
		return requeue(err)
	}
	// Space is freed only now that the batch is committed; waking waiters
	// earlier would let them enqueue past the cap when a flush then fails
	// and its batch goes back whole. If new rounds refilled pending to the
	// cap meanwhile, waiters stay waiting for the next committed flush.
	s.wmu.Lock()
	if len(s.pending) < maxPendingRounds {
		s.wcond.Broadcast()
	}
	s.wmu.Unlock()
	return nil
}

// replay rebuilds one target's in-memory ring from its last 24h.
func (s *Store) replay(name string) {
	from := time.Now().Add(-24 * time.Hour).Unix()
	// No flush runs meanwhile: every round is then either in the database or
	// still pending, never in a batch between the two.
	s.flushMu.Lock()
	defer s.flushMu.Unlock()
	rounds := s.queryRaw(context.Background(), name, from, time.Now().Unix()+3600)
	s.mu.Lock()
	if id, ok := s.ids[name]; ok {
		// Newer sources win a same-second clash, as INSERT OR REPLACE will:
		// the database, then rounds waiting for the flush (also from before
		// a remove and reload), then rounds appended while the query ran.
		byT := make(map[int64]Round, len(rounds))
		for _, r := range rounds {
			byT[r.T] = r
		}
		s.wmu.Lock()
		for _, p := range s.pending {
			if p.id == id && p.r.T >= from {
				byT[p.r.T] = p.r
			}
		}
		s.wmu.Unlock()
		for _, r := range s.rings[name] {
			byT[r.T] = r
		}
		rounds = rounds[:0]
		for _, r := range byT {
			rounds = append(rounds, r)
		}
		sort.Slice(rounds, func(i, j int) bool { return rounds[i].T < rounds[j].T })
		if len(rounds) > ringCap {
			rounds = append([]Round(nil), rounds[len(rounds)-ringCap:]...)
			from = rounds[0].T
		}
		s.rings[name] = rounds
		s.ringFrom[name] = from
	}
	s.mu.Unlock()
	if len(rounds) > 0 {
		log.Printf("[%s] replayed %d rounds", name, len(rounds))
	}
}

// Recent returns rounds at or after since, oldest first. The in-memory ring
// is count-capped, so at fast intervals it holds far less than 24h; reading
// only it made "24h" statistics silently cover a few hours. The database
// holds the full window: read it, then merge ring rounds not yet flushed.
// When the ring is known to hold everything since the window's start, it
// answers alone.
func (s *Store) Recent(name string, since int64) []Round {
	s.mu.RLock()
	if f, ok := s.ringFrom[name]; ok && since >= f {
		ring := s.rings[name]
		i := sort.Search(len(ring), func(i int) bool { return ring[i].T >= since })
		out := append([]Round(nil), ring[i:]...)
		s.mu.RUnlock()
		return out
	}
	s.mu.RUnlock()
	out := s.queryRaw(context.Background(), name, since, time.Now().Unix()+3600)
	s.mu.RLock()
	ring := s.rings[name]
	i := sort.Search(len(ring), func(i int) bool { return ring[i].T >= since })
	tail := append([]Round(nil), ring[i:]...)
	s.mu.RUnlock()
	seen := make(map[int64]bool, len(out))
	for _, r := range out {
		seen[r.T] = true
	}
	for _, r := range tail {
		if !seen[r.T] {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].T < out[j].T })
	return out
}

// Series is what /api/series returns. Raw rounds and hourly buckets are different
// things — a bucket's five numbers are percentiles, not samples — so they travel in
// different fields and the front end draws each honestly.
type Series struct {
	Tier    string   `json:"tier"` // "raw" | "hourly"
	Rounds  []Round  `json:"rounds,omitempty"`
	Buckets []Bucket `json:"buckets,omitempty"`
}

type Bucket struct {
	Sent    int       `json:"sent,omitempty"`
	JitterN int       `json:"jitter_n,omitempty"`
	T       int64     `json:"t"`
	Q       []float64 `json:"q,omitempty"` // min,p50,p90,p99,max — absent when every packet was lost
	Loss    float64   `json:"loss"`        // percent of packets, not rounds
	N       int       `json:"n"`           // rounds in the bucket
	Bursts  int       `json:"bursts,omitempty"`
	// Fog is p10,p25,p50,p75,p90: the bands of the fog chart. Absent when every
	// packet was lost, and for buckets rolled up before fogping 1.7.
	Fog []float64 `json:"fog,omitempty"`
	// P95 and Jitter (mean, ms) are absent where Fog is.
	P95    *float64 `json:"p95,omitempty"`
	Jitter *float64 `json:"jitter,omitempty"`
	// MaxLoss is the worst single round's loss in percent; absent before 1.7.
	MaxLoss *float64 `json:"max_loss,omitempty"`
}

// ReadRange: up to a day, raw rounds; beyond, hourly buckets. A short
// window in the past (the search window) whose raw rounds have already
// rolled up falls back to the hourly buckets instead of answering empty.
func (s *Store) ReadRange(ctx context.Context, name string, from, to int64) Series {
	if time.Duration(to-from)*time.Second <= hourlyFrom {
		rounds := s.queryRaw(ctx, name, from, to)
		if len(rounds) > 0 || to >= time.Now().Add(-48*time.Hour).Unix() {
			return Series{Tier: "raw", Rounds: rounds}
		}
		if buckets := s.queryHourly(ctx, name, from, to); len(buckets) > 0 {
			return Series{Tier: "hourly", Buckets: buckets}
		}
		return Series{Tier: "raw", Rounds: rounds}
	}
	return Series{Tier: "hourly", Buckets: s.queryHourly(ctx, name, from, to)}
}

func (s *Store) targetID(name string) (int64, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	id, ok := s.ids[name]
	return id, ok
}

func (s *Store) queryRaw(ctx context.Context, name string, from, to int64) []Round {
	s.rawReads.Add(1)
	id, ok := s.targetID(name)
	if !ok {
		return []Round{}
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT t,sent,recv,samples,burst,z,err,cert,phases FROM rounds
		  WHERE target_id=? AND t BETWEEN ? AND ? ORDER BY t`, id, from, to)
	if err != nil {
		log.Printf("query raw: %v", err)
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
			log.Printf("scan raw: %v", err)
			break
		}
		r.MS = unpackSamples(blob)
		r.B = b != 0
		r.Ph = decodePhases(phases)
		out = append(out, r)
	}
	logRowsErr(ctx, "read raw", rows)
	return out
}

func (s *Store) queryHourly(ctx context.Context, name string, from, to int64) []Bucket {
	id, ok := s.targetID(name)
	if !ok {
		return []Bucket{}
	}
	// A bucket is stamped with its start, so widen by one bucket to keep the one
	// that straddles `from`.
	rows, err := s.db.QueryContext(ctx,
		`SELECT t,lo,p50,p90,p99,hi,loss_pct,bursts,n,p10,p25,p75,p95,jitter,max_loss,COALESCE(sent,0),COALESCE(jitter_n,0) FROM rounds_hourly
		  WHERE target_id=? AND t > ? AND t <= ? ORDER BY t`, id, from-bucketSec, to)
	if err != nil {
		log.Printf("query hourly: %v", err)
		return []Bucket{}
	}
	defer rows.Close()
	out := []Bucket{}
	for rows.Next() {
		var b Bucket
		var q [5]sql.NullFloat64
		var p10, p25, p75, p95, jit, maxLoss sql.NullFloat64
		if err := rows.Scan(&b.T, &q[0], &q[1], &q[2], &q[3], &q[4], &b.Loss, &b.Bursts, &b.N,
			&p10, &p25, &p75, &p95, &jit, &maxLoss, &b.Sent, &b.JitterN); err != nil {
			log.Printf("scan hourly: %v", err)
			break
		}
		if q[0].Valid {
			b.Q = []float64{q[0].Float64, q[1].Float64, q[2].Float64, q[3].Float64, q[4].Float64}
			if p10.Valid {
				b.Fog = []float64{p10.Float64, p25.Float64, q[1].Float64, p75.Float64, q[2].Float64}
			}
		}
		b.P95, b.Jitter, b.MaxLoss = nullable(p95), nullable(jit), nullable(maxLoss)
		out = append(out, b)
	}
	logRowsErr(ctx, "read hourly", rows)
	return out
}

func nullable(v sql.NullFloat64) *float64 {
	if !v.Valid {
		return nil
	}
	return &v.Float64
}

// logRowsErr reports an error that ended a result set early. Without it a read
// that fails half way looks like a shorter series: the chart draws what arrived
// and nothing says the rest is missing. A client that went away (ctx done) is
// not a fault and is not logged.
func logRowsErr(ctx context.Context, what string, rows *sql.Rows) {
	if err := rows.Err(); err != nil && ctx.Err() == nil {
		log.Printf("%s: %v", what, err)
	}
}

// Rollup recomputes every hourly bucket from `since` onward, in one streaming pass
// and one transaction (readers never see a half-written bucket).
//
// The one rule that matters: a bucket may only be recomputed while raw still holds
// all of it. `since` is aligned down to a bucket boundary — never recompute half a
// bucket — and anything starting before `horizon` (the oldest instant raw is
// guaranteed to hold) is left alone, because retention may already have deleted its
// first minutes and a recompute would overwrite the good value with a truncated one.
func (s *Store) Rollup(since, horizon int64) error {
	start := since / bucketSec * bucketSec
	if start < horizon {
		start = (horizon + bucketSec - 1) / bucketSec * bucketSec
	}
	idRows, err := s.db.Query(`SELECT id FROM targets ORDER BY id`)
	if err != nil {
		return err
	}
	var tids []int64
	for idRows.Next() {
		var id int64
		if err := idRows.Scan(&id); err != nil {
			idRows.Close()
			return err
		}
		tids = append(tids, id)
	}
	idRows.Close()
	if err := idRows.Err(); err != nil {
		return err
	}

	type agg struct {
		id, t                int64
		sent, recv, n, burst int
		q                    []any // lo,p50,p90,p99,hi then p10,p25,p75,p95: values, or all nil
		jitSum               float64
		jitN                 int
		maxLoss              float64
	}
	var out []agg
	var cur agg
	var vals []float64 // reused: only one bucket's samples are ever held in memory
	open := false
	closeBucket := func() {
		if !open || cur.n == 0 {
			open = false
			return
		}
		cur.q = make([]any, len(rollupPcts))
		if len(vals) > 0 {
			sort.Float64s(vals)
			for i, p := range rollupPcts {
				cur.q[i] = round2(vals[int(float64(len(vals)-1)*p)])
			}
		}
		out = append(out, cur)
		open = false
	}
	// Query per target_id so SQLite seeks directly in the WITHOUT ROWID primary key (target_id, t).
	for _, tid := range tids {
		rows, err := s.db.Query(`SELECT t, sent, recv, samples, burst FROM rounds
		                          WHERE target_id = ? AND t >= ? ORDER BY t`, tid, start)
		if err != nil {
			return err
		}
		for rows.Next() {
			var t int64
			var sent, recv, burst int
			var blob []byte
			if err := rows.Scan(&t, &sent, &recv, &blob, &burst); err != nil {
				rows.Close()
				return err
			}
			if sent == 0 { // a probe error, not a measurement
				continue
			}
			if b := t / bucketSec * bucketSec; !open || tid != cur.id || b != cur.t {
				closeBucket()
				cur, vals, open = agg{id: tid, t: b}, vals[:0], true
			}
			cur.sent += sent
			cur.recv += recv
			cur.burst += burst
			cur.n++
			if l := 100 * float64(sent-recv) / float64(sent); l > cur.maxLoss {
				cur.maxLoss = l
			}
			ms := unpackSamples(blob)
			if j, ok := roundJitter(ms); ok {
				cur.jitSum += j
				cur.jitN++
			}
			vals = append(vals, ms...)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		closeBucket()
	}
	if len(out) == 0 {
		return nil
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	stmt, err := tx.Prepare(`INSERT OR REPLACE INTO rounds_hourly
	    (target_id,t,lo,p50,p90,p99,hi,p10,p25,p75,p95,loss_pct,bursts,n,jitter,max_loss,sent,jitter_n)
	    VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		tx.Rollback()
		return err
	}
	for _, a := range out {
		loss := 0.0
		if a.sent > 0 {
			loss = 100 * float64(a.sent-a.recv) / float64(a.sent)
		}
		var jit any
		if a.jitN > 0 {
			jit = round2(a.jitSum / float64(a.jitN))
		}
		args := append([]any{a.id, a.t}, a.q...)
		args = append(args, loss, a.burst, a.n, jit, round2(a.maxLoss), a.sent, a.jitN)
		if _, err := stmt.Exec(args...); err != nil {
			stmt.Close()
			tx.Rollback()
			return err
		}
	}
	stmt.Close()
	return tx.Commit()
}

// rollupSched decides what Rollup covers on each housekeeping tick: everything raw
// still holds on the first tick (so a fresh or restarted instance never shows an
// empty 3d/7d chart), then the last two hours every five minutes.
type rollupSched struct {
	hot  time.Duration
	last time.Time
}

func (r *rollupSched) tick(s *Store, now time.Time) {
	horizon := now.Add(-r.hot).Unix()
	since := now.Add(-2 * time.Hour).Unix()
	switch {
	case r.last.IsZero():
		since = horizon
	case now.Sub(r.last) < 5*time.Minute:
		return
	}
	if err := s.Rollup(since, horizon); err != nil {
		log.Printf("rollup: %v", err)
		return
	}
	r.last = now
}

// archiveLocal archives and prunes complete hours of local raw rounds older
// than cut, preventing permanent data loss when a host is down longer than
// HotDays before Retention runs. cut must be hour-aligned.
func (s *Store) archiveLocal(cut int64) error {
	rows, err := s.db.Query("SELECT DISTINCT target_id FROM rounds WHERE t < ?", cut)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var failures []error
	for _, id := range ids {
		if err := s.archiveTarget(id, cut); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// Archive and prune complete hours in one write transaction per target.
func (s *Store) archiveTarget(id, cut int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	type agg struct {
		id, t                int64
		sent, recv, n, burst int
		q                    []any
		jitSum               float64
		jitN                 int
		maxLoss              float64
	}
	var out []agg
	var cur agg
	var vals []float64
	open := false
	closeBucket := func() {
		if !open || cur.n == 0 {
			open = false
			return
		}
		cur.q = make([]any, len(rollupPcts))
		if len(vals) > 0 {
			sort.Float64s(vals)
			for i, p := range rollupPcts {
				cur.q[i] = round2(vals[int(float64(len(vals)-1)*p)])
			}
		}
		out = append(out, cur)
		open = false
	}

	{
		rRows, err := tx.Query(`SELECT t, sent, recv, samples, burst FROM rounds WHERE target_id = ? AND t < ? ORDER BY t`, id, cut)
		if err != nil {
			return err
		}
		for rRows.Next() {
			var t int64
			var sent, recv, burst int
			var blob []byte
			if err := rRows.Scan(&t, &sent, &recv, &blob, &burst); err != nil {
				rRows.Close()
				return err
			}
			if sent == 0 {
				continue
			}
			bt := t / bucketSec * bucketSec
			if !open || cur.id != id || cur.t != bt {
				closeBucket()
				cur = agg{id: id, t: bt}
				vals = vals[:0]
				open = true
			}
			cur.sent += sent
			cur.recv += recv
			cur.burst += burst
			cur.n++
			if l := 100 * float64(sent-recv) / float64(sent); l > cur.maxLoss {
				cur.maxLoss = l
			}
			ms := unpackSamples(blob)
			vals = append(vals, ms...)
			if j, ok := roundJitter(ms); ok {
				cur.jitSum += j
				cur.jitN++
			}
		}
		rRows.Close()
		if err := rRows.Err(); err != nil {
			return err
		}
		closeBucket()
	}
	// Older releases may have pruned the start of an already archived hour.
	stmt, err := tx.Prepare(`INSERT INTO rounds_hourly
	    (target_id,t,lo,p50,p90,p99,hi,p10,p25,p75,p95,loss_pct,bursts,n,jitter,max_loss,sent,jitter_n)
	    VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
 ON CONFLICT(target_id,t) DO UPDATE SET
 (lo,p50,p90,p99,hi,p10,p25,p75,p95,loss_pct,bursts,n,jitter,max_loss,sent,jitter_n) =
 (excluded.lo,excluded.p50,excluded.p90,excluded.p99,excluded.hi,excluded.p10,excluded.p25,excluded.p75,excluded.p95,excluded.loss_pct,excluded.bursts,excluded.n,excluded.jitter,excluded.max_loss,excluded.sent,excluded.jitter_n)
 WHERE excluded.n > COALESCE(rounds_hourly.n,0)
 AND excluded.sent >= COALESCE(rounds_hourly.sent,0)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, a := range out {
		loss := 0.0
		if a.sent > 0 {
			loss = 100 * float64(a.sent-a.recv) / float64(a.sent)
		}
		var jit any
		if a.jitN > 0 {
			jit = round2(a.jitSum / float64(a.jitN))
		}
		args := append([]any{a.id, a.t}, a.q...)
		args = append(args, loss, a.burst, a.n, jit, round2(a.maxLoss), a.sent, a.jitN)
		if _, err := stmt.Exec(args...); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM rounds WHERE target_id=? AND t<?`, id, cut); err != nil {
		return err
	}
	return tx.Commit()
}

// Retention deletes raw rounds past rawDays and hourly buckets past keepDays.
// Deletes are scoped by primary-key leading columns so SQLite uses B-tree range
// scans on WITHOUT ROWID tables instead of full table scans.
func (s *Store) Retention(now time.Time, rawDays, keepDays int) {
	if rawDays > 0 {
		cut := now.AddDate(0, 0, -rawDays).Unix() / bucketSec * bucketSec
		if err := s.archiveLocal(cut); err != nil {
			log.Printf("retention: archiving local rounds: %v", err)
		}
		s.retainNodeRounds(cut)
	}
	if keepDays > 0 {
		keepCut := now.AddDate(0, 0, -keepDays).Unix()
		var tids []int64
		if rows, err := s.db.Query(`SELECT DISTINCT target_id FROM rounds_hourly`); err == nil {
			for rows.Next() {
				var id int64
				if rows.Scan(&id) == nil {
					tids = append(tids, id)
				}
			}
			rows.Close()
		}
		for _, id := range tids {
			if _, err := s.db.Exec(`DELETE FROM rounds_hourly WHERE target_id = ? AND t < ?`, id, keepCut); err != nil {
				log.Printf("retention: hourly rounds target %d: %v", id, err)
			}
		}
		type nk struct {
			nodeID int64
			uid    string
		}
		var nks []nk
		if rows, err := s.db.Query(`SELECT DISTINCT node_id, target_uid FROM node_rounds_hourly`); err == nil {
			for rows.Next() {
				var k nk
				if rows.Scan(&k.nodeID, &k.uid) == nil {
					nks = append(nks, k)
				}
			}
			rows.Close()
		}
		for _, k := range nks {
			if _, err := s.db.Exec(`DELETE FROM node_rounds_hourly WHERE node_id = ? AND target_uid = ? AND t < ?`, k.nodeID, k.uid, keepCut); err != nil {
				log.Printf("retention: follower hourly rounds node %d: %v", k.nodeID, err)
			}
		}
	}
	s.reclaim()
}

// reclaim returns freed pages to the filesystem. SQLite keeps deleted space inside
// the file, so a host that once ran with a long window would stay at its high-water
// mark forever. incremental_vacuum barely moves in WAL mode, so this does a full
// VACUUM when there is real slack — a few MB, under a second, once a night.
func (s *Store) reclaim() {
	if _, err := s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		log.Printf("reclaim checkpoint: %v", err)
	}
	var freelist, pageSize int
	if err := s.db.QueryRow(`PRAGMA freelist_count`).Scan(&freelist); err != nil {
		return
	}
	s.db.QueryRow(`PRAGMA page_size`).Scan(&pageSize)
	if freelist*pageSize < 4<<20 { // under 4MB of slack: leave it alone
		return
	}
	if _, err := s.db.Exec(`VACUUM`); err != nil {
		log.Printf("reclaim vacuum: %v", err)
		return
	}
	// VACUUM rebuilds through the WAL; without a second checkpoint the main file
	// keeps its old size and nothing looks reclaimed.
	s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	log.Printf("reclaim: vacuumed, %d free pages returned to the filesystem", freelist)
}

// rollupPcts are the percentiles an hourly bucket keeps, in column order:
// lo,p50,p90,p99,hi (since 1.0) then p10,p25,p75,p95 (schema 4).
var rollupPcts = []float64{0, .5, .9, .99, 1, .1, .25, .75, .95}

// roundJitter is the mean absolute difference between consecutive replies of a
// round (RFC 3550's interarrival jitter without the smoothing). A round with
// fewer than two replies has none.
func roundJitter(ms []float64) (float64, bool) {
	if len(ms) < 2 {
		return 0, false
	}
	sum := 0.0
	for i := 1; i < len(ms); i++ {
		sum += math.Abs(ms[i] - ms[i-1])
	}
	return sum / float64(len(ms)-1), true
}

func round2(f float64) float64 { return float64(int(f*100+0.5)) / 100 }

type Stats struct {
	Rounds  int     `json:"rounds"`
	P50     float64 `json:"p50"`
	P90     float64 `json:"p90"`
	P99     float64 `json:"p99"`
	LossPct float64 `json:"loss_pct"`
	Bursts  int     `json:"bursts"`
	// ProbeErrors counts rounds that could not be measured at all; they are not in
	// Rounds or any other number here.
	ProbeErrors int `json:"probe_errors"`
}

func calcStats(rounds []Round) Stats {
	st := Stats{}
	var pool []float64
	sent, recv := 0, 0
	for _, r := range rounds {
		if r.S == 0 { // could not probe: counted apart, never as loss
			st.ProbeErrors++
			continue
		}
		st.Rounds++
		sent += r.S
		recv += r.R
		pool = append(pool, r.MS...)
		if r.B {
			st.Bursts++
		}
	}
	if sent > 0 {
		st.LossPct = 100 * float64(sent-recv) / float64(sent)
	}
	if len(pool) > 0 {
		sort.Float64s(pool)
		st.P50 = pct(pool, 50)
		st.P90 = pct(pool, 90)
		st.P99 = pct(pool, 99)
	}
	return st
}

// pct needs sorted input.
func pct(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(float64(len(sorted)-1) * p / 100)
	return sorted[idx]
}

// encodePhases is the stored form of an HTTP phase breakdown: its JSON,
// empty when the round has none.
func encodePhases(ph *HTTPPhases) string {
	if ph == nil {
		return ""
	}
	b, _ := json.Marshal(ph)
	return string(b)
}

func decodePhases(s string) *HTTPPhases {
	if s == "" {
		return nil
	}
	var ph HTTPPhases
	if json.Unmarshal([]byte(s), &ph) != nil {
		return nil
	}
	return &ph
}
