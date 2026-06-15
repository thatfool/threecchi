package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// newTestStore returns a store backed by a temp dir containing
// test-bucket/hello.txt and test-bucket/sub/nested.bin.
func newTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "test-bucket", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "test-bucket", "hello.txt"), []byte("hello world\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "test-bucket", "sub", "nested.bin"), []byte{1, 2, 3}, 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st, dir
}

func upsertFi(st *Store, bucket, key string, fi os.FileInfo, m ObjectMeta) {
	st.Upsert(bucket, key, fi.Size(), fi.ModTime().UnixNano(), m)
}

func lookupFi(st *Store, bucket, key string, fi os.FileInfo) (ObjectMeta, bool) {
	return st.Lookup(bucket, key, fi.Size(), fi.ModTime().UnixNano())
}

func statFor(t *testing.T, path string) os.FileInfo {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi
}

// TestStoreAddsMissingSSEColumn: opening a cache db whose objects table
// predates sse_algorithm migrates the column in instead of failing.
func TestStoreAddsMissingSSEColumn(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "threecchi.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE objects (
		bucket TEXT NOT NULL, key TEXT NOT NULL,
		size INTEGER NOT NULL, mtime INTEGER NOT NULL,
		etag TEXT NOT NULL DEFAULT '', content_type TEXT NOT NULL DEFAULT '',
		user_meta TEXT NOT NULL DEFAULT '', PRIMARY KEY (bucket, key))`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open on pre-sse db: %v", err)
	}
	defer st.Close()

	st.Upsert("b", "k", 1, 2, ObjectMeta{Etag: `"x"`, SSE: "AES256"})
	if m, ok := st.Lookup("b", "k", 1, 2); !ok || m.SSE != "AES256" {
		t.Fatalf("lookup after migration = %+v, %v", m, ok)
	}
}

func TestStoreLookupFreshness(t *testing.T) {
	st, dir := newTestStore(t)
	path := filepath.Join(dir, "test-bucket", "hello.txt")
	fi := statFor(t, path)

	upsertFi(st, "test-bucket", "hello.txt", fi, ObjectMeta{Etag: `"abc"`, ContentType: "text/x-custom"})

	m, ok := lookupFi(st, "test-bucket", "hello.txt", fi)
	if !ok || m.Etag != `"abc"` || m.ContentType != "text/x-custom" {
		t.Fatalf("lookup = %+v, %v", m, ok)
	}

	// stale after the file changes (size differs)
	if err := os.WriteFile(path, []byte("changed content here"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := lookupFi(st, "test-bucket", "hello.txt", statFor(t, path)); ok {
		t.Error("lookup returned stale metadata after size change")
	}

	// stale after only the mtime changes
	fi = statFor(t, path)
	upsertFi(st, "test-bucket", "hello.txt", fi, ObjectMeta{Etag: `"def"`})
	later := fi.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	if _, ok := lookupFi(st, "test-bucket", "hello.txt", statFor(t, path)); ok {
		t.Error("lookup returned stale metadata after mtime change")
	}
}

func TestStoreReconcile(t *testing.T) {
	st, dir := newTestStore(t)
	helloFi := statFor(t, filepath.Join(dir, "test-bucket", "hello.txt"))

	upsertFi(st, "test-bucket", "hello.txt", helloFi, ObjectMeta{Etag: `"keep"`})
	upsertFi(st, "test-bucket", "vanished.txt", helloFi, ObjectMeta{Etag: `"gone"`})
	// stale row: right key, wrong size
	nestedFi := statFor(t, filepath.Join(dir, "test-bucket", "sub", "nested.bin"))
	upsertFi(st, "test-bucket", "hello2.txt", nestedFi, ObjectMeta{Etag: `"stale"`})

	// marker row for an existing dir survives, missing dir does not
	upsertFi(st, "test-bucket", "sub/", nestedFi, ObjectMeta{ContentType: "application/x-directory"})
	upsertFi(st, "test-bucket", "ghost-dir/", nestedFi, ObjectMeta{})

	// crash leftovers in tmp get swept
	tmpDir := filepath.Join(dir, ".threecchi", "tmp")
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "put-orphan"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := st.Reconcile(); err != nil {
		t.Fatal(err)
	}

	if _, ok := lookupFi(st, "test-bucket", "hello.txt", helloFi); !ok {
		t.Error("fresh row pruned by reconcile")
	}
	for _, key := range []string{"vanished.txt", "hello2.txt", "ghost-dir/"} {
		var n int
		if err := st.db.QueryRow(`SELECT COUNT(*) FROM objects WHERE bucket=? AND key=?`, "test-bucket", key).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("row %q survived reconcile", key)
		}
	}
	var n int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM objects WHERE key='sub/'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Error("marker row for existing dir pruned")
	}
	if _, err := os.Stat(filepath.Join(tmpDir, "put-orphan")); !os.IsNotExist(err) {
		t.Error("tmp orphan survived reconcile")
	}
}
