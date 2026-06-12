package main

import (
	"database/sql"
	"io/fs"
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
PRAGMA user_version = 1;
`

func openStore(data string) (*store, error) {
	dir := filepath.Join(data, ".threecchi")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	// no WAL: single process, and WAL shm files misbehave on virtiofs mounts
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "threecchi.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	return &store{db: db, data: data}, nil
}

func (st *store) Close() error {
	return st.db.Close()
}

// reconcile prunes rows whose backing file is gone or changed, and clears
// upload temp files left behind by a crash. No hashing happens here.
func (st *store) reconcile() error {
	os.RemoveAll(filepath.Join(st.data, ".threecchi", "tmp"))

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
func (st *store) lookup(bucket, key string, fi fs.FileInfo) (objectMeta, bool) {
	var m objectMeta
	var size, mtime int64
	err := st.db.QueryRow(
		`SELECT size, mtime, etag, content_type, user_meta FROM objects WHERE bucket=? AND key=?`,
		bucket, key,
	).Scan(&size, &mtime, &m.etag, &m.contentType, &m.userMeta)
	if err != nil || size != fi.Size() || mtime != fi.ModTime().UnixNano() {
		return objectMeta{}, false
	}
	return m, true
}

func (st *store) upsert(bucket, key string, fi fs.FileInfo, m objectMeta) {
	_, err := st.db.Exec(`
		INSERT INTO objects (bucket, key, size, mtime, etag, content_type, user_meta)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (bucket, key) DO UPDATE SET
			size=excluded.size, mtime=excluded.mtime, etag=excluded.etag,
			content_type=excluded.content_type, user_meta=excluded.user_meta`,
		bucket, key, fi.Size(), fi.ModTime().UnixNano(), m.etag, m.contentType, m.userMeta)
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
