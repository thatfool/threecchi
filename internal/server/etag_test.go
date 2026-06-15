package server

import (
	"crypto/md5"
	"encoding/xml"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

func md5Of(s string) string { return fmt.Sprintf(`"%x"`, md5.Sum([]byte(s))) }

func TestETagOnPut(t *testing.T) {
	s, _ := testServer(t)
	rec := doPut(t, s, "/test-bucket/etagged.txt", "payload", nil)
	if rec.Code != 200 {
		t.Fatalf("put = %d", rec.Code)
	}
	if et := rec.Header().Get("ETag"); et != md5Of("payload") {
		t.Errorf("PUT ETag = %q, want %q", et, md5Of("payload"))
	}
	if rec := doRequest(t, s, "GET", "/test-bucket/etagged.txt"); rec.Header().Get("ETag") != md5Of("payload") {
		t.Errorf("GET ETag = %q", rec.Header().Get("ETag"))
	}
}

func TestETagLazyComputeAndCache(t *testing.T) {
	s, dir := testServer(t)
	path := filepath.Join(dir, "test-bucket", "hello.txt")

	// jester file: no row until first read
	if _, ok := lookupFi(s.st, "test-bucket", "hello.txt", statFor(t, path)); ok {
		t.Fatal("row exists before first read")
	}
	rec := doRequest(t, s, "GET", "/test-bucket/hello.txt")
	want := md5Of("hello world\n")
	if et := rec.Header().Get("ETag"); et != want {
		t.Fatalf("GET ETag = %q, want %q", et, want)
	}
	if m, ok := lookupFi(s.st, "test-bucket", "hello.txt", statFor(t, path)); !ok || m.Etag != want {
		t.Errorf("cached row = %+v, %v", m, ok)
	}

	// external modification: new correct etag, not the cached one
	if err := os.WriteFile(path, []byte("jester strikes"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec = doRequest(t, s, "HEAD", "/test-bucket/hello.txt")
	if et := rec.Header().Get("ETag"); et != md5Of("jester strikes") {
		t.Errorf("ETag after external change = %q, want %q", et, md5Of("jester strikes"))
	}
}

func TestETagInListings(t *testing.T) {
	s, _ := testServer(t)

	// jester file not yet read: listed without ETag (no hashing on list)
	res := listV2ForBucket(t, s, "test-bucket", url.Values{})
	for _, c := range res.Contents {
		if c.ETag != "" {
			t.Errorf("unread object %s listed with ETag %q", c.Key, c.ETag)
		}
	}

	// after a PUT and a GET the rows exist and ETags appear
	if rec := doPut(t, s, "/test-bucket/put.txt", "via put", nil); rec.Code != 200 {
		t.Fatal("put failed")
	}
	doRequest(t, s, "GET", "/test-bucket/hello.txt")
	if rec := doPut(t, s, "/test-bucket/marked/", "", nil); rec.Code != 200 {
		t.Fatal("marker failed")
	}

	res = listV2ForBucket(t, s, "test-bucket", url.Values{})
	got := map[string]string{}
	for _, c := range res.Contents {
		got[c.Key] = c.ETag
	}
	if got["put.txt"] != md5Of("via put") {
		t.Errorf("put.txt ETag = %q", got["put.txt"])
	}
	if got["hello.txt"] != md5Of("hello world\n") {
		t.Errorf("hello.txt ETag = %q", got["hello.txt"])
	}
	if got["marked/"] != emptyMD5 {
		t.Errorf("marker ETag = %q, want empty-body md5", got["marked/"])
	}
	if got["sub/nested.bin"] != "" {
		t.Errorf("unread nested.bin has ETag %q", got["sub/nested.bin"])
	}
}

func TestETagOnCopy(t *testing.T) {
	s, _ := testServer(t)
	rec := doCopy(t, s, "/test-bucket/copy.txt", "/test-bucket/hello.txt", nil)
	if rec.Code != 200 {
		t.Fatalf("copy = %d", rec.Code)
	}
	var res copyObjectResult
	if err := xml.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.ETag != md5Of("hello world\n") {
		t.Errorf("CopyObjectResult ETag = %q", res.ETag)
	}
}

func TestETagConditionalReads(t *testing.T) {
	s, _ := testServer(t)
	et := doPut(t, s, "/test-bucket/cond.txt", "content", nil).Header().Get("ETag")

	rec := doRequestH(t, s, "GET", "/test-bucket/cond.txt", map[string]string{"If-None-Match": et})
	if rec.Code != 304 {
		t.Errorf("If-None-Match matching = %d, want 304", rec.Code)
	}
	rec = doRequestH(t, s, "GET", "/test-bucket/cond.txt", map[string]string{"If-None-Match": `"other"`})
	if rec.Code != 200 {
		t.Errorf("If-None-Match non-matching = %d, want 200", rec.Code)
	}
	rec = doRequestH(t, s, "GET", "/test-bucket/cond.txt", map[string]string{"If-Match": `"other"`})
	if rec.Code != 412 {
		t.Errorf("If-Match non-matching = %d, want 412", rec.Code)
	}
}
