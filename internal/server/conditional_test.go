package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"codeberg.org/snokatt/threecchi/internal/store"
)

var fixedModTime = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// rangeServer pins the mtime of test-bucket/hello.txt for deterministic
// conditional-request tests.
func rangeServer(t *testing.T) *server {
	t.Helper()
	s, dir := testServer(t)
	if err := os.Chtimes(filepath.Join(dir, "test-bucket", "hello.txt"), fixedModTime, fixedModTime); err != nil {
		t.Fatal(err)
	}
	return s
}

func doRequestH(t *testing.T, s *server, method, target string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func TestRangeRequests(t *testing.T) {
	s := rangeServer(t)
	for _, tc := range []struct {
		rng    string
		status int
		body   string
		cr     string
	}{
		{"bytes=0-4", 206, "hello", "bytes 0-4/12"},
		{"bytes=6-", 206, "world\n", "bytes 6-11/12"},
		{"bytes=-6", 206, "world\n", "bytes 6-11/12"},
		{"bytes=99-", 416, "", ""},
	} {
		t.Run(tc.rng, func(t *testing.T) {
			rec := doRequestH(t, s, "GET", "/test-bucket/hello.txt", map[string]string{"Range": tc.rng})
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d", rec.Code, tc.status)
			}
			if tc.status != 206 {
				return
			}
			if rec.Body.String() != tc.body {
				t.Errorf("body = %q, want %q", rec.Body.String(), tc.body)
			}
			if cr := rec.Header().Get("Content-Range"); cr != tc.cr {
				t.Errorf("Content-Range = %q, want %q", cr, tc.cr)
			}
		})
	}

	rec := doRequest(t, s, "GET", "/test-bucket/hello.txt")
	if ar := rec.Header().Get("Accept-Ranges"); ar != "bytes" {
		t.Errorf("Accept-Ranges = %q, want bytes", ar)
	}
}

func TestConditionalGet(t *testing.T) {
	s := rangeServer(t)
	httpTime := func(t time.Time) string { return t.UTC().Format(http.TimeFormat) }

	for _, tc := range []struct {
		name   string
		header map[string]string
		status int
	}{
		{"if-modified-since same time", map[string]string{"If-Modified-Since": httpTime(fixedModTime)}, 304},
		{"if-modified-since later", map[string]string{"If-Modified-Since": httpTime(fixedModTime.Add(time.Hour))}, 304},
		{"if-modified-since earlier", map[string]string{"If-Modified-Since": httpTime(fixedModTime.Add(-time.Hour))}, 200},
		{"if-unmodified-since earlier", map[string]string{"If-Unmodified-Since": httpTime(fixedModTime.Add(-time.Hour))}, 412},
		{"if-unmodified-since later", map[string]string{"If-Unmodified-Since": httpTime(fixedModTime.Add(time.Hour))}, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := doRequestH(t, s, "GET", "/test-bucket/hello.txt", tc.header)
			if rec.Code != tc.status {
				t.Errorf("status = %d, want %d", rec.Code, tc.status)
			}
			if tc.status == 304 && rec.Body.Len() != 0 {
				t.Errorf("304 carried %d body bytes", rec.Body.Len())
			}
		})
	}
}

func TestHeadBucket(t *testing.T) {
	s := rangeServer(t)

	rec := doRequest(t, s, "HEAD", "/test-bucket")
	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if reg := rec.Header().Get("X-Amz-Bucket-Region"); reg != store.DefaultRegion {
		t.Errorf("X-Amz-Bucket-Region = %q", reg)
	}

	if rec := doRequest(t, s, "HEAD", "/no-such-bucket"); rec.Code != 404 {
		t.Errorf("missing bucket: status = %d, want 404", rec.Code)
	}
	if rec := doRequest(t, s, "HEAD", "/XYZ"); rec.Code != 400 {
		t.Errorf("invalid name: status = %d, want 400", rec.Code)
	}
}
