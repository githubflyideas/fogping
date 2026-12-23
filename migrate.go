package main

import (
	"database/sql"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
)

// Schema versions. The database records the last migration applied in
// PRAGMA user_version; NewStore applies the ones after it, in order, each in
// its own transaction together with the version bump, so a crash leaves the
// database at one version or the next, never between.
//
// Migrations are only ever appended. Editing one that has shipped would leave
// databases that ran the old text different from new ones.
//
// A database newer than this build knows is refused rather than guessed at:
// running an old fogping on it could quietly drop what the newer one stores.
var migrations = []func(tx *sql.Tx) error{
	migrateV1,
	migrateV2,
	migrateV3,
	migrateV4,
	migrateV5,
	migrateV6,
	migrateV7,
	migrateV8,
	migrateV9,
	migrateV10,
	migrateV11,
}

func schemaVersion() int { return len(migrations) }

// migrateV1 is the baseline: the schema fogping 1.0 through 1.3 built with
// CREATE IF NOT EXISTS and column checks. 1.0.x rows (name only) come out
// inactive; re-adding the name in the web UI reactivates the row and its history. It is written so that it brings any
// of those databases, or an empty one, to the same state.
func migrateV1(tx *sql.Tx) error {
	if _, err := tx.Exec(`
CREATE TABLE IF NOT EXISTS targets (
  id   INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL UNIQUE
);

-- Raw rounds. Samples are a packed float32 blob: 4 bytes each, no parsing on read.
CREATE TABLE IF NOT EXISTS rounds (
  target_id INTEGER NOT NULL,
  t         INTEGER NOT NULL,
  sent      INTEGER NOT NULL,
  recv      INTEGER NOT NULL,
  samples   BLOB,
  burst     INTEGER NOT NULL DEFAULT 0,
  z         REAL    NOT NULL DEFAULT 0,
  PRIMARY KEY (target_id, t)
) WITHOUT ROWID;

-- Hourly rollup. Percentile columns are NULL for a bucket in which every packet was lost.
CREATE TABLE IF NOT EXISTS rounds_hourly (
  target_id INTEGER NOT NULL,
  t         INTEGER NOT NULL,
  lo REAL, p50 REAL, p90 REAL, p99 REAL, hi REAL,
  loss_pct REAL, bursts INTEGER, n INTEGER,
  PRIMARY KEY (target_id, t)
) WITHOUT ROWID;

DROP TABLE IF EXISTS rounds_daily;
`); err != nil {
		return err
	}
	have, err := columns(tx, "targets")
	if err != nil {
		return err
	}
	for _, col := range []struct{ name, def string }{
		{"type", "TEXT NOT NULL DEFAULT 'icmp'"},
		{"host", "TEXT NOT NULL DEFAULT ''"},
		{"port", "INTEGER NOT NULL DEFAULT 0"},
		{"pace", "TEXT NOT NULL DEFAULT ''"},
		{"interval_sec", "INTEGER NOT NULL DEFAULT 0"},
		{"active", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if have[col.name] {
			continue
		}
		if _, err := tx.Exec(`ALTER TABLE targets ADD COLUMN ` + col.name + ` ` + col.def); err != nil {
			return fmt.Errorf("targets.%s: %w", col.name, err)
		}
	}
	return nil
}

func columns(tx *sql.Tx, table string) (map[string]bool, error) {
	rows, err := tx.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	have := map[string]bool{}
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		have[name] = true
	}
	return have, rows.Err()
}

// migrate brings db to schemaVersion().
func migrate(db *sql.DB) error {
	var v int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	if v > schemaVersion() {
		return fmt.Errorf("database schema is version %d, this fogping knows up to %d: use a newer fogping", v, schemaVersion())
	}
	for i := v; i < schemaVersion(); i++ {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		if err := migrations[i](tx); err != nil {
			tx.Rollback()
			return fmt.Errorf("schema migration %d: %w", i+1, err)
		}
		if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, i+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		if v > 0 {
			log.Printf("storage: schema upgraded to version %d", i+1)
		}
	}
	return nil
}

// migrateV2 lets a round say why it could not be measured, so a failed probe is
// no longer stored as total loss.
func migrateV2(tx *sql.Tx) error {
	_, err := tx.Exec(`ALTER TABLE rounds ADD COLUMN err TEXT NOT NULL DEFAULT ''`)
	return err
}

// migrateV3 gives a target room for its prober's own options: canonical JSON,
// empty when it has none.
func migrateV3(tx *sql.Tx) error {
	_, err := tx.Exec(`ALTER TABLE targets ADD COLUMN options TEXT NOT NULL DEFAULT ''`)
	return err
}

// migrateV4 prepares targets for clusters and groups, and gives the hourly
// rollup the numbers the dashboard and the fog chart draw.
//
// targets:
//   - uid: a stable identity that survives export, import and copying the
//     database to another host. Every existing row gets one here.
//   - origin: "local" (added on this host) or "leader" (synced from a cluster
//     leader). Everything that exists today was added here.
//   - stopped: stopped on this host. Only synced targets use it; a local target
//     is deleted instead.
//   - grp: an optional group name for the dashboard ("group" is an SQL keyword).
//
// rounds_hourly: p10, p25, p75 and p95 percentiles, mean jitter and the worst
// single round's loss. Buckets rolled up before this version keep NULL there
// and readers fall back to the columns they had.
func migrateV4(tx *sql.Tx) error {
	for _, stmt := range []string{
		`ALTER TABLE targets ADD COLUMN uid TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE targets ADD COLUMN origin TEXT NOT NULL DEFAULT 'local'`,
		`ALTER TABLE targets ADD COLUMN stopped INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE targets ADD COLUMN grp TEXT NOT NULL DEFAULT ''`,
		`UPDATE targets SET uid = lower(hex(randomblob(16))) WHERE uid = ''`,
		`CREATE UNIQUE INDEX IF NOT EXISTS targets_uid ON targets(uid)`,
		`ALTER TABLE rounds_hourly ADD COLUMN p10 REAL`,
		`ALTER TABLE rounds_hourly ADD COLUMN p25 REAL`,
		`ALTER TABLE rounds_hourly ADD COLUMN p75 REAL`,
		`ALTER TABLE rounds_hourly ADD COLUMN p95 REAL`,
		`ALTER TABLE rounds_hourly ADD COLUMN jitter REAL`,
		`ALTER TABLE rounds_hourly ADD COLUMN max_loss REAL`,
	} {
		if _, err := tx.Exec(stmt); err != nil {
			return fmt.Errorf("%s: %w", stmt, err)
		}
	}
	return nil
}

// migrateV5 adds what a cluster leader keeps: the configuration revision and
// the follower nodes.
//
// The revision counts changes to the leader's own (local) targets. Triggers
// keep it, so no write path can forget to: the editor, an import and anything
// added later all bump it, and only when something a follower receives
// actually changed.
//
// A node's token is stored as its SHA-256 only; the token itself exists on the
// follower alone.
func migrateV5(tx *sql.Tx) error {
	const bump = `UPDATE cluster_meta SET v = v + 1 WHERE k = 'revision';`
	for _, stmt := range []string{
		`CREATE TABLE cluster_meta (k TEXT PRIMARY KEY, v INTEGER NOT NULL)`,
		`INSERT INTO cluster_meta(k, v) VALUES('revision', 1)`,
		`CREATE TABLE cluster_nodes (
		   id               INTEGER PRIMARY KEY AUTOINCREMENT,
		   name             TEXT    NOT NULL,
		   token_sha256     TEXT    NOT NULL UNIQUE,
		   created          INTEGER NOT NULL,
		   last_seen        INTEGER NOT NULL DEFAULT 0,
		   applied_revision INTEGER NOT NULL DEFAULT 0,
		   version          TEXT    NOT NULL DEFAULT '',
		   addr             TEXT    NOT NULL DEFAULT '',
		   revoked          INTEGER NOT NULL DEFAULT 0
		 )`,
		`CREATE TRIGGER targets_rev_insert AFTER INSERT ON targets
		   WHEN NEW.origin = 'local' AND NEW.active = 1
		 BEGIN ` + bump + ` END`,
		`CREATE TRIGGER targets_rev_update AFTER UPDATE ON targets
		   WHEN ((NEW.origin = 'local' AND NEW.active = 1) OR (OLD.origin = 'local' AND OLD.active = 1))
		   AND (NEW.uid IS NOT OLD.uid OR NEW.name IS NOT OLD.name OR NEW.type IS NOT OLD.type
		     OR NEW.host IS NOT OLD.host OR NEW.port IS NOT OLD.port OR NEW.pace IS NOT OLD.pace
		     OR NEW.interval_sec IS NOT OLD.interval_sec OR NEW.options IS NOT OLD.options
		     OR NEW.grp IS NOT OLD.grp OR NEW.active IS NOT OLD.active OR NEW.origin IS NOT OLD.origin)
		 BEGIN ` + bump + ` END`,
		`CREATE TRIGGER targets_rev_delete AFTER DELETE ON targets
		   WHEN OLD.origin = 'local' AND OLD.active = 1
		 BEGIN ` + bump + ` END`,
	} {
		if _, err := tx.Exec(stmt); err != nil {
			return fmt.Errorf("%s: %w", strings.Join(strings.Fields(stmt)[:3], " "), err)
		}
	}
	return nil
}

// migrateV6 adds settings: small values set from the web interface, such as
// the registered custom header and footer (branding.go).
func migrateV6(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE settings (k TEXT PRIMARY KEY, v TEXT NOT NULL)`)
	return err
}

// migrateV7 adds follower metric reporting: node_targets / node_rounds on the
// leader, last_report_at on cluster_nodes, and rounds.reported on the
// follower, which marks rounds already pushed to the leader (a flag, not a
// timestamp cursor, so same-second and late-flushed rounds are not skipped).
func migrateV7(tx *sql.Tx) error {
	for _, stmt := range []string{
		`ALTER TABLE cluster_nodes ADD COLUMN last_report_at INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE rounds ADD COLUMN reported INTEGER NOT NULL DEFAULT 0`,
		`CREATE INDEX rounds_unreported ON rounds(t, target_id) WHERE reported = 0`,
		`CREATE TABLE node_targets (
		   node_id      INTEGER NOT NULL,
		   uid          TEXT    NOT NULL,
		   name         TEXT    NOT NULL,
		   type         TEXT    NOT NULL DEFAULT 'icmp',
		   host         TEXT    NOT NULL DEFAULT '',
		   port         INTEGER NOT NULL DEFAULT 0,
		   interval_sec INTEGER NOT NULL DEFAULT 0,
		   pace         TEXT    NOT NULL DEFAULT '',
		   grp          TEXT    NOT NULL DEFAULT '',
		   origin       TEXT    NOT NULL DEFAULT 'synced',
		   last_t       INTEGER NOT NULL DEFAULT 0,
		   PRIMARY KEY (node_id, uid)
		 ) WITHOUT ROWID`,
		`CREATE TABLE node_rounds (
		   node_id    INTEGER NOT NULL,
		   target_uid TEXT    NOT NULL,
		   t          INTEGER NOT NULL,
		   sent       INTEGER NOT NULL,
		   recv       INTEGER NOT NULL,
		   samples    BLOB,
		   burst      INTEGER NOT NULL DEFAULT 0,
		   z          REAL    NOT NULL DEFAULT 0,
		   err        TEXT    NOT NULL DEFAULT '',
		   PRIMARY KEY (node_id, target_uid, t)
		 ) WITHOUT ROWID`,
	} {
		if _, err := tx.Exec(stmt); err != nil {
			return fmt.Errorf("migrateV7: %w", err)
		}
	}
	return nil
}

// migrateV10 adds node_targets.active: a follower reports stopped targets
// in its snapshot with active=0 so the leader keeps their history; only a
// target absent from the snapshot was truly deleted.
func migrateV10(tx *sql.Tx) error {
	_, err := tx.Exec(`ALTER TABLE node_targets ADD COLUMN active INTEGER NOT NULL DEFAULT 1`)
	return err
}

// backupBeforeUpgrade copies the database before a schema upgrade. An upgraded
// database cannot be opened by an older fogping, so without a copy there is no way
// back. VACUUM INTO writes a consistent, compact copy even while WAL holds recent
// writes. The copy is named after the version it holds: fogping.db.bak-v2.
//
// A fresh database (version 0, nothing in it yet) and one that is already current
// need no copy. If the copy cannot be made the upgrade does not happen: the data
// matters more than starting this time, and the message says what to do.
func backupBeforeUpgrade(db *sql.DB, dir string) error {
	var v int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	if v >= schemaVersion() {
		return nil
	}
	if v == 0 {
		// A fresh database has no tables yet; a pre-1.4 database has user_version=0
		// with existing tables and still needs a backup before upgrading.
		var tables int
		if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='targets'`).Scan(&tables); err != nil || tables == 0 {
			return err
		}
	}
	path := filepath.Join(dir, fmt.Sprintf("fogping.db.bak-v%d", v))
	if _, err := os.Stat(path); err == nil {
		// A copy of this version already exists (an earlier upgrade attempt that
		// did not finish). Keep it: it is the older, untouched one.
		log.Printf("storage: backup %s already exists; keeping it", path)
		return nil
	}
	tmp := path + ".tmp"
	os.Remove(tmp)
	if _, err := db.Exec(`VACUUM INTO ?`, tmp); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("could not back up the database before upgrading it from schema %d to %d: %v\n"+
			"  nothing was changed; free some disk space in %s and start again", v, schemaVersion(), err, dir)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("could not finalize database backup %s: %v", path, err)
	}
	os.Chmod(path, 0o600)
	log.Printf("storage: backed up the database before upgrading it (schema %d to %d): %s", v, schemaVersion(), path)
	return nil
}

// migrateV8 stores the packets sent and the rounds with a jitter value in each
// hourly bucket, so means over buckets weight loss by packets and jitter by
// rounds. Buckets written before it hold NULL: the UI marks those as estimates.
func migrateV8(tx *sql.Tx) error {
	_, err := tx.Exec(`ALTER TABLE rounds_hourly ADD COLUMN sent INTEGER;
ALTER TABLE rounds_hourly ADD COLUMN jitter_n INTEGER;`)
	return err
}

// migrateV9 keeps a follower's history past the raw window: its rounds are
// rolled into hourly buckets just before retention deletes them.
func migrateV9(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE node_rounds_hourly (
	   node_id    INTEGER NOT NULL,
	   target_uid TEXT    NOT NULL,
	   t          INTEGER NOT NULL,
	   bucket     TEXT    NOT NULL,
	   PRIMARY KEY (node_id, target_uid, t)
	 ) WITHOUT ROWID`)
	return err
}

// migrateV11 stores an HTTP round's certificate expiry and phase breakdown
// with the round, so series answers keep them after a restart (before they
// lived only in the in-memory ring). phases is the HTTPPhases JSON, empty
// for non-HTTP rounds.
func migrateV11(tx *sql.Tx) error {
	for _, stmt := range []string{
		`ALTER TABLE rounds ADD COLUMN cert INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE rounds ADD COLUMN phases TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE node_rounds ADD COLUMN cert INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE node_rounds ADD COLUMN phases TEXT NOT NULL DEFAULT ''`,
	} {
		if _, err := tx.Exec(stmt); err != nil {
			return fmt.Errorf("migrateV11: %w", err)
		}
	}
	return nil
}
