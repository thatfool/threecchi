package main

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestStoreConfigRegion(t *testing.T) {
	s, dir := testServer(t)
	if got := s.st.region(); got != "us-east-1" {
		t.Errorf("default region = %q, want us-east-1", got)
	}

	if err := s.st.setConfig("region", "eu-central-1"); err != nil {
		t.Fatal(err)
	}
	if got := s.st.region(); got != "eu-central-1" {
		t.Errorf("region after set = %q", got)
	}

	// an explicitly empty value still resolves to the default
	if err := s.st.setConfig("region", ""); err != nil {
		t.Fatal(err)
	}
	if got := s.st.region(); got != "us-east-1" {
		t.Errorf("region set empty = %q, want default us-east-1", got)
	}
	if err := s.st.setConfig("region", "eu-central-1"); err != nil {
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

func TestStoreAPIKeys(t *testing.T) {
	s, _ := testServer(t)

	k := apiKey{
		id:      "AKID",
		secret:  "shh",
		read:    []string{"bucket/.*"},
		write:   []string{"bucket/private/.*"},
		created: time.Now(),
	}
	if err := s.st.putAPIKey(k); err != nil {
		t.Fatal(err)
	}

	// a second put with the same id is rejected, not silently overwritten
	if err := s.st.putAPIKey(apiKey{id: "AKID", secret: "other", created: time.Now()}); err == nil {
		t.Error("duplicate putAPIKey succeeded, want unique-constraint error")
	}

	got, ok := s.st.getAPIKey("AKID")
	if !ok || got.secret != "shh" || len(got.read) != 1 || got.read[0] != "bucket/.*" ||
		len(got.write) != 1 || got.write[0] != "bucket/private/.*" {
		t.Fatalf("getAPIKey = %+v, %v", got, ok)
	}

	if list := s.st.listAPIKeys(); len(list) != 1 || list[0].id != "AKID" {
		t.Fatalf("listAPIKeys = %+v", list)
	}

	// a key with no scopes round-trips as empty slices, not null
	if err := s.st.putAPIKey(apiKey{id: "BARE", secret: "x", created: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if bare, ok := s.st.getAPIKey("BARE"); !ok || len(bare.read) != 0 || len(bare.write) != 0 {
		t.Errorf("bare key = %+v, %v", bare, ok)
	}

	ok, err := s.st.deleteAPIKey("AKID")
	if err != nil || !ok {
		t.Fatalf("deleteAPIKey = %v, %v", ok, err)
	}
	if _, ok := s.st.getAPIKey("AKID"); ok {
		t.Error("key survived delete")
	}
	if ok, _ := s.st.deleteAPIKey("nope"); ok {
		t.Error("delete of missing key reported success")
	}
}
