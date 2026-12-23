package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
)

// applyResult counts what one configuration changed on a follower.
type applyResult struct {
	Added, Updated, Removed int
	Conflicts               []syncConflict
	Skipped                 []syncSkip
}

type targetRow struct {
	id      int64
	uid     string
	name    string
	origin  string
	active  bool
	stopped bool
}

// applyLeaderConfig brings the synced targets in line with the leader's
// configuration, in one transaction. The rules (docs/CLUSTER.md):
//
//   - a target stopped here stays stopped;
//   - local targets are never read, changed or removed;
//   - a local target under a name the leader also uses wins; the leader's is
//     reported as a conflict and not probed here;
//   - a target whose uid this host already has (a copied database) is taken
//     over in place, history and all;
//   - a name that belongs to a deleted row reuses that row, so its history
//     resumes, as re-adding a name does on a single host;
//   - a synced target the leader no longer has stops being probed; its
//     history stays, and its stopped mark is cleared;
//   - every target passes the editor's validation; one that fails is skipped
//     with the reason and the rest still apply.
func (s *Store) applyLeaderConfig(cfg leaderConfig) (applyResult, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return applyResult{}, err
	}
	defer tx.Rollback()
	rows, err := loadTargetRows(tx)
	if err != nil {
		return applyResult{}, err
	}
	a := &syncApplier{tx: tx, rows: rows, byUID: map[string]*targetRow{}, byName: map[string]*targetRow{},
		want: map[string]bool{}, dropped: map[int64]bool{}, parked: map[*targetRow]string{}, res: applyResult{Conflicts: []syncConflict{}, Skipped: []syncSkip{}}}
	for _, r := range rows {
		a.byUID[r.uid], a.byName[r.name] = r, r
	}
	valid := a.validate(cfg.Targets)
	if err := a.dropActiveMissing(); err != nil {
		return a.res, err
	}
	if err := a.parkRenames(valid); err != nil {
		return a.res, err
	}
	for _, t := range valid {
		if err := a.apply(t); err != nil {
			return a.res, err
		}
	}
	if err := a.unpark(); err != nil {
		return a.res, err
	}
	if err := a.dropMissing(); err != nil {
		return a.res, err
	}
	if err := a.saveHeld(); err != nil {
		return a.res, err
	}
	if err := a.saveAppliedRevision(cfg.Revision); err != nil {
		return a.res, err
	}
	return a.res, tx.Commit()
}

// syncHeldKey names the settings row listing the uids of synced targets the
// leader still sends but a conflict keeps from running here. Reports list
// them (inactive) so the leader keeps their history: leaving them out of a
// complete snapshot would read as a deletion there.
const (
	syncHeldKey   = "cluster_sync_held"
	appliedRevKey = "cluster_applied_revision"
)

func (a *syncApplier) saveAppliedRevision(rev int64) error {
	_, err := a.tx.Exec(`INSERT INTO settings(k, v) VALUES(?, ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v`,
		appliedRevKey, strconv.FormatInt(rev, 10))
	return err
}

func (s *Store) appliedRevision() int64 {
	var v string
	if err := s.db.QueryRow(`SELECT v FROM settings WHERE k = ?`, appliedRevKey).Scan(&v); err != nil {
		return 0
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func (a *syncApplier) saveHeld() error {
	held := []string{}
	for _, c := range a.res.Conflicts {
		// conflict() has set the row inactive (in the database).
		if r := a.byUID[c.UID]; r != nil && r.origin == originSynced && !r.stopped {
			held = append(held, c.UID)
		}
	}
	if len(held) == 0 {
		_, err := a.tx.Exec(`DELETE FROM settings WHERE k = ?`, syncHeldKey)
		return err
	}
	b, err := json.Marshal(held)
	if err != nil {
		return err
	}
	_, err = a.tx.Exec(`INSERT INTO settings(k, v) VALUES(?, ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v`, syncHeldKey, string(b))
	return err
}

// syncApplier holds one applyLeaderConfig transaction and what it knows of
// the rows already here.
type syncApplier struct {
	tx            *sql.Tx
	rows          []*targetRow
	byUID, byName map[string]*targetRow
	want          map[string]bool       // uids the leader sends, after validation
	dropped       map[int64]bool        // rows deactivated by dropActiveMissing this batch
	parked        map[*targetRow]string // row -> name before parking
	res           applyResult
}

// validate keeps the targets that pass the editor's rules, once per uid, and
// records why the others were skipped.
func (a *syncApplier) validate(ws []wireTarget) []TargetCfg {
	var valid []TargetCfg
	for _, w := range ws {
		t := TargetCfg{UID: w.UID, Name: w.Name, Type: w.Type, Host: w.Host, Port: w.Port, Pace: w.Pace,
			IntervalSec: w.IntervalSec, Options: w.Options, Group: w.Group}
		why := ""
		switch {
		case !validUID(t.UID):
			why = "uid is not 32 hex digits"
		case a.want[t.UID]:
			why = "uid appears twice"
		default:
			if err := normalizeTarget(&t); err != nil {
				why = err.Error()
			}
		}
		if why != "" {
			a.res.Skipped = append(a.res.Skipped, syncSkip{UID: w.UID, Name: w.Name, Reason: why})
			continue
		}
		a.want[t.UID] = true
		valid = append(valid, t)
	}
	return valid
}

// parkRenames temporarily moves synced rows whose current name is wanted by
// another target in this batch, so chained or swapped renames (B->C, A->B)
// do not trigger false name conflicts or UNIQUE violations.
func (a *syncApplier) parkRenames(valid []TargetCfg) error {
	wantedNames := make(map[string]string, len(valid))
	for _, t := range valid {
		wantedNames[t.Name] = t.UID
	}
	for _, t := range valid {
		r := a.byUID[t.UID]
		// An inactive synced row in this batch is one a conflict set aside
		// last time; it moves too, or the name it holds blocks the target that
		// wants it until the leader changes something else.
		if r == nil || r.origin != originSynced || r.stopped || r.name == t.Name {
			continue
		}
		// Park whenever another target in this batch (existing or newly
		// added) wants r's old name and r's new name is not held by a local
		// or stopped target.
		holder, ok := wantedNames[r.name]
		if !ok || holder == t.UID {
			continue
		}
		if o := a.byName[t.Name]; o != nil && o != r && (o.stopped || (!a.want[o.uid] && !a.dropped[o.id] && (!o.active || o.origin != originSynced))) {
			continue
		}
		parked := "\x00park:" + r.uid
		if _, err := a.tx.Exec(`UPDATE targets SET name=? WHERE id=?`, parked, r.id); err != nil {
			return fmt.Errorf("%q: %w", r.name, err)
		}
		delete(a.byName, r.name)
		a.parked[r] = r.name
		r.name = parked
		a.byName[parked] = r
	}
	return nil
}

// unpark restores rows still holding a park name after the batch: their
// rename conflicted, and the temporary name must never be what is stored.
func (a *syncApplier) unpark() error {
	for r, orig := range a.parked {
		if len(r.name) < 6 || r.name[:6] != "\x00park:" {
			continue // renamed for real during apply
		}
		name, err := a.freeName(r, orig)
		if err != nil {
			return err
		}
		if _, err := a.tx.Exec(`UPDATE targets SET name=? WHERE id=?`, name, r.id); err != nil {
			return err
		}
		delete(a.byName, r.name)
		r.name = name
		a.byName[name] = r
	}
	return nil
}

// freeName is orig when no other row holds it, else a legal stand-in that
// stays recognisable (orig~uidprefix, then the uid); the next sync renames the
// row to what the leader wants once that name is free.
func (a *syncApplier) freeName(r *targetRow, orig string) (string, error) {
	short := []rune(orig)
	if len(short) > 55 {
		short = short[:55]
	}
	tag := r.uid
	if len(tag) > 8 {
		tag = tag[:8]
	}
	for _, n := range []string{orig, string(short) + "~" + tag, r.uid, fmt.Sprintf("synced-%d", r.id)} {
		if n == "" {
			continue
		}
		if h := a.byName[n]; h != nil && h != r {
			continue
		}
		var taken int
		if err := a.tx.QueryRow(`SELECT COUNT(*) FROM targets WHERE name = ? AND id <> ?`, n, r.id).Scan(&taken); err != nil {
			return "", err
		}
		if taken == 0 {
			return n, nil
		}
	}
	return "", fmt.Errorf("no free name for synced target %q", orig)
}

// apply places one target: on its own row (by uid), on a deleted row that
// has its name, or on a new row; or reports it as a conflict.
func (a *syncApplier) apply(t TargetCfg) error {
	r := a.byUID[t.UID]
	if r != nil && r.origin == originSynced && r.stopped {
		return nil // stopped here: the leader's changes wait until it is resumed
	}
	if o := a.byName[t.Name]; o != nil && o != r {
		if o.active || o.stopped || a.want[o.uid] || (r != nil && !a.dropped[o.id]) {
			return a.conflict(t, r, nameHolder(o, a.want[o.uid]))
		}
		if r == nil {
			r = o // a deleted row under this name: reuse it and its history
		} else {
			// A deleted row holds the name this target is renamed to:
			// park the deleted row's name so the rename can take it.
			parked := "\x00park:" + o.uid
			if _, err := a.tx.Exec(`UPDATE targets SET name=? WHERE id=?`, parked, o.id); err != nil {
				return fmt.Errorf("%q: %w", t.Name, err)
			}
			delete(a.byName, o.name)
			a.parked[o] = o.name
			o.name = parked
			a.byName[parked] = o
		}
	}
	if r == nil {
		res, err := a.tx.Exec(`INSERT INTO targets(uid,name,type,host,port,pace,interval_sec,options,grp,origin,active,stopped)
		                        VALUES(?,?,?,?,?,?,?,?,?,'synced',1,0)`,
			t.UID, t.Name, t.Type, t.Host, t.Port, t.Pace, t.IntervalSec, encodeOptions(t.Options), t.Group)
		if err != nil {
			return fmt.Errorf("%q: %w", t.Name, err)
		}
		id, _ := res.LastInsertId()
		nr := &targetRow{id: id, uid: t.UID, name: t.Name, origin: originSynced, active: true}
		a.rows = append(a.rows, nr)
		a.byUID[nr.uid], a.byName[nr.name] = nr, nr
		a.res.Added++
		return nil
	}
	delete(a.byName, r.name)
	delete(a.byUID, r.uid)
	if _, err := a.tx.Exec(`UPDATE targets SET uid=?,name=?,type=?,host=?,port=?,pace=?,interval_sec=?,options=?,grp=?,
	                          origin='synced',active=1,stopped=0 WHERE id=?`,
		t.UID, t.Name, t.Type, t.Host, t.Port, t.Pace, t.IntervalSec, encodeOptions(t.Options), t.Group, r.id); err != nil {
		return fmt.Errorf("%q: %w", t.Name, err)
	}
	r.uid, r.name, r.origin, r.active = t.UID, t.Name, originSynced, true
	a.byUID[r.uid], a.byName[r.name] = r, r
	a.res.Updated++
	return nil
}

// Kinds of name conflict, for clients that word them in their own language.
const (
	clashLocal   = "local"   // a local target has the name
	clashSynced  = "synced"  // another synced target has it
	clashStopped = "stopped" // a target stopped here has it
	clashDeleted = "deleted" // a deleted row has it, and this target has its own row
)

var clashReasons = map[string]string{
	clashLocal:   "a local target here has this name",
	clashSynced:  "another synced target here has this name",
	clashStopped: "the name belongs to a target stopped here",
	clashDeleted: "the name belongs to a deleted target here",
}

// nameHolder says what already holds a name the leader wants here.
func nameHolder(o *targetRow, wanted bool) string {
	switch {
	case o.stopped:
		return clashStopped
	case !o.active && !wanted:
		return clashDeleted
	case o.origin == originSynced || wanted:
		return clashSynced
	}
	return clashLocal
}

// conflict reports t and stops probing its own row, if it has one.
func (a *syncApplier) conflict(t TargetCfg, r *targetRow, kind string) error {
	a.res.Conflicts = append(a.res.Conflicts, syncConflict{UID: t.UID, Name: t.Name, Kind: kind, Reason: clashReasons[kind]})
	if r == nil || !r.active {
		return nil
	}
	_, err := a.tx.Exec(`UPDATE targets SET active = 0 WHERE id = ?`, r.id)
	return err
}

// dropActiveMissing deactivates active (non-stopped) synced targets the
// leader no longer sends before applying the batch, so a newly added target
// in the same sync can reuse the vacated name and its history without a
// false conflict. Stopped targets stay protected until dropMissing.
func (a *syncApplier) dropActiveMissing() error {
	for _, r := range a.rows {
		if r.origin != originSynced || a.want[r.uid] || !r.active || r.stopped {
			continue
		}
		if _, err := a.tx.Exec(`UPDATE targets SET active = 0 WHERE id = ?`, r.id); err != nil {
			return err
		}
		r.active = false
		a.dropped[r.id] = true
		a.res.Removed++
	}
	return nil
}

// dropMissing stops probing the synced targets the leader no longer sends.
func (a *syncApplier) dropMissing() error {
	for _, r := range a.rows {
		if r.origin != originSynced || a.want[r.uid] || (!r.active && !r.stopped) {
			continue
		}
		if _, err := a.tx.Exec(`UPDATE targets SET active = 0, stopped = 0 WHERE id = ?`, r.id); err != nil {
			return err
		}
		r.active, r.stopped = false, false
		a.res.Removed++
	}
	return nil
}

func loadTargetRows(tx *sql.Tx) ([]*targetRow, error) {
	rows, err := tx.Query(`SELECT id, uid, name, origin, active, stopped FROM targets`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*targetRow
	for rows.Next() {
		r := &targetRow{}
		if err := rows.Scan(&r.id, &r.uid, &r.name, &r.origin, &r.active, &r.stopped); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

var (
	errSynced     = errors.New("this target is synced from the cluster leader: change it there, or save it as a local target here and stop this one")
	errNotSynced  = errors.New("only targets synced from the leader can be stopped; delete a local target instead")
	errNotStopped = errors.New("this target is not stopped")
	errNameSynced = errors.New("name belongs to a synced target stopped here; resume it, or pick another name")
)

// StopTarget stops a synced target on this host only. The leader and the
// other followers go on probing it.
func (s *Store) StopTarget(id int64) error {
	res, err := s.db.Exec(`UPDATE targets SET stopped = 1, active = 0 WHERE id = ? AND active = 1 AND origin = 'synced'`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return s.whyNot(id, errNotSynced)
	}
	return nil
}

// ResumeTarget clears the stop and runs the target again at once, as it was
// when stopped. The next sync (requested right away) brings the leader's
// current version, or retires it if the leader dropped it. It is active from
// this moment so a report sent before that sync still lists it: a snapshot
// without it would tell the leader it was deleted, history included.
func (s *Store) ResumeTarget(id int64) error {
	res, err := s.db.Exec(`UPDATE targets SET stopped = 0, active = 1 WHERE id = ? AND stopped = 1`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var found int
		if s.db.QueryRow(`SELECT COUNT(*) FROM targets WHERE id = ?`, id).Scan(&found); found == 0 {
			return errNotFound
		}
		return errNotStopped
	}
	s.reconcile.Store(true)
	return nil
}

// whyNot explains a write that matched no row: missing, deleted, or of the
// other origin.
func (s *Store) whyNot(id int64, otherOrigin error) error {
	var origin string
	var active bool
	if err := s.db.QueryRow(`SELECT origin, active FROM targets WHERE id = ?`, id).Scan(&origin, &active); err != nil || !active {
		return errNotFound
	}
	return otherOrigin
}

// stoppedTarget is one row of the "stopped here" list.
type stoppedTarget struct {
	ID   int64  `json:"id"`
	UID  string `json:"uid"`
	Name string `json:"name"`
}

func (s *Store) stoppedTargets() ([]stoppedTarget, error) {
	rows, err := s.db.Query(`SELECT id, uid, name FROM targets WHERE origin = 'synced' AND stopped = 1 ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []stoppedTarget{}
	for rows.Next() {
		var t stoppedTarget
		if err := rows.Scan(&t.ID, &t.UID, &t.Name); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// leaveCluster ends a follower's membership. keep turns the synced targets
// into local ones (history kept, probing goes on); otherwise they stop being
// probed (history kept). The cluster file goes last, so a failure leaves the
// node a member and the command can simply run again.
func (s *Store) leaveCluster(keep bool) (int, error) {
	q := `UPDATE targets SET active = 0, stopped = 0 WHERE origin = 'synced'`
	if keep {
		// Active ones go on as local targets; stopped and dropped ones become
		// deleted local rows, whose history a re-added name picks up again.
		q = `UPDATE targets SET origin = 'local', stopped = 0 WHERE origin = 'synced'`
	}
	res, err := s.db.Exec(q)
	if err != nil {
		return 0, err
	}
	_, _ = s.db.Exec(`DELETE FROM settings WHERE k IN (?, ?)`, appliedRevKey, syncHeldKey)
	n, _ := res.RowsAffected()
	return int(n), nil
}
