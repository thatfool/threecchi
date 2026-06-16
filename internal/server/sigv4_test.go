package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"codeberg.org/snokatt/threecchi/internal/store"
	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
)

const (
	testAccessKey = "AKIDEXAMPLE0000000000"
	testSecret    = "wJalrXUtnFEMI0000000000000000000EXAMPLEKEY"
)

// authedServer returns a non-anonymous server with one registered key whose
// scopes default to full access, plus the temp dir.
func authedServer(t *testing.T, read, write []string) (*server, string) {
	t.Helper()
	s, dir := testServer(t)
	s.anonymous = false
	if read == nil {
		read = []string{".*"}
	}
	if write == nil {
		write = []string{".*"}
	}
	if err := s.st.PutAPIKey(store.APIKey{ID: testAccessKey, Secret: testSecret, Read: read, Write: write, Created: time.Now()}); err != nil {
		t.Fatal(err)
	}
	return s, dir
}

// authedSDKClient wires a real aws-sdk-go-v2 client (which signs with SigV4)
// to a non-anonymous server. region is the credential-scope region the
// client signs with, independent of what the server is configured to report.
func authedSDKClient(t *testing.T, s *server, region, secret string) *s3.Client {
	t.Helper()
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	return s3.New(s3.Options{
		BaseEndpoint: aws.String(ts.URL),
		Region:       region,
		UsePathStyle: true,
		Credentials:  aws.NewCredentialsCache(staticCreds{testAccessKey, secret}),
	})
}

type staticCreds struct{ id, secret string }

func (c staticCreds) Retrieve(context.Context) (aws.Credentials, error) {
	return aws.Credentials{AccessKeyID: c.id, SecretAccessKey: c.secret}, nil
}

func TestSDKAuthReadOps(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	client := authedSDKClient(t, s, "us-east-1", testSecret)
	ctx := t.Context()

	if _, err := client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String("test-bucket"), Key: aws.String("hello.txt"),
	}); err != nil {
		t.Errorf("authed GetObject: %v", err)
	}
	if _, err := client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String("test-bucket")}); err != nil {
		t.Errorf("authed HeadBucket: %v", err)
	}
	if _, err := client.ListBuckets(ctx, &s3.ListBucketsInput{}); err != nil {
		t.Errorf("authed ListBuckets: %v", err)
	}
}

// TestSDKAuthRegionUnset: with no region configured, a client signing for any
// region still verifies. We stay region-agnostic until the operator opts in.
func TestSDKAuthRegionUnset(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	client := authedSDKClient(t, s, "eu-west-1", testSecret) // signs eu-west-1 scope
	if _, err := client.GetObject(t.Context(), &s3.GetObjectInput{
		Bucket: aws.String("test-bucket"), Key: aws.String("hello.txt"),
	}); err != nil {
		t.Errorf("cross-region signed GetObject should verify when region unset: %v", err)
	}
}

// TestSDKAuthRegionEnforced: once a region is configured, a mismatched
// credential-scope region is rejected as real S3 does, while the matching
// region still verifies.
func TestSDKAuthRegionEnforced(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	if err := s.st.SetConfig("region", "us-east-1"); err != nil {
		t.Fatal(err)
	}
	s.region = s.st.Region()
	s.enforcedRegion, _ = s.st.EnforcedRegion()

	mismatch := authedSDKClient(t, s, "eu-west-1", testSecret)
	_, err := mismatch.GetObject(t.Context(), &s3.GetObjectInput{
		Bucket: aws.String("test-bucket"), Key: aws.String("hello.txt"),
	})
	assertAPICode(t, err, "AuthorizationHeaderMalformed")

	match := authedSDKClient(t, s, "us-east-1", testSecret)
	if _, err := match.GetObject(t.Context(), &s3.GetObjectInput{
		Bucket: aws.String("test-bucket"), Key: aws.String("hello.txt"),
	}); err != nil {
		t.Errorf("matching-region GetObject should verify: %v", err)
	}
}

func TestSDKAuthWrongSecret(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	client := authedSDKClient(t, s, "us-east-1", "the-wrong-secret")
	_, err := client.GetObject(t.Context(), &s3.GetObjectInput{
		Bucket: aws.String("test-bucket"), Key: aws.String("hello.txt"),
	})
	assertAPICode(t, err, "SignatureDoesNotMatch")
}

func TestSDKAuthScopeDenied(t *testing.T) {
	s, _ := authedServer(t, []string{"other-bucket/.*"}, nil)
	client := authedSDKClient(t, s, "us-east-1", testSecret)
	_, err := client.GetObject(t.Context(), &s3.GetObjectInput{
		Bucket: aws.String("test-bucket"), Key: aws.String("hello.txt"),
	})
	assertAPICode(t, err, "AccessDenied")
}

func TestSDKAuthAnonymousRejected(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	client := s3.New(s3.Options{
		BaseEndpoint: aws.String(ts.URL), Region: "us-east-1",
		UsePathStyle: true, Credentials: aws.AnonymousCredentials{},
	})
	_, err := client.GetObject(t.Context(), &s3.GetObjectInput{
		Bucket: aws.String("test-bucket"), Key: aws.String("hello.txt"),
	})
	assertAPICode(t, err, "AccessDenied")
}

// signed PUT via the standalone signer keeps the payload plain (no
// aws-chunked, which is phase 7) so the write path exercises auth cleanly.
func signedPut(t *testing.T, s *server, key, body string) *httptest.ResponseRecorder {
	t.Helper()
	hash := sha256.Sum256([]byte(body))
	payloadHash := hex.EncodeToString(hash[:])
	req := httptest.NewRequest("PUT", "http://threecchi.test/test-bucket/"+key, strings.NewReader(body))
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	creds := aws.Credentials{AccessKeyID: testAccessKey, SecretAccessKey: testSecret}
	if err := v4.NewSigner().SignHTTP(t.Context(), creds, req, payloadHash, "s3", "us-east-1", time.Now()); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func TestSigV4WriteScope(t *testing.T) {
	// read-only key: write is denied even though the signature is valid
	ro, _ := authedServer(t, []string{".*"}, []string{})
	if rec := signedPut(t, ro, "denied.txt", "nope"); rec.Code != 403 {
		t.Errorf("read-only key PUT = %d, want 403", rec.Code)
	} else {
		checkError(t, rec, 403, "AccessDenied")
	}

	// key with matching write scope succeeds and the object lands
	rw, dir := authedServer(t, nil, []string{"test-bucket/.*"})
	if rec := signedPut(t, rw, "ok.txt", "stored under auth"); rec.Code != 200 {
		t.Fatalf("authed PUT = %d, want 200", rec.Code)
	}
	got := statFor(t, dir+"/test-bucket/ok.txt")
	if got.Size() != int64(len("stored under auth")) {
		t.Errorf("written size = %d", got.Size())
	}
}

func TestSigV4MalformedAndUnknownKey(t *testing.T) {
	s, _ := authedServer(t, nil, nil)

	// garbled Authorization header
	req := httptest.NewRequest("GET", "http://threecchi.test/test-bucket/hello.txt", nil)
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 not a valid header")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	checkError(t, rec, 400, "AuthorizationHeaderMalformed")

	// well-formed signature but the access key id is unknown
	req = httptest.NewRequest("GET", "http://threecchi.test/test-bucket/hello.txt", nil)
	req.Header.Set("X-Amz-Content-Sha256", emptyPayload)
	creds := aws.Credentials{AccessKeyID: "AKIDUNKNOWN000000", SecretAccessKey: "whatever"}
	if err := v4.NewSigner().SignHTTP(t.Context(), creds, req, emptyPayload, "s3", "us-east-1", time.Now()); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	checkError(t, rec, 403, "InvalidAccessKeyId")
}

// emptyPayload is the SHA256 of an empty body.
const emptyPayload = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

func assertAPICode(t *testing.T, err error, code string) {
	t.Helper()
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) || apiErr.ErrorCode() != code {
		t.Errorf("error = %v, want code %q", err, code)
	}
}
