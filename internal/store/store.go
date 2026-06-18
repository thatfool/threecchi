package store

import (
	"database/sql"
	"log"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

// DefaultRegion is the region reported when none is configured.
const DefaultRegion = "us-east-1"

// two databases live under .threecchi/. db is a disposable cache (objects and
// in-flight uploads) that Reconcile can rebuild from the filesystem; state
// holds the authoritative config and credentials that nothing else can
// regenerate. Splitting them lets the cache be lost or rebuilt without taking
// the irreplaceable rows with it, and lets each pick its own durability.
type Store struct {
	db    *sql.DB // cache: objects, uploads, upload_parts
	state *sql.DB // authoritative: config, api_keys
	data  string
}

type ObjectMeta struct {
	Etag        string
	ContentType string
	UserMeta    string // JSON-encoded x-amz-meta-* map, phase 4d
	SSE         string // requested x-amz-server-side-encryption; only set in -fake-sse mode (we never encrypt)
	Tags        string // JSON-encoded object tag map; cache-fragile like UserMeta
	// ACL is the canned object ACL: "" (private) or "public-read", the latter
	// allowing unsigned GET/HEAD. Not reconstructable from the file, so it is
	// cache-fragile like Tags and fails closed to private on a cache rebuild.
	ACL string
}

// cacheSchema holds rows that Reconcile can regenerate from the filesystem.
const cacheSchema = `
CREATE TABLE IF NOT EXISTS objects (
	bucket       TEXT    NOT NULL,
	key          TEXT    NOT NULL,
	size         INTEGER NOT NULL,
	mtime        INTEGER NOT NULL,
	etag          TEXT    NOT NULL DEFAULT '',
	content_type  TEXT    NOT NULL DEFAULT '',
	user_meta     TEXT    NOT NULL DEFAULT '',
	sse_algorithm TEXT    NOT NULL DEFAULT '',
	tags          TEXT    NOT NULL DEFAULT '',
	acl           TEXT    NOT NULL DEFAULT '',
	PRIMARY KEY (bucket, key)
);
CREATE TABLE IF NOT EXISTS uploads (
	upload_id     TEXT    PRIMARY KEY,
	bucket        TEXT    NOT NULL,
	key           TEXT    NOT NULL,
	initiated     INTEGER NOT NULL,
	content_type  TEXT    NOT NULL DEFAULT '',
	user_meta     TEXT    NOT NULL DEFAULT '',
	sse_algorithm TEXT    NOT NULL DEFAULT '',
	tags          TEXT    NOT NULL DEFAULT '',
	acl           TEXT    NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS upload_parts (
	upload_id   TEXT    NOT NULL,
	part_number INTEGER NOT NULL,
	etag        TEXT    NOT NULL,
	size        INTEGER NOT NULL,
	PRIMARY KEY (upload_id, part_number)
);
PRAGMA user_version = 1;
`

// stateSchema holds authoritative config and credentials. Kept apart so it can
// be synced durably and never thrown away with the cache.
const stateSchema = `
CREATE TABLE IF NOT EXISTS config (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS api_keys (
	access_key_id  TEXT PRIMARY KEY,
	secret_key     TEXT    NOT NULL,
	read_patterns  TEXT    NOT NULL DEFAULT '[]',
	write_patterns TEXT    NOT NULL DEFAULT '[]',
	created        INTEGER NOT NULL
);
PRAGMA user_version = 1;
`

func Open(data string) (*Store, error) {
	dir := filepath.Join(data, ".threecchi")
	// 0700: the db holds API key secrets, keep it off other users.
	// Chmod too, in case the dir predates this and was created 0755.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, err
	}
	// no WAL: single process, and WAL shm files misbehave on virtiofs mounts.
	// Disposable cache: NORMAL skips the per-write fsync, matching the no-fsync
	// stance on object data; a lost row is recomputed from the file it tracks.
	cachePath := filepath.Join(dir, "threecchi.db")
	db, err := sql.Open("sqlite", "file:"+cachePath+"?_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(cacheSchema); err != nil {
		db.Close()
		return nil, err
	}
	// additive cache columns absent from older databases (CREATE TABLE IF NOT
	// EXISTS will not add them); the cache is regenerable, so this is safe
	for _, c := range []struct{ table, column string }{
		{"objects", "sse_algorithm"},
		{"uploads", "sse_algorithm"},
		{"objects", "tags"},
		{"uploads", "tags"},
		{"objects", "acl"},
		{"uploads", "acl"},
	} {
		if err := addColumnIfMissing(db, c.table, c.column, "TEXT NOT NULL DEFAULT ''"); err != nil {
			db.Close()
			return nil, err
		}
	}
	// Authoritative state: FULL so credentials and config survive a crash, the
	// one thing the filesystem cannot rebuild. Writes here are rare (CLI only).
	statePath := filepath.Join(dir, "state.db")
	state, err := sql.Open("sqlite", "file:"+statePath+"?_pragma=busy_timeout(5000)&_pragma=synchronous(FULL)")
	if err != nil {
		db.Close()
		return nil, err
	}
	if _, err := state.Exec(stateSchema); err != nil {
		db.Close()
		state.Close()
		return nil, err
	}
	// the schema execs created the files; state holds secrets, the cache holds
	// them until migration purges them, so keep both off other users
	for _, p := range []string{cachePath, statePath} {
		if err := os.Chmod(p, 0o600); err != nil {
			db.Close()
			state.Close()
			return nil, err
		}
	}
	st := &Store{db: db, state: state, data: data}
	if err := st.migrateLegacyState(cachePath); err != nil {
		db.Close()
		state.Close()
		return nil, err
	}
	return st, nil
}

func (st *Store) Close() error {
	err := st.db.Close()
	if serr := st.state.Close(); err == nil {
		err = serr
	}
	return err
}

// migrateLegacyState moves config and api_keys from the pre-split combined
// database into state.db, then drops them from the cache so secrets stop
// lingering there. Runs once: the drop removes the source tables. A fresh
// install has no such tables, so this is a no-op there.
func (st *Store) migrateLegacyState(cachePath string) error {
	if _, err := st.state.Exec(`ATTACH DATABASE ? AS legacy`, cachePath); err != nil {
		return err
	}
	migrated := false
	for _, tbl := range []string{"config", "api_keys"} { // fixed names, safe to interpolate
		var name string
		if err := st.state.QueryRow(
			`SELECT name FROM legacy.sqlite_master WHERE type='table' AND name=?`, tbl).Scan(&name); err != nil {
			continue // absent in the cache db: nothing to migrate
		}
		if _, err := st.state.Exec(`INSERT OR IGNORE INTO ` + tbl + ` SELECT * FROM legacy.` + tbl); err != nil {
			st.state.Exec(`DETACH DATABASE legacy`)
			return err
		}
		migrated = true
	}
	if _, err := st.state.Exec(`DETACH DATABASE legacy`); err != nil {
		return err
	}
	if !migrated {
		return nil
	}
	if _, err := st.db.Exec(`DROP TABLE IF EXISTS config`); err != nil {
		return err
	}
	if _, err := st.db.Exec(`DROP TABLE IF EXISTS api_keys`); err != nil {
		return err
	}
	// reclaim the freed pages so dropped secret bytes don't survive; hygiene only
	if _, err := st.db.Exec(`VACUUM`); err != nil {
		log.Printf("store: vacuum after legacy migration: %v", err)
	}
	return nil
}

// Reconcile prunes rows whose backing file is gone or changed, clears upload
// temp files left behind by a crash, and removes part directories with no
// matching upload row. No hashing happens here.
func (st *Store) Reconcile() error {
	os.RemoveAll(filepath.Join(st.data, ".threecchi", "tmp"))
	st.sweepOrphanUploads()

	rows, err := st.db.Query(`SELECT bucket, key, size, mtime FROM objects`)
	if err != nil {
		return err
	}
	type rowKey struct{ bucket, key string }
	var stale []rowKey
	for rows.Next() {
		var rk rowKey
		var size, mtime int64
		if err := rows.Scan(&rk.bucket, &rk.key, &size, &mtime); err != nil {
			rows.Close()
			return err
		}
		path := filepath.Join(st.data, rk.bucket, filepath.FromSlash(strings.TrimSuffix(rk.key, "/")))
		fi, err := os.Stat(path)
		switch {
		case strings.HasSuffix(rk.key, "/"):
			// marker rows: a directory's mtime changes with its children,
			// so existence is the only staleness signal
			if err != nil || !fi.IsDir() {
				stale = append(stale, rk)
			}
		case err != nil || !fi.Mode().IsRegular() || fi.Size() != size || fi.ModTime().UnixNano() != mtime:
			stale = append(stale, rk)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	for _, rk := range stale {
		if _, err := st.db.Exec(`DELETE FROM objects WHERE bucket=? AND key=?`, rk.bucket, rk.key); err != nil {
			return err
		}
	}
	return nil
}

// addColumnIfMissing applies an additive schema change idempotently: it adds
// the column only when the table lacks it, so older databases gain it while
// fresh ones (which already have it from cacheSchema) are left untouched.
func addColumnIfMissing(db *sql.DB, table, column, decl string) error {
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notnull, pk int
		var name, ctype string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return err
		}
		if name == column {
			return nil // already present
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = db.Exec("ALTER TABLE " + table + " ADD COLUMN " + column + " " + decl)
	return err
}

// Lookup returns the metadata row only if it is fresh for the given file.
func (st *Store) Lookup(bucket, key string, size, mtime int64) (ObjectMeta, bool) {
	var m ObjectMeta
	var rowSize, rowMtime int64
	err := st.db.QueryRow(
		`SELECT size, mtime, etag, content_type, user_meta, sse_algorithm, tags, acl FROM objects WHERE bucket=? AND key=?`,
		bucket, key,
	).Scan(&rowSize, &rowMtime, &m.Etag, &m.ContentType, &m.UserMeta, &m.SSE, &m.Tags, &m.ACL)
	if err != nil || rowSize != size || rowMtime != mtime {
		return ObjectMeta{}, false
	}
	return m, true
}

func (st *Store) Upsert(bucket, key string, size, mtime int64, m ObjectMeta) {
	_, err := st.db.Exec(`
		INSERT INTO objects (bucket, key, size, mtime, etag, content_type, user_meta, sse_algorithm, tags, acl)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (bucket, key) DO UPDATE SET
			size=excluded.size, mtime=excluded.mtime, etag=excluded.etag,
			content_type=excluded.content_type, user_meta=excluded.user_meta,
			sse_algorithm=excluded.sse_algorithm, tags=excluded.tags, acl=excluded.acl`,
		bucket, key, size, mtime, m.Etag, m.ContentType, m.UserMeta, m.SSE, m.Tags, m.ACL)
	if err != nil {
		log.Printf("store: upsert %s/%s: %v", bucket, key, err)
	}
}

func (st *Store) Invalidate(bucket, key string) {
	if _, err := st.db.Exec(`DELETE FROM objects WHERE bucket=? AND key=?`, bucket, key); err != nil {
		log.Printf("store: invalidate %s/%s: %v", bucket, key, err)
	}
}

func (st *Store) InvalidateBucket(bucket string) {
	if _, err := st.db.Exec(`DELETE FROM objects WHERE bucket=?`, bucket); err != nil {
		log.Printf("store: invalidate bucket %s: %v", bucket, err)
	}
}
