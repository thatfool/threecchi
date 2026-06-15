package server

import (
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// Concurrency tests. Run under the race detector (make race / go test -race),
// where they drive the server's shared state — writeMu, the sqlite store, the
// filesystem — from many goroutines to surface data races, deadlocks, and
// broken atomicity (the If-None-Match:* lock letting two writers win, torn
// object content, divergent metadata).

func concurrently(n int, fn func(i int)) {
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) { defer wg.Done(); fn(i) }(i)
	}
	wg.Wait()
}

// TestConcurrentExclusiveCreate tests object locks under contention: many
// PUTs with If-None-Match:* race for one key; exactly one may win.
func TestConcurrentExclusiveCreate(t *testing.T) {
	s, _ := testServer(t)
	const n = 500
	var wins, conflicts, other int64
	concurrently(n, func(i int) {
		req := httptest.NewRequest("PUT", "/test-bucket/lock.tflock",
			strings.NewReader(fmt.Sprintf("holder-%d", i)))
		req.Header.Set("If-None-Match", "*")
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		switch rec.Code {
		case 200:
			atomic.AddInt64(&wins, 1)
		case 412:
			atomic.AddInt64(&conflicts, 1)
		default:
			atomic.AddInt64(&other, 1)
		}
	})
	if wins != 1 || conflicts != n-1 || other != 0 {
		t.Errorf("If-None-Match:* race: wins=%d conflicts=%d other=%d; want 1/%d/0",
			wins, conflicts, other, n-1)
	}
}

// TestConcurrentBucketCreate: racing CreateBucket on one name yields a single
// winner, the rest BucketAlreadyOwnedByYou (409).
func TestConcurrentBucketCreate(t *testing.T) {
	s, _ := testServer(t)
	const n = 500
	var created, existed, other int64
	concurrently(n, func(i int) {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest("PUT", "/raced-bucket", nil))
		switch rec.Code {
		case 200:
			atomic.AddInt64(&created, 1)
		case 409:
			atomic.AddInt64(&existed, 1)
		default:
			atomic.AddInt64(&other, 1)
		}
	})
	if created != 1 || existed != n-1 || other != 0 {
		t.Errorf("CreateBucket race: created=%d existed=%d other=%d; want 1/%d/0",
			created, existed, other, n-1)
	}
}

// TestConcurrentOverwrite: racing PUTs to one key must never tear content — the
// final object equals exactly one writer's complete body.
func TestConcurrentOverwrite(t *testing.T) {
	s, _ := testServer(t)
	const n = 500
	bodies := make([]string, n)
	valid := make(map[string]bool, n)
	for i := range bodies {
		bodies[i] = fmt.Sprintf("body-%04d-%s", i, strings.Repeat("x", 256))
		valid[bodies[i]] = true
	}
	var failed int64
	concurrently(n, func(i int) {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest("PUT", "/test-bucket/hot.bin", strings.NewReader(bodies[i])))
		if rec.Code != 200 {
			atomic.AddInt64(&failed, 1)
		}
	})
	if failed != 0 {
		t.Errorf("%d concurrent overwrites failed", failed)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("GET", "/test-bucket/hot.bin", nil))
	if got := rec.Body.String(); !valid[got] {
		t.Errorf("final object is not one complete written body (len=%d)", len(got))
	}
}

// TestConcurrentMixedOps throws a churn of PUT/GET/DELETE at a small key set:
// no request may 5xx (which would mean a panic or an unhandled races), and the
// race detector watches the shared paths (pruneEmptyParents, the store).
func TestConcurrentMixedOps(t *testing.T) {
	s, _ := testServer(t)
	const n = 500
	var serverErrors int64
	concurrently(n, func(i int) {
		key := fmt.Sprintf("/test-bucket/churn/k%d", i%6)
		method := []string{"PUT", "GET", "DELETE"}[i%3]
		var body *strings.Reader
		if method == "PUT" {
			body = strings.NewReader(fmt.Sprintf("v%d", i))
		}
		rec := httptest.NewRecorder()
		if body != nil {
			s.ServeHTTP(rec, httptest.NewRequest(method, key, body))
		} else {
			s.ServeHTTP(rec, httptest.NewRequest(method, key, nil))
		}
		if rec.Code >= 500 {
			atomic.AddInt64(&serverErrors, 1)
		}
	})
	if serverErrors != 0 {
		t.Errorf("mixed concurrent ops produced %d server errors (5xx)", serverErrors)
	}
}

// TestConcurrentLazyETag stresses the lazy ETag path, which hashes and upserts
// outside writeMu: a file placed directly on disk is fetched concurrently, and
// every GET must return the same non-empty ETag.
func TestConcurrentLazyETag(t *testing.T) {
	s, dir := testServer(t)
	content := []byte(strings.Repeat("concurrent etag payload\n", 100))
	if err := os.WriteFile(filepath.Join(dir, "test-bucket", "lazy.bin"), content, 0o644); err != nil {
		t.Fatal(err)
	}
	const n = 500
	etags := make([]string, n)
	concurrently(n, func(i int) {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest("GET", "/test-bucket/lazy.bin", nil))
		if rec.Code == 200 {
			etags[i] = rec.Header().Get("ETag")
		}
	})
	want := etags[0]
	for i, e := range etags {
		if e == "" || e != want {
			t.Errorf("lazy ETag GET %d = %q, want consistent non-empty %q", i, e, want)
		}
	}
}
