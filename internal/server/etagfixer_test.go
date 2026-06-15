package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestETagFixerWritePath: a handler that writes a body without an explicit
// WriteHeader still gets its ETag casing fixed (fix runs on first Write).
func TestETagFixerWritePath(t *testing.T) {
	h := fixETagCase(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"xyz"`) // stored canonical as "Etag"
		w.Write([]byte("body"))         // no WriteHeader; implicit 200
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/x", nil))

	if _, canonical := rawHeader(rec.Header(), "Etag"); canonical {
		t.Error(`Write path left canonical "Etag"`)
	}
	if v, ok := rawHeader(rec.Header(), "ETag"); !ok || v != `"xyz"` {
		t.Errorf(`ETag after Write = %v, want exact-case`, rec.Header())
	}
}

// TestETagFixerUnwrap: Unwrap exposes the wrapped writer so http's
// ResponseController can reach the underlying Flusher/etc.
func TestETagFixerUnwrap(t *testing.T) {
	rec := httptest.NewRecorder()
	e := &etagFixer{ResponseWriter: rec}
	if e.Unwrap() != rec {
		t.Error("Unwrap did not return the wrapped ResponseWriter")
	}
}
