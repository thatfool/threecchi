package server

import (
	"encoding/xml"
	"strings"
	"testing"
)

func TestGetBucketLocation(t *testing.T) {
	s, _ := testServer(t)

	rec := doRequest(t, s, "GET", "/test-bucket?location")
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	var lc locationConstraint
	if err := xml.Unmarshal(rec.Body.Bytes(), &lc); err != nil {
		t.Fatal(err)
	}
	// us-east-1 must be reported as an empty LocationConstraint
	if lc.Value != "" {
		t.Errorf("LocationConstraint = %q, want empty", lc.Value)
	}

	checkError(t, doRequest(t, s, "GET", "/absent-bucket?location"), 404, "NoSuchBucket")
}

func TestGetBucketVersioning(t *testing.T) {
	s, _ := testServer(t)

	rec := doRequest(t, s, "GET", "/test-bucket?versioning")
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	if body := rec.Body.String(); !strings.Contains(body, "VersioningConfiguration") || strings.Contains(body, "Status") {
		t.Errorf("body = %s, want empty VersioningConfiguration without Status", body)
	}

	checkError(t, doRequest(t, s, "GET", "/absent-bucket?versioning"), 404, "NoSuchBucket")
}
