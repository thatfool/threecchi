package server

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

const testHostname = "s3.example.com"

// TestVirtualHostedGetObject routes the bucket from the Host subdomain and
// the whole path as the key.
func TestVirtualHostedGetObject(t *testing.T) {
	s, _ := testServer(t)
	s.hostname = testHostname
	rec := doRequest(t, s, "GET", "http://test-bucket.s3.example.com/hello.txt")
	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Body.String(); got != "hello world\n" {
		t.Errorf("body = %q", got)
	}
}

// TestVirtualHostedListObjects: a bare path under the bucket host lists it.
func TestVirtualHostedListObjects(t *testing.T) {
	s, _ := testServer(t)
	s.hostname = testHostname
	rec := doRequest(t, s, "GET", "http://test-bucket.s3.example.com/")
	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "hello.txt") {
		t.Errorf("listing missing hello.txt: %s", rec.Body.String())
	}
}

// TestVirtualHostedPortIgnored: a Host with a port still matches.
func TestVirtualHostedPortIgnored(t *testing.T) {
	s, _ := testServer(t)
	s.hostname = testHostname
	rec := doRequest(t, s, "GET", "http://test-bucket.s3.example.com:9000/hello.txt")
	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

// TestPathStyleAlongsideHostname: the bare endpoint and unrelated hosts still
// route path style when a hostname is configured.
func TestPathStyleAlongsideHostname(t *testing.T) {
	s, _ := testServer(t)
	s.hostname = testHostname
	for _, host := range []string{"s3.example.com", "127.0.0.1:9000", "threecchi.test"} {
		rec := doRequest(t, s, "GET", "http://"+host+"/test-bucket/hello.txt")
		if rec.Code != 200 {
			t.Errorf("host %q path style = %d, want 200", host, rec.Code)
		}
	}
}

// TestVirtualHostedIgnoredWithoutConfig: with no hostname configured a
// subdomain Host is treated as path style, so the key becomes the bucket.
func TestVirtualHostedIgnoredWithoutConfig(t *testing.T) {
	s, _ := testServer(t) // hostname unset
	rec := doRequest(t, s, "GET", "http://test-bucket.s3.example.com/hello.txt")
	// "hello.txt" is read as the bucket name -> no such bucket
	checkError(t, rec, 404, "NoSuchBucket")
}

// TestVirtualHostedScope verifies scope enforcement keeps the bucket from the
// host when checking the resource path.
func TestVirtualHostedScope(t *testing.T) {
	for _, tc := range []struct {
		name string
		read []string
		want int
	}{
		{"allowed", []string{"test-bucket/.*"}, 200},
		{"denied", []string{"other-bucket/.*"}, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := authedServer(t, tc.read, nil)
			s.hostname = testHostname
			req := httptest.NewRequest("GET", "http://test-bucket.s3.example.com/hello.txt", nil)
			req.Header.Set("X-Amz-Content-Sha256", emptyPayload)
			creds := aws.Credentials{AccessKeyID: testAccessKey, SecretAccessKey: testSecret}
			if err := v4.NewSigner().SignHTTP(t.Context(), creds, req, emptyPayload, "s3", "us-east-1", time.Now()); err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Errorf("status = %d, want %d", rec.Code, tc.want)
			}
		})
	}
}
