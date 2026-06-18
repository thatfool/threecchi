package store

import (
	"log"
	"os"
	"path/filepath"
	"time"
)

// UploadRow is a multipart upload's stored metadata.
type UploadRow struct {
	ID          string
	Bucket      string
	Key         string
	Initiated   time.Time
	ContentType string
	UserMeta    string
	SSE         string
	Tags        string
	ACL         string
}

// PartRow is one uploaded part's stored metadata.
type PartRow struct {
	Number int
	ETag   string
	Size   int64
}

func (st *Store) CreateUpload(id, bucket, key, contentType, userMeta, sse, tags, acl string) error {
	_, err := st.db.Exec(
		`INSERT INTO uploads (upload_id, bucket, key, initiated, content_type, user_meta, sse_algorithm, tags, acl) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, bucket, key, time.Now().UnixNano(), contentType, userMeta, sse, tags, acl)
	return err
}

func (st *Store) UploadInfo(id string) (UploadRow, bool) {
	var u UploadRow
	var initiated int64
	err := st.db.QueryRow(
		`SELECT upload_id, bucket, key, initiated, content_type, user_meta, sse_algorithm, tags, acl FROM uploads WHERE upload_id=?`,
		id,
	).Scan(&u.ID, &u.Bucket, &u.Key, &initiated, &u.ContentType, &u.UserMeta, &u.SSE, &u.Tags, &u.ACL)
	if err != nil {
		return UploadRow{}, false
	}
	u.Initiated = time.Unix(0, initiated)
	return u, true
}

func (st *Store) PutPart(uploadID string, partNumber int, etag string, size int64) {
	_, err := st.db.Exec(`
		INSERT INTO upload_parts (upload_id, part_number, etag, size) VALUES (?, ?, ?, ?)
		ON CONFLICT (upload_id, part_number) DO UPDATE SET etag=excluded.etag, size=excluded.size`,
		uploadID, partNumber, etag, size)
	if err != nil {
		log.Printf("store: PutPart %s/%d: %v", uploadID, partNumber, err)
	}
}

func (st *Store) PartsMap(uploadID string) map[int]PartRow {
	out := map[int]PartRow{}
	for _, p := range st.ListPartRows(uploadID) {
		out[p.Number] = p
	}
	return out
}

func (st *Store) ListPartRows(uploadID string) []PartRow {
	rows, err := st.db.Query(
		`SELECT part_number, etag, size FROM upload_parts WHERE upload_id=? ORDER BY part_number`, uploadID)
	if err != nil {
		log.Printf("store: ListPartRows %s: %v", uploadID, err)
		return nil
	}
	defer rows.Close()
	var out []PartRow
	for rows.Next() {
		var p PartRow
		if err := rows.Scan(&p.Number, &p.ETag, &p.Size); err != nil {
			return out
		}
		out = append(out, p)
	}
	return out
}

func (st *Store) ListUploadRows(bucket string) []UploadRow {
	rows, err := st.db.Query(
		`SELECT upload_id, key, initiated FROM uploads WHERE bucket=? ORDER BY key, initiated`, bucket)
	if err != nil {
		log.Printf("store: ListUploadRows %s: %v", bucket, err)
		return nil
	}
	defer rows.Close()
	var out []UploadRow
	for rows.Next() {
		var u UploadRow
		var initiated int64
		if err := rows.Scan(&u.ID, &u.Key, &initiated); err != nil {
			return out
		}
		u.Initiated = time.Unix(0, initiated)
		out = append(out, u)
	}
	return out
}

func (st *Store) DeleteUpload(uploadID string) {
	if _, err := st.db.Exec(`DELETE FROM upload_parts WHERE upload_id=?`, uploadID); err != nil {
		log.Printf("store: DeleteUpload parts %s: %v", uploadID, err)
	}
	if _, err := st.db.Exec(`DELETE FROM uploads WHERE upload_id=?`, uploadID); err != nil {
		log.Printf("store: DeleteUpload %s: %v", uploadID, err)
	}
}

// sweepOrphanUploads removes part directories whose upload row is gone
// (crash leftovers); valid in-progress uploads are preserved across restarts.
func (st *Store) sweepOrphanUploads() {
	root := filepath.Join(st.data, ".threecchi", "uploads")
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, ok := st.UploadInfo(e.Name()); !ok {
			os.RemoveAll(filepath.Join(root, e.Name()))
		}
	}
}
