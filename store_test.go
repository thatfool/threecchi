package main

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
)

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

	st, err := openStore(dir)
	if err != nil {
		t.Fatalf("openStore on pre-sse db: %v", err)
	}
	defer st.Close()

	st.upsert("b", "k", 1, 2, objectMeta{etag: `"x"`, sse: "AES256"})
	if m, ok := st.lookup("b", "k", 1, 2); !ok || m.sse != "AES256" {
		t.Fatalf("lookup after migration = %+v, %v", m, ok)
	}
}

func upsertFi(st *store, bucket, key string, fi os.FileInfo, m objectMeta) {
	st.upsert(bucket, key, fi.Size(), fi.ModTime().UnixNano(), m)
}

func lookupFi(st *store, bucket, key string, fi os.FileInfo) (objectMeta, bool) {
	return st.lookup(bucket, key, fi.Size(), fi.ModTime().UnixNano())
}

func statFor(t *testing.T, path string) os.FileInfo {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi
}

func TestStoreLookupFreshness(t *testing.T) {
	s, dir := testServer(t)
	path := filepath.Join(dir, "test-bucket", "hello.txt")
	fi := statFor(t, path)

	upsertFi(s.st, "test-bucket", "hello.txt", fi, objectMeta{etag: `"abc"`, contentType: "text/x-custom"})

	m, ok := lookupFi(s.st, "test-bucket", "hello.txt", fi)
	if !ok || m.etag != `"abc"` || m.contentType != "text/x-custom" {
		t.Fatalf("lookup = %+v, %v", m, ok)
	}

	// stale after the file changes (size differs)
	if err := os.WriteFile(path, []byte("changed content here"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := lookupFi(s.st, "test-bucket", "hello.txt", statFor(t, path)); ok {
		t.Error("lookup returned stale metadata after size change")
	}

	// stale after only the mtime changes
	fi = statFor(t, path)
	upsertFi(s.st, "test-bucket", "hello.txt", fi, objectMeta{etag: `"def"`})
	later := fi.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	if _, ok := lookupFi(s.st, "test-bucket", "hello.txt", statFor(t, path)); ok {
		t.Error("lookup returned stale metadata after mtime change")
	}
}

func TestStoreReconcile(t *testing.T) {
	s, dir := testServer(t)
	helloFi := statFor(t, filepath.Join(dir, "test-bucket", "hello.txt"))

	upsertFi(s.st, "test-bucket", "hello.txt", helloFi, objectMeta{etag: `"keep"`})
	upsertFi(s.st, "test-bucket", "vanished.txt", helloFi, objectMeta{etag: `"gone"`})
	// stale row: right key, wrong size
	nestedFi := statFor(t, filepath.Join(dir, "test-bucket", "sub", "nested.bin"))
	upsertFi(s.st, "test-bucket", "hello2.txt", nestedFi, objectMeta{etag: `"stale"`})

	// marker row for an existing dir survives, missing dir does not
	upsertFi(s.st, "test-bucket", "sub/", nestedFi, objectMeta{contentType: "application/x-directory"})
	upsertFi(s.st, "test-bucket", "ghost-dir/", nestedFi, objectMeta{})

	// crash leftovers in tmp get swept
	tmpDir := filepath.Join(dir, ".threecchi", "tmp")
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "put-orphan"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := s.st.reconcile(); err != nil {
		t.Fatal(err)
	}

	if _, ok := lookupFi(s.st, "test-bucket", "hello.txt", helloFi); !ok {
		t.Error("fresh row pruned by reconcile")
	}
	for _, key := range []string{"vanished.txt", "hello2.txt", "ghost-dir/"} {
		var n int
		if err := s.st.db.QueryRow(`SELECT COUNT(*) FROM objects WHERE bucket=? AND key=?`, "test-bucket", key).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("row %q survived reconcile", key)
		}
	}
	var n int
	if err := s.st.db.QueryRow(`SELECT COUNT(*) FROM objects WHERE key='sub/'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Error("marker row for existing dir pruned")
	}
	if _, err := os.Stat(filepath.Join(tmpDir, "put-orphan")); !os.IsNotExist(err) {
		t.Error("tmp orphan survived reconcile")
	}
}

func TestWritePathsInvalidate(t *testing.T) {
	s, dir := testServer(t)
	path := filepath.Join(dir, "test-bucket", "hello.txt")
	plant := func() {
		upsertFi(s.st, "test-bucket", "hello.txt", statFor(t, path), objectMeta{etag: `"x"`})
	}
	gone := func(what string) {
		t.Helper()
		var n int
		if err := s.st.db.QueryRow(`SELECT COUNT(*) FROM objects WHERE key='hello.txt'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("row survived %s", what)
		}
	}

	plant()
	if rec := doPut(t, s, "/test-bucket/hello.txt", "new content", nil); rec.Code != 200 {
		t.Fatal("overwrite failed")
	}
	// since 4b an overwrite replaces the row with the fresh ETag
	m, ok := lookupFi(s.st, "test-bucket", "hello.txt", statFor(t, path))
	if !ok || m.etag == `"x"` || m.etag == "" {
		t.Errorf("overwrite row = %+v, %v; want fresh etag", m, ok)
	}

	plant()
	if rec := doRequest(t, s, "DELETE", "/test-bucket/hello.txt"); rec.Code != 204 {
		t.Fatal("delete failed")
	}
	gone("delete")
}
