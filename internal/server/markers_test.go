package server

import (
	"encoding/xml"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

func TestDirectoryMarkerLifecycle(t *testing.T) {
	s, dir := testServer(t)

	if rec := doPut(t, s, "/test-bucket/a/b/c/", "", nil); rec.Code != 200 {
		t.Fatalf("marker put = %d, body = %s", rec.Code, rec.Body)
	}
	if fi, err := os.Stat(filepath.Join(dir, "test-bucket", "a", "b", "c")); err != nil || !fi.IsDir() {
		t.Fatalf("marker did not create directory: %v", err)
	}

	rec := doRequest(t, s, "GET", "/test-bucket/a/b/c/")
	if rec.Code != 200 {
		t.Fatalf("marker get = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/x-directory" {
		t.Errorf("Content-Type = %q", ct)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("marker body = %d bytes", rec.Body.Len())
	}
	if rec := doRequest(t, s, "HEAD", "/test-bucket/a/b/c/"); rec.Code != 200 {
		t.Errorf("marker head = %d", rec.Code)
	}

	// delete prunes the empty chain but keeps the bucket
	if rec := doRequest(t, s, "DELETE", "/test-bucket/a/b/c/"); rec.Code != 204 {
		t.Fatalf("marker delete = %d", rec.Code)
	}
	if _, err := os.Stat(filepath.Join(dir, "test-bucket", "a")); !os.IsNotExist(err) {
		t.Errorf("marker chain survived: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "test-bucket")); err != nil {
		t.Errorf("bucket pruned: %v", err)
	}
}

func TestDirectoryMarkerConflictsAndConditionals(t *testing.T) {
	s, _ := testServer(t)

	checkError(t, doPut(t, s, "/test-bucket/hello.txt/", "", nil), 409, "KeyConflict")

	lock := map[string]string{"If-None-Match": "*"}
	if rec := doPut(t, s, "/test-bucket/marked/", "", lock); rec.Code != 200 {
		t.Fatalf("conditional marker put = %d", rec.Code)
	}
	checkError(t, doPut(t, s, "/test-bucket/marked/", "", lock), 412, "PreconditionFailed")
	checkError(t, doPut(t, s, "/test-bucket/unmarked/", "", map[string]string{"If-Match": "*"}), 412, "PreconditionFailed")
}

// TestDirectoryMarkerReadConditionals: a GET on a marker must honor read
// preconditions instead of silently ignoring them.
func TestDirectoryMarkerReadConditionals(t *testing.T) {
	s, _ := testServer(t)
	if rec := doPut(t, s, "/test-bucket/marked/", "", nil); rec.Code != 200 {
		t.Fatalf("marker put = %d", rec.Code)
	}

	// the marker ETag is the empty-body MD5; If-None-Match on it yields 304
	if rec := doRequestH(t, s, "GET", "/test-bucket/marked/", map[string]string{"If-None-Match": emptyMD5}); rec.Code != 304 {
		t.Errorf("If-None-Match GET = %d, want 304", rec.Code)
	}
	// a non-matching If-Match fails the precondition
	if rec := doRequestH(t, s, "GET", "/test-bucket/marked/", map[string]string{"If-Match": `"deadbeef"`}); rec.Code != 412 {
		t.Errorf("If-Match GET = %d, want 412", rec.Code)
	}
}

func TestDirectoryMarkerListing(t *testing.T) {
	s, _ := testServer(t)
	if rec := doPut(t, s, "/test-bucket/empty-dir/", "", nil); rec.Code != 200 {
		t.Fatal("marker setup failed")
	}

	res := listV2ForBucket(t, s, "test-bucket", url.Values{})
	listed := keys(res.Contents)
	wantMarker := false
	for _, k := range listed {
		if k == "empty-dir/" {
			wantMarker = true
		}
	}
	if !wantMarker {
		t.Errorf("empty-dir/ missing from listing: %v", listed)
	}

	// with a delimiter the marker rolls into CommonPrefixes
	res = listV2ForBucket(t, s, "test-bucket", url.Values{"delimiter": {"/"}})
	foundPrefix := false
	for _, p := range res.CommonPrefixes {
		if p.Prefix == "empty-dir/" {
			foundPrefix = true
		}
	}
	if !foundPrefix {
		t.Errorf("empty-dir/ missing from CommonPrefixes: %+v", res.CommonPrefixes)
	}

	// once the folder has children, the marker disappears from listings
	// but GET still succeeds
	if rec := doPut(t, s, "/test-bucket/empty-dir/child.txt", "x", nil); rec.Code != 200 {
		t.Fatal("child put failed")
	}
	res = listV2ForBucket(t, s, "test-bucket", url.Values{})
	for _, k := range keys(res.Contents) {
		if k == "empty-dir/" {
			t.Error("marker still listed alongside children")
		}
	}
	if rec := doRequest(t, s, "GET", "/test-bucket/empty-dir/"); rec.Code != 200 {
		t.Errorf("marker get with children = %d", rec.Code)
	}
}

func listV2ForBucket(t *testing.T, s *server, bucket string, params url.Values) listBucketResultV2 {
	t.Helper()
	rec := doRequest(t, s, "GET", "/"+bucket+"?list-type=2&"+params.Encode())
	if rec.Code != 200 {
		t.Fatalf("list status = %d, body = %s", rec.Code, rec.Body)
	}
	var res listBucketResultV2
	if err := xml.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	return res
}

func TestDirectoryMarkerBatchDelete(t *testing.T) {
	s, dir := testServer(t)
	if rec := doPut(t, s, "/test-bucket/batch-dir/", "", nil); rec.Code != 200 {
		t.Fatal("marker setup failed")
	}
	rec := doBatchDelete(t, s, "test-bucket", `<Delete><Object><Key>batch-dir/</Key></Object></Delete>`)
	if rec.Code != 200 {
		t.Fatalf("batch status = %d", rec.Code)
	}
	var res deleteResult
	if err := xml.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Deleted) != 1 || len(res.Errors) != 0 {
		t.Fatalf("Deleted = %d, Errors = %d", len(res.Deleted), len(res.Errors))
	}
	if _, err := os.Stat(filepath.Join(dir, "test-bucket", "batch-dir")); !os.IsNotExist(err) {
		t.Errorf("marker dir survived batch delete: %v", err)
	}
}

// TestResponseHeaderOverrides: response-* query parameters (used on presigned
// GETs) override the returned headers, including over a directory marker.
func TestResponseHeaderOverrides(t *testing.T) {
	s, _ := testServer(t)
	q := url.Values{
		"response-content-type":        {"application/json"},
		"response-content-disposition": {`attachment; filename="h.json"`},
		"response-cache-control":       {"no-cache"},
	}.Encode()

	rec := doRequest(t, s, "GET", "/test-bucket/hello.txt?"+q)
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want the override application/json", got)
	}
	if got := rec.Header().Get("Content-Disposition"); got != `attachment; filename="h.json"` {
		t.Errorf("Content-Disposition = %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("Cache-Control = %q", got)
	}
	if rec.Body.String() != "hello world\n" {
		t.Errorf("body = %q", rec.Body.String())
	}

	// the same override applies to a directory marker's content type
	if rec := doPut(t, s, "/test-bucket/dir/", "", nil); rec.Code != 200 {
		t.Fatalf("marker put = %d", rec.Code)
	}
	rec = doRequest(t, s, "GET", "/test-bucket/dir/?response-content-type=text/plain")
	if got := rec.Header().Get("Content-Type"); got != "text/plain" {
		t.Errorf("marker Content-Type = %q, want override text/plain", got)
	}
}
