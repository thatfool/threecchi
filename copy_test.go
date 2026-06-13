package main

import (
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func doCopy(t *testing.T, s *server, target, source string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	if headers == nil {
		headers = map[string]string{}
	}
	headers["X-Amz-Copy-Source"] = source
	return doRequestH(t, s, "PUT", target, headers)
}

func TestCopyObject(t *testing.T) {
	s, dir := testServer(t)
	if err := os.Mkdir(filepath.Join(dir, "second-bucket"), 0o755); err != nil {
		t.Fatal(err)
	}

	rec := doCopy(t, s, "/test-bucket/copy.txt", "/test-bucket/hello.txt", nil)
	if rec.Code != 200 {
		t.Fatalf("copy status = %d, body = %s", rec.Code, rec.Body)
	}
	var res copyObjectResult
	if err := xml.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.LastModified == "" {
		t.Error("missing LastModified in CopyObjectResult")
	}
	if rec := doRequest(t, s, "GET", "/test-bucket/copy.txt"); rec.Body.String() != "hello world\n" {
		t.Errorf("copied body = %q", rec.Body.String())
	}

	// cross-bucket, url-encoded source key
	if rec := doPut(t, s, "/test-bucket/sp%20ace.txt", "spaced", nil); rec.Code != 200 {
		t.Fatal("setup put failed")
	}
	rec = doCopy(t, s, "/second-bucket/dst.txt", "/test-bucket/sp%20ace.txt", nil)
	if rec.Code != 200 {
		t.Fatalf("encoded copy status = %d, body = %s", rec.Code, rec.Body)
	}
	if rec := doRequest(t, s, "GET", "/second-bucket/dst.txt"); rec.Body.String() != "spaced" {
		t.Errorf("cross-bucket body = %q", rec.Body.String())
	}
}

func TestCopyObjectErrors(t *testing.T) {
	s, _ := testServer(t)
	for _, tc := range []struct {
		name    string
		target  string
		source  string
		headers map[string]string
		status  int
		code    string
	}{
		{"missing source key", "/test-bucket/d", "/test-bucket/absent", nil, 404, "NoSuchKey"},
		{"missing source bucket", "/test-bucket/d", "/absent-bucket/k", nil, 404, "NoSuchBucket"},
		{"malformed source", "/test-bucket/d", "justakey", nil, 400, "InvalidArgument"},
		{"source traversal", "/test-bucket/d", "/test-bucket/../x", nil, 400, "InvalidArgument"},
		{"versionId", "/test-bucket/d", "/test-bucket/hello.txt?versionId=abc", nil, 501, "NotImplemented"},
		{"self copy", "/test-bucket/hello.txt", "/test-bucket/hello.txt", nil, 400, "InvalidRequest"},
		{"bad directive", "/test-bucket/d", "/test-bucket/hello.txt", map[string]string{"X-Amz-Metadata-Directive": "MERGE"}, 400, "InvalidArgument"},
		{"meta header", "/test-bucket/d", "/test-bucket/hello.txt", map[string]string{"X-Amz-Meta-K": "v"}, 501, "NotImplemented"},
		{"copy-source if-match wrong", "/test-bucket/d", "/test-bucket/hello.txt", map[string]string{"X-Amz-Copy-Source-If-Match": `"abc"`}, 412, "PreconditionFailed"},
		{"dest exists if-none-match", "/test-bucket/hello.txt", "/test-bucket/sub/nested.bin", map[string]string{"If-None-Match": "*"}, 412, "PreconditionFailed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkError(t, doCopy(t, s, tc.target, tc.source, tc.headers), tc.status, tc.code)
		})
	}

	// self copy with REPLACE is allowed
	rec := doCopy(t, s, "/test-bucket/hello.txt", "/test-bucket/hello.txt",
		map[string]string{"X-Amz-Metadata-Directive": "REPLACE"})
	if rec.Code != 200 {
		t.Errorf("self copy with REPLACE = %d, body = %s", rec.Code, rec.Body)
	}
}

func TestCopySourceETagConditions(t *testing.T) {
	s, _ := testServer(t)
	srcETag := doRequest(t, s, "GET", "/test-bucket/hello.txt").Header().Get("ETag")

	// matching copy-source-if-match proceeds
	if rec := doCopy(t, s, "/test-bucket/ok.txt", "/test-bucket/hello.txt",
		map[string]string{"X-Amz-Copy-Source-If-Match": srcETag}); rec.Code != 200 {
		t.Errorf("matching copy-source-if-match = %d", rec.Code)
	}
	// matching copy-source-if-none-match fails
	checkError(t, doCopy(t, s, "/test-bucket/no.txt", "/test-bucket/hello.txt",
		map[string]string{"X-Amz-Copy-Source-If-None-Match": srcETag}), 412, "PreconditionFailed")
	// non-matching copy-source-if-none-match proceeds
	if rec := doCopy(t, s, "/test-bucket/ok2.txt", "/test-bucket/hello.txt",
		map[string]string{"X-Amz-Copy-Source-If-None-Match": `"other"`}); rec.Code != 200 {
		t.Errorf("non-matching copy-source-if-none-match = %d", rec.Code)
	}
}

func TestCopyDestinationETagConditions(t *testing.T) {
	s, _ := testServer(t)
	// If-None-Match: "<etag>" against an existing destination blocks the copy
	destETag := doRequest(t, s, "GET", "/test-bucket/hello.txt").Header().Get("ETag")
	checkError(t, doCopy(t, s, "/test-bucket/hello.txt", "/test-bucket/sub/nested.bin",
		map[string]string{"If-None-Match": destETag}), 412, "PreconditionFailed")
	// If-Match against the existing destination etag proceeds
	if rec := doCopy(t, s, "/test-bucket/hello.txt", "/test-bucket/sub/nested.bin",
		map[string]string{"If-Match": destETag}); rec.Code != 200 {
		t.Errorf("dest if-match = %d", rec.Code)
	}
}

func TestCopySourceDateConditions(t *testing.T) {
	s, dir := testServer(t)
	if err := os.Chtimes(filepath.Join(dir, "test-bucket", "hello.txt"), fixedModTime, fixedModTime); err != nil {
		t.Fatal(err)
	}
	httpTime := func(t time.Time) string { return t.UTC().Format(http.TimeFormat) }

	for _, tc := range []struct {
		name   string
		header string
		value  time.Time
		status int
	}{
		{"unmodified-since later ok", "X-Amz-Copy-Source-If-Unmodified-Since", fixedModTime.Add(time.Hour), 200},
		{"unmodified-since earlier fails", "X-Amz-Copy-Source-If-Unmodified-Since", fixedModTime.Add(-time.Hour), 412},
		{"modified-since earlier ok", "X-Amz-Copy-Source-If-Modified-Since", fixedModTime.Add(-time.Hour), 200},
		{"modified-since later fails", "X-Amz-Copy-Source-If-Modified-Since", fixedModTime.Add(time.Hour), 412},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := doCopy(t, s, "/test-bucket/cond-dst.txt", "/test-bucket/hello.txt",
				map[string]string{tc.header: httpTime(tc.value)})
			if rec.Code != tc.status {
				t.Errorf("status = %d, want %d (body %s)", rec.Code, tc.status, rec.Body)
			}
			doRequest(t, s, "DELETE", "/test-bucket/cond-dst.txt")
		})
	}
}
