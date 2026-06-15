package server

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"codeberg.org/snokatt/threecchi/internal/store"
	"codeberg.org/snokatt/threecchi/internal/version"
)

func statFor(t *testing.T, path string) os.FileInfo {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi
}

func upsertFi(st *store.Store, bucket, key string, fi os.FileInfo, m store.ObjectMeta) {
	st.Upsert(bucket, key, fi.Size(), fi.ModTime().UnixNano(), m)
}

func lookupFi(st *store.Store, bucket, key string, fi os.FileInfo) (store.ObjectMeta, bool) {
	return st.Lookup(bucket, key, fi.Size(), fi.ModTime().UnixNano())
}

func TestServerHeader(t *testing.T) {
	s, _ := testServer(t)
	// present on both success and error responses
	for _, target := range []string{"/test-bucket/hello.txt", "/no-such-bucket/k"} {
		rec := doRequest(t, s, "GET", target)
		if sh := rec.Header().Get("Server"); sh != version.ServerHeader {
			t.Errorf("%s Server header = %q, want %q", target, sh, version.ServerHeader)
		}
	}
	if !strings.HasPrefix(version.ServerHeader, "threecchi/") {
		t.Errorf("ServerHeader = %q, want threecchi/ prefix", version.ServerHeader)
	}
}

func TestWritePathsInvalidate(t *testing.T) {
	s, dir := testServer(t)
	path := filepath.Join(dir, "test-bucket", "hello.txt")
	plant := func() {
		upsertFi(s.st, "test-bucket", "hello.txt", statFor(t, path), store.ObjectMeta{Etag: `"x"`})
	}
	gone := func(what string) {
		t.Helper()
		// the row keys on bucket+key; a deleted row never resolves, regardless of size/mtime
		if _, ok := s.st.Lookup("test-bucket", "hello.txt", 0, 0); ok {
			t.Errorf("row survived %s", what)
		}
	}

	plant()
	if rec := doPut(t, s, "/test-bucket/hello.txt", "new content", nil); rec.Code != 200 {
		t.Fatal("overwrite failed")
	}
	// since 4b an overwrite replaces the row with the fresh ETag
	m, ok := lookupFi(s.st, "test-bucket", "hello.txt", statFor(t, path))
	if !ok || m.Etag == `"x"` || m.Etag == "" {
		t.Errorf("overwrite row = %+v, %v; want fresh etag", m, ok)
	}

	plant()
	if rec := doRequest(t, s, "DELETE", "/test-bucket/hello.txt"); rec.Code != 204 {
		t.Fatal("delete failed")
	}
	gone("delete")
}

func TestStoreConfigRegion(t *testing.T) {
	s, dir := testServer(t)
	if got := s.st.Region(); got != "us-east-1" {
		t.Errorf("default region = %q, want us-east-1", got)
	}

	if err := s.st.SetConfig("region", "eu-central-1"); err != nil {
		t.Fatal(err)
	}
	if got := s.st.Region(); got != "eu-central-1" {
		t.Errorf("region after set = %q", got)
	}

	// an explicitly empty value still resolves to the default
	if err := s.st.SetConfig("region", ""); err != nil {
		t.Fatal(err)
	}
	if got := s.st.Region(); got != "us-east-1" {
		t.Errorf("region set empty = %q, want default us-east-1", got)
	}
	if err := s.st.SetConfig("region", "eu-central-1"); err != nil {
		t.Fatal(err)
	}

	// a freshly built server reads the stored region and reports it
	s2 := newServer(dir, s.st)
	s2.anonymous = true
	rec := httptest.NewRecorder()
	s2.ServeHTTP(rec, httptest.NewRequest("HEAD", "/test-bucket", nil))
	if got := rec.Header().Get("X-Amz-Bucket-Region"); got != "eu-central-1" {
		t.Errorf("HeadBucket region = %q, want eu-central-1", got)
	}

	rec = httptest.NewRecorder()
	s2.ServeHTTP(rec, httptest.NewRequest("GET", "/test-bucket?location", nil))
	if body := rec.Body.String(); !strings.Contains(body, "eu-central-1") {
		t.Errorf("GetBucketLocation body = %s, want eu-central-1", body)
	}
}
