package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func corsRequest(s *server, method, target string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func TestCORSPreflight(t *testing.T) {
	s, _ := testServer(t)
	rec := corsRequest(s, "OPTIONS", "/test-bucket/hello.txt", map[string]string{
		"Origin":                         "https://app.example",
		"Access-Control-Request-Method":  "PUT",
		"Access-Control-Request-Headers": "authorization,content-type",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("preflight status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example" {
		t.Errorf("Allow-Origin = %q, want the request origin", got)
	}
	if got := rec.Header().Get("Access-Control-Allow-Methods"); !strings.Contains(got, "PUT") {
		t.Errorf("Allow-Methods = %q, want it to include PUT", got)
	}
	if got := rec.Header().Get("Access-Control-Allow-Headers"); got != "authorization,content-type" {
		t.Errorf("Allow-Headers = %q, want the reflected request headers", got)
	}
	if got := rec.Header().Get("Access-Control-Expose-Headers"); !strings.Contains(got, "ETag") {
		t.Errorf("Expose-Headers = %q, want it to include ETag", got)
	}
}

func TestCORSPreflightBypassesAuth(t *testing.T) {
	s, _ := testServer(t)
	s.anonymous = false // a real preflight carries no credentials
	rec := corsRequest(s, "OPTIONS", "/test-bucket/hello.txt", map[string]string{
		"Origin":                        "https://app.example",
		"Access-Control-Request-Method": "GET",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("unauthenticated preflight status = %d, want 200", rec.Code)
	}
}

func TestCORSActualRequestExposesETag(t *testing.T) {
	s, _ := testServer(t)
	rec := corsRequest(s, "GET", "/test-bucket/hello.txt", map[string]string{
		"Origin": "https://app.example",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("GET status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example" {
		t.Errorf("Allow-Origin = %q on a real request", got)
	}
	if got := rec.Header().Get("Access-Control-Expose-Headers"); !strings.Contains(got, "ETag") {
		t.Errorf("Expose-Headers = %q, want ETag exposed", got)
	}
}

func TestCORSNoOriginUntouched(t *testing.T) {
	s, _ := testServer(t)
	// a non-browser client sends no Origin and must get no CORS headers
	rec := corsRequest(s, "GET", "/test-bucket/hello.txt", nil)
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("Allow-Origin = %q without an Origin request header, want none", got)
	}
}
