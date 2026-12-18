package main

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/mattn/go-sqlite3"
)

// Targets live in the same table that already maps names to ids for the rounds.
// A row is either active (probed, shown) or inactive: a deleted target whose
// history is kept until retention ages it out. Re-adding the same name reactivates
// the row, so its history resumes.

var (
	errNotFound  = errors.New("target not found")
	errNameTaken = errors.New("a target with this name already exists")
	// Deleted rows keep their name so re-adding it restores history; renaming onto
	// one would silently merge two histories, so that path is refused.
	errNameDeleted = errors.New("name belongs to a deleted target — add it as a new target to restore its history")
)

func (s *Store) ActiveTargets() ([]TargetCfg, error) {
	rows, err := s.db.Query(`SELECT id,uid,name,type,host,port,pace,interval_sec,options,grp,origin
	                           FROM targets WHERE active=1 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TargetCfg
	for rows.Next() {
		var t TargetCfg
		var opts string
		if err := rows.Scan(&t.ID, &t.UID, &t.Name, &t.Type, &t.Host, &t.Port, &t.Pace, &t.IntervalSec, &opts, &t.Group, &t.Origin); err != nil {
			return nil, err
		}
		t.Options = decodeOptions(opts)
		out = append(out, t)
	}
	return out, rows.Err()
}

// TargetRows counts every row, active or not — zero means a brand-new database.
func (s *Store) TargetRows() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM targets`).Scan(&n)
	return n, err
}

// newUID is the SQL for a fresh target identity: 32 hex digits, the same shape
// migration 4 gave every row that existed before it.
const newUID = `lower(hex(randomblob(16)))`

// upsertTarget inserts a target, or reactivates a deleted one of the same name.
// A reactivated row keeps its uid: it is the same target coming back. The first
// parameter is a uid to give a new row (an import that carries one); empty asks
// for a fresh one. Whatever is written here is local: a deleted synced row
// reused by name becomes this host's own. Callers add the WHERE that limits it
// to rows that may be reused (reuseWhere).
const upsertTarget = `INSERT INTO targets(uid,name,type,host,port,pace,interval_sec,options,grp,active)
VALUES(COALESCE(NULLIF(?,''),` + newUID + `),?,?,?,?,?,?,?,?,1)
ON CONFLICT(name) DO UPDATE SET type=excluded.type, host=excluded.host, port=excluded.port,
  pace=excluded.pace, interval_sec=excluded.interval_sec, options=excluded.options, grp=excluded.grp,
  origin='local', active=1`

// reuseWhere: only a deleted row may be reused, and not one stopped on this
// follower (that one is still the leader's, waiting to be resumed).
const reuseWhere = ` WHERE targets.active=0 AND targets.stopped=0`

// nameRefusal tells why a name could not be (re)used.
func (s *Store) nameRefusal(q interface {
	QueryRow(string, ...any) *sql.Row
}, name string) error {
	var stopped bool
	if q.QueryRow(`SELECT stopped FROM targets WHERE name=?`, name).Scan(&stopped); stopped {
		return errNameSynced
	}
	return errNameTaken
}

func upsertArgs(uid string, t TargetCfg) []any {
	return []any{uid, t.Name, t.Type, t.Host, t.Port, t.Pace, t.IntervalSec, encodeOptions(t.Options), t.Group}
}

// CreateTarget adds a target, or reactivates a deleted one of the same name. It
// refuses to overwrite an active target: that's what UpdateTarget is for.
func (s *Store) CreateTarget(t TargetCfg) (TargetCfg, error) {
	res, err := s.db.Exec(upsertTarget+reuseWhere, upsertArgs("", t)...)
	if err != nil {
		return t, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return t, s.nameRefusal(s.db, t.Name)
	}
	t.Origin = originLocal
	err = s.db.QueryRow(`SELECT id, uid FROM targets WHERE name=?`, t.Name).Scan(&t.ID, &t.UID)
	return t, err
}

// UpdateTarget rewrites an active local target by id. Renames keep the id, so
// they keep history. A synced target is the leader's to change.
func (s *Store) UpdateTarget(t TargetCfg) (TargetCfg, error) {
	res, err := s.db.Exec(`UPDATE targets SET name=?,type=?,host=?,port=?,pace=?,interval_sec=?,options=?,grp=?
	                        WHERE id=? AND active=1 AND origin='local'`,
		t.Name, t.Type, t.Host, t.Port, t.Pace, t.IntervalSec, encodeOptions(t.Options), t.Group, t.ID)
	var se sqlite3.Error
	if errors.As(err, &se) && se.ExtendedCode == sqlite3.ErrConstraintUnique {
		var active, stopped bool
		s.db.QueryRow(`SELECT active, stopped FROM targets WHERE name=?`, t.Name).Scan(&active, &stopped)
		if active {
			return t, errNameTaken
		}
		if stopped {
			return t, errNameSynced
		}
		return t, errNameDeleted
	}
	if err != nil {
		return t, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return t, s.whyNot(t.ID, errSynced)
	}
	s.reconcile.Store(true)
	t.Origin = originLocal
	err = s.db.QueryRow(`SELECT uid FROM targets WHERE id=?`, t.ID).Scan(&t.UID)
	return t, err
}

// DeactivateTarget deletes a local target: it stops probing and its rounds
// stay until retention removes them. A synced target is stopped instead.
func (s *Store) DeactivateTarget(id int64) error {
	res, err := s.db.Exec(`UPDATE targets SET active=0 WHERE id=? AND active=1 AND origin='local'`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return s.whyNot(id, errSynced)
	}
	s.reconcile.Store(true)
	return nil
}

// TargetNames maps every known name to whether it is currently held (active or
// stopped synced). Import previews use it to tell "already there" from
// "deleted, will be restored".
func (s *Store) TargetNames() (map[string]bool, error) {
	rows, err := s.db.Query(`SELECT name, active OR stopped FROM targets`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		var active bool
		if err := rows.Scan(&name, &active); err != nil {
			return nil, err
		}
		out[name] = active
	}
	return out, rows.Err()
}

// ImportTargets adds a batch in one transaction, with exactly CreateTarget's rule
// per row: a new name is inserted, a deleted name is reactivated (history comes
// back), an active name is refused. Any refusal or error rolls the whole batch
// back, so an import is never half-applied.
func (s *Store) ImportTargets(ts []TargetCfg) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() // no-op after Commit
	for _, t := range ts {
		// A uid from the file is kept only when no row here has it already: two
		// rows with one identity would be the same target twice.
		uid := t.UID
		if uid != "" {
			var n int
			if err := tx.QueryRow(`SELECT COUNT(*) FROM targets WHERE uid=?`, uid).Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				uid = ""
			}
		}
		res, err := tx.Exec(upsertTarget+reuseWhere, upsertArgs(uid, t)...)
		if err != nil {
			return fmt.Errorf("%q: %w", t.Name, err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("%q: %w", t.Name, s.nameRefusal(tx, t.Name))
		}
	}
	return tx.Commit()
}
