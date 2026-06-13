package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func doPut(t *testing.T, s *server, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("PUT", target, strings.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func TestPutGetDeleteRoundtrip(t *testing.T) {
	s, dir := testServer(t)

	if rec := doPut(t, s, "/test-bucket/new/deep/key.txt", "payload", nil); rec.Code != 200 {
		t.Fatalf("put status = %d, body = %s", rec.Code, rec.Body)
	}
	if rec := doRequest(t, s, "GET", "/test-bucket/new/deep/key.txt"); rec.Body.String() != "payload" {
		t.Fatalf("get body = %q", rec.Body.String())
	}

	// overwrite without conditions
	if rec := doPut(t, s, "/test-bucket/new/deep/key.txt", "payload2", nil); rec.Code != 200 {
		t.Fatalf("overwrite status = %d", rec.Code)
	}
	if rec := doRequest(t, s, "GET", "/test-bucket/new/deep/key.txt"); rec.Body.String() != "payload2" {
		t.Fatalf("get after overwrite = %q", rec.Body.String())
	}

	if rec := doRequest(t, s, "DELETE", "/test-bucket/new/deep/key.txt"); rec.Code != 204 {
		t.Fatalf("delete status = %d", rec.Code)
	}
	if rec := doRequest(t, s, "GET", "/test-bucket/new/deep/key.txt"); rec.Code != 404 {
		t.Fatalf("get after delete = %d", rec.Code)
	}
	// empty parent folders are pruned
	if _, err := os.Stat(filepath.Join(dir, "test-bucket", "new")); !os.IsNotExist(err) {
		t.Errorf("empty parent dir survived delete: %v", err)
	}
	// bucket itself must survive
	if _, err := os.Stat(filepath.Join(dir, "test-bucket")); err != nil {
		t.Errorf("bucket dir: %v", err)
	}
}

func TestPutConditionalLockCycle(t *testing.T) {
	s, _ := testServer(t)
	lock := map[string]string{"If-None-Match": "*"}

	if rec := doPut(t, s, "/test-bucket/state.tflock", "locker-1", lock); rec.Code != 200 {
		t.Fatalf("acquire status = %d", rec.Code)
	}
	checkError(t, doPut(t, s, "/test-bucket/state.tflock", "locker-2", lock), 412, "PreconditionFailed")
	if rec := doRequest(t, s, "GET", "/test-bucket/state.tflock"); rec.Body.String() != "locker-1" {
		t.Fatalf("lock content = %q, want locker-1", rec.Body.String())
	}
	if rec := doRequest(t, s, "DELETE", "/test-bucket/state.tflock"); rec.Code != 204 {
		t.Fatalf("unlock status = %d", rec.Code)
	}
	if rec := doPut(t, s, "/test-bucket/state.tflock", "locker-2", lock); rec.Code != 200 {
		t.Fatalf("re-acquire status = %d", rec.Code)
	}
}

func TestPutConditionalRace(t *testing.T) {
	s, _ := testServer(t)
	const n = 8
	codes := make([]int, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = doPut(t, s, "/test-bucket/race.lock", "x", map[string]string{"If-None-Match": "*"}).Code
		}()
	}
	wg.Wait()
	won := 0
	for _, c := range codes {
		switch c {
		case 200:
			won++
		case 412:
		default:
			t.Errorf("unexpected status %d", c)
		}
	}
	if won != 1 {
		t.Errorf("%d writers won the race, want exactly 1", won)
	}
}

func TestPutIfMatch(t *testing.T) {
	s, _ := testServer(t)
	// If-Match: * — object must exist
	checkError(t, doPut(t, s, "/test-bucket/absent.txt", "x", map[string]string{"If-Match": "*"}), 412, "PreconditionFailed")
	if rec := doPut(t, s, "/test-bucket/hello.txt", "updated", map[string]string{"If-Match": "*"}); rec.Code != 200 {
		t.Fatalf("if-match existing status = %d", rec.Code)
	}
	// ETag-valued conditionals compare against the current object
	cur := doRequest(t, s, "GET", "/test-bucket/hello.txt").Header().Get("ETag")
	checkError(t, doPut(t, s, "/test-bucket/hello.txt", "x", map[string]string{"If-Match": `"wrong"`}), 412, "PreconditionFailed")
	if rec := doPut(t, s, "/test-bucket/hello.txt", "matched", map[string]string{"If-Match": cur}); rec.Code != 200 {
		t.Errorf("if-match correct etag = %d", rec.Code)
	}
	// If-None-Match with the current etag must block the overwrite
	cur = doRequest(t, s, "GET", "/test-bucket/hello.txt").Header().Get("ETag")
	checkError(t, doPut(t, s, "/test-bucket/hello.txt", "x", map[string]string{"If-None-Match": cur}), 412, "PreconditionFailed")
	if rec := doPut(t, s, "/test-bucket/hello.txt", "ok", map[string]string{"If-None-Match": `"other"`}); rec.Code != 200 {
		t.Errorf("if-none-match different etag = %d", rec.Code)
	}
}

func TestPutRejections(t *testing.T) {
	s, _ := testServer(t)
	for _, tc := range []struct {
		name    string
		target  string
		headers map[string]string
		status  int
		code    string
	}{
		{"missing bucket", "/absent-bucket/key", nil, 404, "NoSuchBucket"},
		{"traversal key", "/test-bucket/../x", nil, 400, "InvalidArgument"},
		{"marker with body", "/test-bucket/folder/", nil, 400, "InvalidArgument"},
		{"aws-chunked", "/test-bucket/k", map[string]string{"Content-Encoding": "aws-chunked"}, 501, "NotImplemented"},
		{"streaming sha", "/test-bucket/k", map[string]string{"X-Amz-Content-Sha256": "STREAMING-AWS4-HMAC-SHA256-PAYLOAD"}, 501, "NotImplemented"},
		{"user metadata", "/test-bucket/k", map[string]string{"X-Amz-Meta-Team": "x"}, 501, "NotImplemented"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkError(t, doPut(t, s, tc.target, "body", tc.headers), tc.status, tc.code)
		})
	}
}

func TestKeyConflicts(t *testing.T) {
	s, _ := testServer(t)
	// key below an existing object
	checkError(t, doPut(t, s, "/test-bucket/hello.txt/below", "x", nil), 409, "KeyConflict")
	// key that is an existing folder
	checkError(t, doPut(t, s, "/test-bucket/sub", "x", nil), 409, "KeyConflict")
}

func TestDeleteSemantics(t *testing.T) {
	s, _ := testServer(t)
	if rec := doRequest(t, s, "DELETE", "/test-bucket/never-existed"); rec.Code != 204 {
		t.Errorf("delete missing key = %d, want 204", rec.Code)
	}
	checkError(t, doRequest(t, s, "DELETE", "/absent-bucket/key"), 404, "NoSuchBucket")
	// conditional delete: wrong etag blocks, correct etag proceeds
	checkError(t, doRequestH(t, s, "DELETE", "/test-bucket/hello.txt", map[string]string{"If-Match": `"abc"`}), 412, "PreconditionFailed")
	cur := doRequest(t, s, "GET", "/test-bucket/hello.txt").Header().Get("ETag")
	if rec := doRequestH(t, s, "DELETE", "/test-bucket/hello.txt", map[string]string{"If-Match": cur}); rec.Code != 204 {
		t.Errorf("conditional delete correct etag = %d, want 204", rec.Code)
	}
	// If-Match against a missing key is a precondition failure
	checkError(t, doRequestH(t, s, "DELETE", "/test-bucket/gone.txt", map[string]string{"If-Match": `"x"`}), 412, "PreconditionFailed")
	// folder delete is a no-op for now (3e)
	if rec := doRequest(t, s, "DELETE", "/test-bucket/sub/"); rec.Code != 204 {
		t.Errorf("delete folder marker = %d, want 204", rec.Code)
	}
	if rec := doRequest(t, s, "GET", "/test-bucket/sub/nested.bin"); rec.Code != 200 {
		t.Errorf("folder content survived = %d, want 200", rec.Code)
	}
}
