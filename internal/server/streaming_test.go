package server

import (
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

// signatureFromAuth extracts the hex Signature value from an Authorization header.
func signatureFromAuth(h string) string {
	for _, part := range strings.Split(h, ",") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(part), "Signature="); ok {
			return v
		}
	}
	return ""
}

// streamingRequest header-signs a STREAMING-AWS4-HMAC-SHA256-PAYLOAD PUT and
// frames the data into signed chunks using the real aws-sdk stream signer.
// The returned decoded slice is the expected stored content.
func streamingRequest(t *testing.T, secret, target string, chunks [][]byte) (*http.Request, []byte) {
	t.Helper()
	t0 := time.Now().UTC().Truncate(time.Second)
	const region = "us-east-1"
	var decoded []byte
	for _, c := range chunks {
		decoded = append(decoded, c...)
	}

	// header signing with ContentLength 0 keeps content-length out of the
	// signed set, so the body can be assembled after the seed is known
	req := httptest.NewRequest("PUT", "http://threecchi.test"+target, nil)
	req.Header.Set("Content-Encoding", "aws-chunked")
	req.Header.Set("X-Amz-Content-Sha256", "STREAMING-AWS4-HMAC-SHA256-PAYLOAD")
	req.Header.Set("X-Amz-Decoded-Content-Length", strconv.Itoa(len(decoded)))
	creds := aws.Credentials{AccessKeyID: testAccessKey, SecretAccessKey: secret}
	if err := v4.NewSigner().SignHTTP(t.Context(), creds, req,
		"STREAMING-AWS4-HMAC-SHA256-PAYLOAD", "s3", region, t0); err != nil {
		t.Fatal(err)
	}

	seed, err := hex.DecodeString(signatureFromAuth(req.Header.Get("Authorization")))
	if err != nil {
		t.Fatal(err)
	}
	ss := v4.NewStreamSigner(creds, "s3", region, seed)
	var body strings.Builder
	for _, ch := range chunks {
		sig, err := ss.GetSignature(t.Context(), nil, ch, t0)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&body, "%x;chunk-signature=%s\r\n%s\r\n", len(ch), hex.EncodeToString(sig), ch)
	}
	finalSig, err := ss.GetSignature(t.Context(), nil, nil, t0)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(&body, "0;chunk-signature=%s\r\n\r\n", hex.EncodeToString(finalSig))

	req.Body = io.NopCloser(strings.NewReader(body.String()))
	req.ContentLength = int64(body.Len())
	return req, decoded
}

func TestPutStreamingSigned(t *testing.T) {
	s, dir := authedServer(t, nil, nil)
	req, decoded := streamingRequest(t, testSecret, "/test-bucket/signed.txt", [][]byte{
		[]byte("the first signed chunk of the payload, "),
		[]byte("then the second and final chunk."),
	})

	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("streaming-signed PUT = %d, body %s", rec.Code, rec.Body)
	}
	got, err := os.ReadFile(dir + "/test-bucket/signed.txt")
	if err != nil || string(got) != string(decoded) {
		t.Fatalf("stored = %q (err %v), want %q", got, err, decoded)
	}
}

// TestPutStreamingSignedTampered corrupts a chunk's data after signing; the
// recomputed data hash breaks the chain, so the write is rejected.
func TestPutStreamingSignedTampered(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	req, _ := streamingRequest(t, testSecret, "/test-bucket/tampered.txt", [][]byte{
		[]byte("original chunk data here"),
	})
	raw, _ := io.ReadAll(req.Body)
	flipped := strings.Replace(string(raw), "original", "ORIGINAL", 1)
	req.Body = io.NopCloser(strings.NewReader(flipped))
	req.ContentLength = int64(len(flipped))

	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	checkError(t, rec, 403, "SignatureDoesNotMatch")
}

// TestPutStreamingSignedAnonymous confirms anonymous mode decodes a
// streaming-signed body without verifying its (here bogus) chunk signatures.
func TestPutStreamingSignedAnonymous(t *testing.T) {
	s, dir := testServer(t) // anonymous
	payload := "anon streaming body content"
	body := fmt.Sprintf("%x;chunk-signature=%s\r\n%s\r\n0;chunk-signature=%s\r\n\r\n",
		len(payload), strings.Repeat("0", 64), payload, strings.Repeat("0", 64))

	req := httptest.NewRequest("PUT", "/test-bucket/anon.txt", strings.NewReader(body))
	req.Header.Set("X-Amz-Content-Sha256", "STREAMING-AWS4-HMAC-SHA256-PAYLOAD")
	req.Header.Set("Content-Encoding", "aws-chunked")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("anon streaming PUT = %d, body %s", rec.Code, rec.Body)
	}
	got, err := os.ReadFile(dir + "/test-bucket/anon.txt")
	if err != nil || string(got) != payload {
		t.Fatalf("stored = %q (err %v), want %q", got, err, payload)
	}
}
