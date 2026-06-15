package main

import (
	"log"
	"os"
	"path/filepath"
	"time"
)

func (st *store) createUpload(id, bucket, key, contentType, userMeta, sse string) error {
	_, err := st.db.Exec(
		`INSERT INTO uploads (upload_id, bucket, key, initiated, content_type, user_meta, sse_algorithm) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		id, bucket, key, time.Now().UnixNano(), contentType, userMeta, sse)
	return err
}

func (st *store) uploadInfo(id string) (uploadRow, bool) {
	var u uploadRow
	var initiated int64
	err := st.db.QueryRow(
		`SELECT upload_id, bucket, key, initiated, content_type, user_meta, sse_algorithm FROM uploads WHERE upload_id=?`,
		id,
	).Scan(&u.id, &u.bucket, &u.key, &initiated, &u.contentType, &u.userMeta, &u.sse)
	if err != nil {
		return uploadRow{}, false
	}
	u.initiated = time.Unix(0, initiated)
	return u, true
}

func (st *store) putPart(uploadID string, partNumber int, etag string, size int64) {
	_, err := st.db.Exec(`
		INSERT INTO upload_parts (upload_id, part_number, etag, size) VALUES (?, ?, ?, ?)
		ON CONFLICT (upload_id, part_number) DO UPDATE SET etag=excluded.etag, size=excluded.size`,
		uploadID, partNumber, etag, size)
	if err != nil {
		log.Printf("store: putPart %s/%d: %v", uploadID, partNumber, err)
	}
}

func (st *store) partsMap(uploadID string) map[int]partRow {
	out := map[int]partRow{}
	for _, p := range st.listPartRows(uploadID) {
		out[p.number] = p
	}
	return out
}

func (st *store) listPartRows(uploadID string) []partRow {
	rows, err := st.db.Query(
		`SELECT part_number, etag, size FROM upload_parts WHERE upload_id=? ORDER BY part_number`, uploadID)
	if err != nil {
		log.Printf("store: listPartRows %s: %v", uploadID, err)
		return nil
	}
	defer rows.Close()
	var out []partRow
	for rows.Next() {
		var p partRow
		if err := rows.Scan(&p.number, &p.etag, &p.size); err != nil {
			return out
		}
		out = append(out, p)
	}
	return out
}

func (st *store) listUploadRows(bucket string) []uploadRow {
	rows, err := st.db.Query(
		`SELECT upload_id, key, initiated FROM uploads WHERE bucket=? ORDER BY key, initiated`, bucket)
	if err != nil {
		log.Printf("store: listUploadRows %s: %v", bucket, err)
		return nil
	}
	defer rows.Close()
	var out []uploadRow
	for rows.Next() {
		var u uploadRow
		var initiated int64
		if err := rows.Scan(&u.id, &u.key, &initiated); err != nil {
			return out
		}
		u.initiated = time.Unix(0, initiated)
		out = append(out, u)
	}
	return out
}

func (st *store) deleteUpload(uploadID string) {
	if _, err := st.db.Exec(`DELETE FROM upload_parts WHERE upload_id=?`, uploadID); err != nil {
		log.Printf("store: deleteUpload parts %s: %v", uploadID, err)
	}
	if _, err := st.db.Exec(`DELETE FROM uploads WHERE upload_id=?`, uploadID); err != nil {
		log.Printf("store: deleteUpload %s: %v", uploadID, err)
	}
}

// sweepOrphanUploads removes part directories whose upload row is gone
// (crash leftovers); valid in-progress uploads are preserved across restarts.
func (st *store) sweepOrphanUploads() {
	root := filepath.Join(st.data, ".threecchi", "uploads")
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, ok := st.uploadInfo(e.Name()); !ok {
			os.RemoveAll(filepath.Join(root, e.Name()))
		}
	}
}
