package server

import (
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"codeberg.org/snokatt/threecchi/internal/store"
)

// rawHeader returns the value stored under exactly key (case-sensitive), for
// asserting on-the-wire header casing. We range rather than index the map: a
// non-canonical literal key trips SA1008, and http.Header.Get would
// canonicalize the lookup and miss the very casing we mean to check.
func rawHeader(h http.Header, key string) (string, bool) {
	for k, v := range h {
		if k == key && len(v) > 0 {
			return v[0], true
		}
	}
	return "", false
}

// TestETagResponseCasing covers fixETagCase, the middleware that restores S3's
// exact "ETag" spelling. The handler-level tests call s.ServeHTTP directly and
// so bypass it, seeing Go's canonical "Etag"; this checks the wire form.
func TestETagResponseCasing(t *testing.T) {
	h := fixETagCase(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"abc"`) // Go stores this as canonical "Etag"
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/x", nil))

	if _, canonical := rawHeader(rec.Header(), "Etag"); canonical {
		t.Error(`response carries canonical "Etag"; S3 uses "ETag"`)
	}
	if v, ok := rawHeader(rec.Header(), "ETag"); !ok || v != `"abc"` {
		t.Errorf(`ETag header = %v, want exact-case "ETag"`, rec.Header())
	}
}

// testServer returns a server backed by a temp dir containing
// test-bucket/hello.txt and test-bucket/sub/nested.bin.
func testServer(t *testing.T) (*server, string) {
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
	return newServerForTest(t, dir), dir
}

func newServerForTest(t *testing.T, dir string) *server {
	t.Helper()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s := newServer(dir, st)
	s.minPartSize = 0  // relaxed so multipart tests can use tiny parts
	s.anonymous = true // most tests predate auth; sign-in is exercised in sigv4_test.go
	return s
}

func doRequest(t *testing.T, s *server, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec
}

func checkError(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if rec.Code != status {
		t.Errorf("status = %d, want %d", rec.Code, status)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/xml" {
		t.Errorf("Content-Type = %q, want application/xml", ct)
	}
	var e apiError
	if err := xml.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatalf("response is not valid XML: %v", err)
	}
	if e.Code != code {
		t.Errorf("Code = %q, want %q", e.Code, code)
	}
	if e.RequestID == "" || e.RequestID != rec.Header().Get("X-Amz-Request-Id") {
		t.Errorf("RequestId %q does not match header %q", e.RequestID, rec.Header().Get("X-Amz-Request-Id"))
	}
}

func TestUnimplementedOperations(t *testing.T) {
	s, _ := testServer(t)
	for _, tc := range []struct{ method, target string }{
		{"POST", "/"},
		{"PUT", "/test-bucket?acl"},
		{"POST", "/test-bucket/hello.txt"},
		{"GET", "/?garbage"}, // ListBuckets rejects unknown query params
	} {
		t.Run(tc.method+" "+tc.target, func(t *testing.T) {
			checkError(t, doRequest(t, s, tc.method, tc.target), 501, "NotImplemented")
		})
	}
}

func TestGetObject(t *testing.T) {
	s, _ := testServer(t)

	rec := doRequest(t, s, "GET", "/test-bucket/hello.txt")
	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Body.String(); got != "hello world\n" {
		t.Errorf("body = %q", got)
	}
	if cl := rec.Header().Get("Content-Length"); cl != "12" {
		t.Errorf("Content-Length = %q, want 12", cl)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}
	if rec.Header().Get("Last-Modified") == "" {
		t.Error("missing Last-Modified")
	}

	rec = doRequest(t, s, "GET", "/test-bucket/sub/nested.bin")
	if rec.Code != 200 || rec.Body.Len() != 3 {
		t.Errorf("nested object: status = %d, body length = %d", rec.Code, rec.Body.Len())
	}
}

func TestHeadObject(t *testing.T) {
	s, _ := testServer(t)
	rec := doRequest(t, s, "HEAD", "/test-bucket/hello.txt")
	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("HEAD wrote %d body bytes", rec.Body.Len())
	}
	if cl := rec.Header().Get("Content-Length"); cl != "12" {
		t.Errorf("Content-Length = %q, want 12", cl)
	}
}

func TestGetObjectErrors(t *testing.T) {
	s, _ := testServer(t)
	for _, tc := range []struct {
		target string
		status int
		code   string
	}{
		{"/no-such-bucket/key", 404, "NoSuchBucket"},
		{"/test-bucket/no-such-key", 404, "NoSuchKey"},
		{"/test-bucket/sub", 404, "NoSuchKey"},     // directory, not an object
		{"/test-bucket/absent/", 404, "NoSuchKey"}, // marker for a missing directory
		{"/Test-Bucket/key", 400, "InvalidBucketName"},
		{"/xy/key", 400, "InvalidBucketName"},
	} {
		t.Run(tc.target, func(t *testing.T) {
			checkError(t, doRequest(t, s, "GET", tc.target), tc.status, tc.code)
		})
	}
}

func TestPathTraversalRejected(t *testing.T) {
	s, dir := testServer(t)
	// reachable only by escaping the bucket directory
	if err := os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("top secret"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, target := range []string{
		"/test-bucket/../secret.txt",
		"/test-bucket/sub/../../secret.txt",
		"/test-bucket/%2e%2e/secret.txt",
		"/test-bucket/./hello.txt",
		"/test-bucket//hello.txt",
	} {
		t.Run(target, func(t *testing.T) {
			rec := doRequest(t, s, "GET", target)
			checkError(t, rec, 400, "InvalidArgument")
			if rec.Body.String() == "top secret" {
				t.Fatal("traversal leaked file outside the bucket")
			}
		})
	}
}
