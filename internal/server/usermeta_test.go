package server

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// metaHeader reads an x-amz-meta-* response value case-insensitively. The
// server emits lowercase keys (matching S3), which http.Header.Get would miss
// because it canonicalizes the lookup to "X-Amz-Meta-...".
func metaHeader(h http.Header, name string) string {
	for k, v := range h {
		if strings.EqualFold(k, "x-amz-meta-"+name) && len(v) > 0 {
			return v[0]
		}
	}
	return ""
}

func TestContentTypeAndUserMetaRoundtrip(t *testing.T) {
	s, _ := testServer(t)
	headers := map[string]string{
		"Content-Type":    "application/json",
		"X-Amz-Meta-Team": "platform",
		"X-Amz-Meta-Env":  "prod",
	}
	if rec := doPut(t, s, "/test-bucket/doc.bin", `{"k":1}`, headers); rec.Code != 200 {
		t.Fatalf("put = %d", rec.Code)
	}

	for _, method := range []string{"GET", "HEAD"} {
		rec := doRequest(t, s, method, "/test-bucket/doc.bin")
		if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
			t.Errorf("%s Content-Type = %q, want application/json (not extension-guessed)", method, ct)
		}
		if v := metaHeader(rec.Header(), "Team"); v != "platform" {
			t.Errorf("%s meta team = %q", method, v)
		}
		if v := metaHeader(rec.Header(), "Env"); v != "prod" {
			t.Errorf("%s meta env = %q", method, v)
		}
		// keys must be emitted lowercase like S3, not Go-canonicalized
		if _, canonical := rawHeader(rec.Header(), "X-Amz-Meta-Team"); canonical {
			t.Errorf("%s emitted canonical X-Amz-Meta-Team; S3 returns it lowercase", method)
		}
		if _, lower := rawHeader(rec.Header(), "x-amz-meta-team"); !lower {
			t.Errorf("%s did not emit lowercase x-amz-meta-team", method)
		}
	}
}

func TestUserMetaLostOnExternalModification(t *testing.T) {
	s, dir := testServer(t)
	headers := map[string]string{"Content-Type": "application/json", "X-Amz-Meta-K": "v"}
	if rec := doPut(t, s, "/test-bucket/j.txt", "orig", headers); rec.Code != 200 {
		t.Fatal("put failed")
	}
	// jester rewrites the file under us
	if err := os.WriteFile(filepath.Join(dir, "test-bucket", "j.txt"), []byte("tampered!!"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := doRequest(t, s, "GET", "/test-bucket/j.txt")
	if v := metaHeader(rec.Header(), "K"); v != "" {
		t.Errorf("stale user meta served after external change: %q", v)
	}
	// content type falls back to extension guess (.txt)
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("Content-Type after change = %q, want text/plain*", ct)
	}
}

func TestMetadataTooLarge(t *testing.T) {
	s, _ := testServer(t)
	big := strings.Repeat("x", maxUserMetaBytes+1)
	checkError(t, doPut(t, s, "/test-bucket/big.txt", "x", map[string]string{"X-Amz-Meta-Blob": big}), 400, "MetadataTooLarge")
}

func TestCopyMetadataDirective(t *testing.T) {
	s, _ := testServer(t)
	// source with stored metadata
	if rec := doPut(t, s, "/test-bucket/src.bin", "data", map[string]string{
		"Content-Type": "application/json", "X-Amz-Meta-Origin": "src",
	}); rec.Code != 200 {
		t.Fatal("source put failed")
	}

	// COPY (default): inherits source metadata
	if rec := doCopy(t, s, "/test-bucket/copied.bin", "/test-bucket/src.bin", nil); rec.Code != 200 {
		t.Fatalf("copy = %d", rec.Code)
	}
	rec := doRequest(t, s, "GET", "/test-bucket/copied.bin")
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("COPY Content-Type = %q, want inherited application/json", ct)
	}
	if v := metaHeader(rec.Header(), "Origin"); v != "src" {
		t.Errorf("COPY meta = %q, want inherited src", v)
	}

	// REPLACE: request metadata wins, source ignored
	rec = doCopy(t, s, "/test-bucket/replaced.bin", "/test-bucket/src.bin", map[string]string{
		"X-Amz-Metadata-Directive": "REPLACE",
		"Content-Type":             "text/csv",
		"X-Amz-Meta-Origin":        "dst",
	})
	if rec.Code != 200 {
		t.Fatalf("replace copy = %d", rec.Code)
	}
	rec = doRequest(t, s, "GET", "/test-bucket/replaced.bin")
	if ct := rec.Header().Get("Content-Type"); ct != "text/csv" {
		t.Errorf("REPLACE Content-Type = %q, want text/csv", ct)
	}
	if v := metaHeader(rec.Header(), "Origin"); v != "dst" {
		t.Errorf("REPLACE meta = %q, want dst", v)
	}
}
