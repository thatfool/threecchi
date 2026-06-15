package server

import (
	"fmt"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

// awsChunkedEncode frames data as a single aws-chunked chunk plus trailers.
func awsChunkedEncode(data string, trailers map[string]string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%x\r\n%s\r\n0\r\n", len(data), data)
	for k, v := range trailers {
		fmt.Fprintf(&b, "%s:%s\r\n", k, v)
	}
	b.WriteString("\r\n")
	return b.String()
}

// TestPutAwsChunkedUnsigned drives the full authenticated write path: header
// SigV4 over the STREAMING-UNSIGNED-PAYLOAD-TRAILER declaration, then chunk
// decoding, then storage of the decoded bytes.
func TestPutAwsChunkedUnsigned(t *testing.T) {
	s, dir := authedServer(t, nil, nil)

	payload := "the real decoded object contents, framed as aws-chunked"
	encoded := awsChunkedEncode(payload, map[string]string{"x-amz-checksum-crc32": crc32B64(payload)})

	req := httptest.NewRequest("PUT", "http://threecchi.test/test-bucket/chunked.txt", strings.NewReader(encoded))
	req.Header.Set("Content-Encoding", "aws-chunked")
	req.Header.Set("X-Amz-Content-Sha256", "STREAMING-UNSIGNED-PAYLOAD-TRAILER")
	req.Header.Set("X-Amz-Decoded-Content-Length", strconv.Itoa(len(payload)))
	req.Header.Set("X-Amz-Trailer", "x-amz-checksum-crc32")
	creds := aws.Credentials{AccessKeyID: testAccessKey, SecretAccessKey: testSecret}
	if err := v4.NewSigner().SignHTTP(t.Context(), creds, req,
		"STREAMING-UNSIGNED-PAYLOAD-TRAILER", "s3", "us-east-1", time.Now()); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("PUT = %d, body %s", rec.Code, rec.Body)
	}
	got, err := os.ReadFile(dir + "/test-bucket/chunked.txt")
	if err != nil || string(got) != payload {
		t.Fatalf("stored = %q (err %v), want %q", got, err, payload)
	}
}
