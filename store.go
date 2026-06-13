package main

import (
	"database/sql"
	"log"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

// store holds object metadata that the filesystem cannot express. The
// filesystem stays the source of truth: rows are an overlay, validated
// against size+mtime and discarded when stale.
type store struct {
	db   *sql.DB
	data string
}

type objectMeta struct {
	etag        string
	contentType string
	userMeta    string // JSON-encoded x-amz-meta-* map, phase 4d
}

const schema = `
CREATE TABLE IF NOT EXISTS objects (
	bucket       TEXT    NOT NULL,
	key          TEXT    NOT NULL,
	size         INTEGER NOT NULL,
	mtime        INTEGER NOT NULL,
	etag         TEXT    NOT NULL DEFAULT '',
	content_type TEXT    NOT NULL DEFAULT '',
	user_meta    TEXT    NOT NULL DEFAULT '',
	PRIMARY KEY (bucket, key)
);
CREATE TABLE IF NOT EXISTS uploads (
	upload_id    TEXT    PRIMARY KEY,
	bucket       TEXT    NOT NULL,
	key          TEXT    NOT NULL,
	initiated    INTEGER NOT NULL,
	content_type TEXT    NOT NULL DEFAULT '',
	user_meta    TEXT    NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS upload_parts (
	upload_id   TEXT    NOT NULL,
	part_number INTEGER NOT NULL,
	etag        TEXT    NOT NULL,
	size        INTEGER NOT NULL,
	PRIMARY KEY (upload_id, part_number)
);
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
PRAGMA user_version = 3;
`

func openStore(data string) (*store, error) {
	dir := filepath.Join(data, ".threecchi")
	// 0700: the db holds API key secrets, keep it off other users.
	// Chmod too, in case the dir predates this and was created 0755.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, err
	}
	// no WAL: single process, and WAL shm files misbehave on virtiofs mounts
	dbPath := filepath.Join(dir, "threecchi.db")
	db, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	// the schema exec created the file; restrict it to the owner
	if err := os.Chmod(dbPath, 0o600); err != nil {
		db.Close()
		return nil, err
	}
	return &store{db: db, data: data}, nil
}

func (st *store) Close() error {
	return st.db.Close()
}

// reconcile prunes rows whose backing file is gone or changed, clears upload
// temp files left behind by a crash, and removes part directories with no
// matching upload row. No hashing happens here.
func (st *store) reconcile() error {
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

// lookup returns the metadata row only if it is fresh for the given file.
func (st *store) lookup(bucket, key string, size, mtime int64) (objectMeta, bool) {
	var m objectMeta
	var rowSize, rowMtime int64
	err := st.db.QueryRow(
		`SELECT size, mtime, etag, content_type, user_meta FROM objects WHERE bucket=? AND key=?`,
		bucket, key,
	).Scan(&rowSize, &rowMtime, &m.etag, &m.contentType, &m.userMeta)
	if err != nil || rowSize != size || rowMtime != mtime {
		return objectMeta{}, false
	}
	return m, true
}

func (st *store) upsert(bucket, key string, size, mtime int64, m objectMeta) {
	_, err := st.db.Exec(`
		INSERT INTO objects (bucket, key, size, mtime, etag, content_type, user_meta)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (bucket, key) DO UPDATE SET
			size=excluded.size, mtime=excluded.mtime, etag=excluded.etag,
			content_type=excluded.content_type, user_meta=excluded.user_meta`,
		bucket, key, size, mtime, m.etag, m.contentType, m.userMeta)
	if err != nil {
		log.Printf("store: upsert %s/%s: %v", bucket, key, err)
	}
}

func (st *store) invalidate(bucket, key string) {
	if _, err := st.db.Exec(`DELETE FROM objects WHERE bucket=? AND key=?`, bucket, key); err != nil {
		log.Printf("store: invalidate %s/%s: %v", bucket, key, err)
	}
}

func (st *store) invalidateBucket(bucket string) {
	if _, err := st.db.Exec(`DELETE FROM objects WHERE bucket=?`, bucket); err != nil {
		log.Printf("store: invalidate bucket %s: %v", bucket, err)
	}
}
