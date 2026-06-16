package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func presignClient(t *testing.T, s *server) (*s3.PresignClient, string) {
	t.Helper()
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	client := s3.New(s3.Options{
		BaseEndpoint: aws.String(ts.URL),
		Region:       "us-east-1",
		UsePathStyle: true,
		Credentials:  aws.NewCredentialsCache(staticCreds{testAccessKey, testSecret}),
	})
	return s3.NewPresignClient(client), ts.URL
}

func TestPresignedGetObject(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	ps, _ := presignClient(t, s)

	req, err := ps.PresignGetObject(t.Context(), &s3.GetObjectInput{
		Bucket: aws.String("test-bucket"), Key: aws.String("hello.txt"),
	})
	if err != nil {
		t.Fatal(err)
	}

	resp, err := http.Get(req.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, body = %s", resp.StatusCode, body)
	}
	if string(body) != "hello world\n" {
		t.Errorf("body = %q", body)
	}
}

// TestPresignedRegionEnforced: with a region configured, a presigned URL whose
// credential scope names a different region is refused (400), as real S3 does.
func TestPresignedRegionEnforced(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	if err := s.st.SetConfig("region", "us-east-1"); err != nil {
		t.Fatal(err)
	}
	s.region = s.st.Region()
	s.enforcedRegion, _ = s.st.EnforcedRegion()

	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	client := s3.New(s3.Options{
		BaseEndpoint: aws.String(ts.URL),
		Region:       "eu-west-1", // signs eu-west-1 scope, mismatching the server
		UsePathStyle: true,
		Credentials:  aws.NewCredentialsCache(staticCreds{testAccessKey, testSecret}),
	})
	req, err := s3.NewPresignClient(client).PresignGetObject(t.Context(), &s3.GetObjectInput{
		Bucket: aws.String("test-bucket"), Key: aws.String("hello.txt"),
	})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get(req.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Errorf("mismatched-region presigned status = %d, want 400", resp.StatusCode)
	}
}

func TestPresignedScopeDenied(t *testing.T) {
	s, _ := authedServer(t, []string{"other-bucket/.*"}, nil)
	ps, _ := presignClient(t, s)

	req, err := ps.PresignGetObject(t.Context(), &s3.GetObjectInput{
		Bucket: aws.String("test-bucket"), Key: aws.String("hello.txt"),
	})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get(req.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Errorf("status = %d, want 403", resp.StatusCode)
	}
}

func TestPresignedTampered(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	ps, _ := presignClient(t, s)
	req, err := ps.PresignGetObject(t.Context(), &s3.GetObjectInput{
		Bucket: aws.String("test-bucket"), Key: aws.String("hello.txt"),
	})
	if err != nil {
		t.Fatal(err)
	}
	// flip the object so the signed canonical request no longer matches
	tampered := strings.Replace(req.URL, "hello.txt", "secret.txt", 1)
	resp, err := http.Get(tampered)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Errorf("tampered URL status = %d, want 403", resp.StatusCode)
	}
}

// TestPresignedExpired backdates the signing time so the URL is already past
// its window when it reaches the server, without sleeping in the test.
func TestPresignedExpired(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)

	req := httptest.NewRequest("GET", ts.URL+"/test-bucket/hello.txt", nil)
	req.RequestURI = ""
	q := req.URL.Query()
	q.Set("X-Amz-Expires", "60")
	req.URL.RawQuery = q.Encode()
	creds := aws.Credentials{AccessKeyID: testAccessKey, SecretAccessKey: testSecret}
	signedURL, _, err := v4.NewSigner().PresignHTTP(
		t.Context(), creds, req, "UNSIGNED-PAYLOAD", "s3", "us-east-1", time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}

	resp, err := http.Get(signedURL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 403 || !strings.Contains(string(body), "Request has expired") {
		t.Errorf("expired presign: status = %d, body = %s", resp.StatusCode, body)
	}
}
