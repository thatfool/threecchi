package server

import (
	"crypto/md5"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"codeberg.org/snokatt/threecchi/internal/store"
)

// The metadata cache is disposable by design (no fsync): a row lost to a crash
// must be rebuilt from the object's bytes on the next read. These tests pin
// that guarantee and its boundary.

// TestCrashRebuildsEtagOnCacheMiss simulates the crash window between the file
// rename and the metadata Upsert in commitObject: the object is on disk but its
// cache row never landed. The next GET must reconstruct an identical ETag.
func TestCrashRebuildsEtagOnCacheMiss(t *testing.T) {
	s, _ := testServer(t)
	body := "payload that outlives its cache row"
	if rec := doPut(t, s, "/test-bucket/crash.txt", body, nil); rec.Code != http.StatusOK {
		t.Fatalf("put = %d", rec.Code)
	}
	want := doRequest(t, s, "GET", "/test-bucket/crash.txt").Header().Get("ETag")
	if want == "" {
		t.Fatal("no ETag after put")
	}

	// the row never made it to disk before the crash
	s.st.Invalidate("test-bucket", "crash.txt")

	rec := doRequest(t, s, "GET", "/test-bucket/crash.txt")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET after cache miss = %d", rec.Code)
	}
	if got := rec.Header().Get("ETag"); got != want {
		t.Errorf("ETag after cache miss = %q, want %q (recomputed from bytes)", got, want)
	}
	if rec.Body.String() != body {
		t.Errorf("body after cache miss = %q, want %q", rec.Body.String(), body)
	}
}

// TestCrashRebuildFromDiskAfterCacheLoss is the full-restart case: the entire
// cache db is gone (or a pre-existing file was never PUT through threecchi, the
// "Instant S3" path). A fresh store + Reconcile must still serve the file with
// the correct md5 ETag.
func TestCrashRebuildFromDiskAfterCacheLoss(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "test-bucket"), 0o755); err != nil {
		t.Fatal(err)
	}
	payload := []byte("the quick brown fox\n")
	if err := os.WriteFile(filepath.Join(dir, "test-bucket", "preexisting.txt"), payload, 0o644); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf(`"%x"`, md5.Sum(payload))

	// first process: serve once so the cache row gets populated
	st1, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s1 := newServer(dir, st1)
	s1.anonymous = true
	if rec := doRequest(t, s1, "GET", "/test-bucket/preexisting.txt"); rec.Header().Get("ETag") != want {
		st1.Close()
		t.Fatalf("first GET ETag = %q, want %s", rec.Header().Get("ETag"), want)
	}
	st1.Close()

	// crash: the whole cache db vanishes
	if err := os.Remove(filepath.Join(dir, ".threecchi", "threecchi.db")); err != nil {
		t.Fatal(err)
	}

	// second process: fresh store, reconcile, serve again
	st2, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	if err := st2.Reconcile(); err != nil {
		t.Fatal(err)
	}
	s2 := newServer(dir, st2)
	s2.anonymous = true

	rec := doRequest(t, s2, "GET", "/test-bucket/preexisting.txt")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET after cache loss = %d", rec.Code)
	}
	if got := rec.Header().Get("ETag"); got != want {
		t.Errorf("ETag after cache loss = %q, want %s (rebuilt from bytes)", got, want)
	}
	if rec.Body.String() != string(payload) {
		t.Errorf("body after cache loss = %q, want %q", rec.Body.String(), payload)
	}
}

// TestCrashDropsCacheFragileMetadata pins the boundary of the guarantee: bytes
// and ETag are rebuildable, but an explicit content type and user metadata are
// not. After a cache loss they fall back to defaults rather than being served
// wrong, so threecchi never reports metadata it cannot stand behind.
func TestCrashDropsCacheFragileMetadata(t *testing.T) {
	s, _ := testServer(t)
	body := "data"
	hdrs := map[string]string{
		"Content-Type":      "application/x-custom",
		"X-Amz-Meta-Origin": "uploader",
	}
	if rec := doPut(t, s, "/test-bucket/meta.txt", body, hdrs); rec.Code != http.StatusOK {
		t.Fatalf("put = %d", rec.Code)
	}

	// with the cache row intact, the explicit metadata is served
	before := doRequest(t, s, "GET", "/test-bucket/meta.txt")
	if ct := before.Header().Get("Content-Type"); ct != "application/x-custom" {
		t.Fatalf("content-type before crash = %q, want application/x-custom", ct)
	}
	if v, ok := rawHeader(before.Header(), "x-amz-meta-origin"); !ok || v != "uploader" {
		t.Fatalf("user-meta before crash = %q, ok=%v", v, ok)
	}
	wantEtag := before.Header().Get("ETag")

	// crash before the row landed: only the bytes survive
	s.st.Invalidate("test-bucket", "meta.txt")

	after := doRequest(t, s, "GET", "/test-bucket/meta.txt")
	// rebuildable: bytes and ETag come back identical
	if after.Body.String() != body {
		t.Errorf("body after crash = %q, want %q", after.Body.String(), body)
	}
	if got := after.Header().Get("ETag"); got != wantEtag {
		t.Errorf("ETag after crash = %q, want %q", got, wantEtag)
	}
	// cache-fragile: lost, not misreported
	if ct := after.Header().Get("Content-Type"); ct == "application/x-custom" {
		t.Error("explicit content-type survived cache loss; it is not rebuildable")
	}
	if _, ok := rawHeader(after.Header(), "x-amz-meta-origin"); ok {
		t.Error("user metadata survived cache loss; it is not rebuildable")
	}
}
