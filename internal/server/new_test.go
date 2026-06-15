package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"codeberg.org/snokatt/threecchi/internal/store"
)

// newStoreWithBucket opens a store over a temp dir holding test-bucket/hello.txt.
func newStoreWithBucket(t *testing.T) (*store.Store, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "test-bucket"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "test-bucket", "hello.txt"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st, dir
}

func get(h http.Handler, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", target, nil))
	return rec
}

// TestNewReportsStoredRegion: New surfaces the store's configured region.
func TestNewReportsStoredRegion(t *testing.T) {
	st, _ := newStoreWithBucket(t)
	if err := st.SetConfig("region", "ap-south-1"); err != nil {
		t.Fatal(err)
	}
	_, region := New(t.TempDir(), st, Options{})
	if region != "ap-south-1" {
		t.Errorf("New region = %q, want ap-south-1", region)
	}
}

// TestNewAnonymousWiring: the Anonymous option reaches the auth path. Without
// it an unsigned GET is denied; with it the same request is served.
func TestNewAnonymousWiring(t *testing.T) {
	st, dir := newStoreWithBucket(t)

	enforced, _ := New(dir, st, Options{Anonymous: false})
	if rec := get(enforced, "/test-bucket/hello.txt"); rec.Code != http.StatusForbidden {
		t.Errorf("Anonymous:false unsigned GET = %d, want 403", rec.Code)
	}

	open, _ := New(dir, st, Options{Anonymous: true})
	if rec := get(open, "/test-bucket/hello.txt"); rec.Code != http.StatusOK {
		t.Errorf("Anonymous:true GET = %d, want 200", rec.Code)
	}
}

// TestNewFakeSSEWiring: the FakeSSE option reaches checkSSE. With it a PUT
// requesting SSE is accepted and echoed; without it the request is refused.
func TestNewFakeSSEWiring(t *testing.T) {
	st, dir := newStoreWithBucket(t)

	put := func(h http.Handler) *httptest.ResponseRecorder {
		req := httptest.NewRequest("PUT", "/test-bucket/enc.txt", nil)
		req.Header.Set("X-Amz-Server-Side-Encryption", "AES256")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	fake, _ := New(dir, st, Options{Anonymous: true, FakeSSE: true})
	if rec := put(fake); rec.Code != http.StatusOK || rec.Header().Get("X-Amz-Server-Side-Encryption") != "AES256" {
		t.Errorf("FakeSSE:true PUT = %d, sse header %q", rec.Code, rec.Header().Get("X-Amz-Server-Side-Encryption"))
	}

	real, _ := New(dir, st, Options{Anonymous: true, FakeSSE: false})
	if rec := put(real); rec.Code == http.StatusOK {
		t.Errorf("FakeSSE:false SSE PUT = %d, want refusal", rec.Code)
	}
}
