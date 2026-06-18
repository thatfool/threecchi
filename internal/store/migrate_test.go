package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

// TestMigrateLegacyState: a pre-split database kept config and api_keys in the
// cache db (threecchi.db). Open must move them into state.db and drop them from
// the cache so secrets stop lingering there.
func TestMigrateLegacyState(t *testing.T) {
	dir := t.TempDir()
	cachePath := filepath.Join(dir, ".threecchi", "threecchi.db")

	// seed a legacy cache db with the old combined schema + rows
	if err := func() error {
		if err := os.MkdirAll(filepath.Join(dir, ".threecchi"), 0o700); err != nil {
			return err
		}
		db, err := sql.Open("sqlite", "file:"+cachePath)
		if err != nil {
			return err
		}
		defer db.Close()
		_, err = db.Exec(`
			CREATE TABLE config (key TEXT PRIMARY KEY, value TEXT NOT NULL);
			CREATE TABLE api_keys (access_key_id TEXT PRIMARY KEY, secret_key TEXT NOT NULL,
				read_patterns TEXT NOT NULL DEFAULT '[]', write_patterns TEXT NOT NULL DEFAULT '[]',
				created INTEGER NOT NULL);
			INSERT INTO config VALUES ('region', 'eu-central-1');
			INSERT INTO api_keys VALUES ('LEGACY', 'sekret', '[]', '[]', 0);`)
		return err
	}(); err != nil {
		t.Fatal(err)
	}

	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open over legacy db: %v", err)
	}
	defer st.Close()

	// the rows now resolve through the authoritative state db
	if got := st.Region(); got != "eu-central-1" {
		t.Errorf("migrated region = %q, want eu-central-1", got)
	}
	if k, ok := st.GetAPIKey("LEGACY"); !ok || k.Secret != "sekret" {
		t.Errorf("migrated api key = %+v, ok=%v", k, ok)
	}

	// and they are gone from the cache db
	cache, err := sql.Open("sqlite", "file:"+cachePath)
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close()
	var n int
	if err := cache.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN ('config','api_keys')`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("legacy tables survived in cache db: %d remain", n)
	}
}

// TestSweepOrphanUploads: Reconcile removes part directories whose upload row
// is gone (crash leftovers) while preserving directories of live uploads.
func TestSweepOrphanUploads(t *testing.T) {
	st, dir := newTestStore(t)
	uploads := filepath.Join(dir, ".threecchi", "uploads")

	// a live upload: row + directory
	if err := st.CreateUpload("LIVE", "test-bucket", "k", "", "", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(uploads, "LIVE"), 0o755); err != nil {
		t.Fatal(err)
	}
	// an orphan: directory with no row
	if err := os.MkdirAll(filepath.Join(uploads, "ORPHAN"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := st.Reconcile(); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(uploads, "LIVE")); err != nil {
		t.Errorf("live upload dir was swept: %v", err)
	}
	if _, err := os.Stat(filepath.Join(uploads, "ORPHAN")); !os.IsNotExist(err) {
		t.Errorf("orphan upload dir survived sweep: %v", err)
	}
}
