package main

import (
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

func TestChunkedReader(t *testing.T) {
	for _, tc := range []struct {
		name, enc, want, trailer string
	}{
		{"two chunks with trailer",
			"5\r\nhello\r\n6\r\n world\r\n0\r\nx-amz-checksum-crc32:hQYrAg==\r\n\r\n",
			"hello world", "hQYrAg=="},
		{"no trailer",
			"3\r\nabc\r\n0\r\n\r\n", "abc", ""},
		{"chunk-signature extension ignored",
			"3;chunk-signature=deadbeef\r\nabc\r\n0\r\n\r\n", "abc", ""},
		{"empty payload",
			"0\r\n\r\n", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cr := newChunkedReader(strings.NewReader(tc.enc))
			got, err := io.ReadAll(cr)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if string(got) != tc.want {
				t.Errorf("decoded %q, want %q", got, tc.want)
			}
			if tr := cr.Trailers().Get("X-Amz-Checksum-Crc32"); tr != tc.trailer {
				t.Errorf("trailer = %q, want %q", tr, tc.trailer)
			}
		})
	}
}

func TestChunkedReaderTruncated(t *testing.T) {
	// declares 10 bytes but supplies 3
	cr := newChunkedReader(strings.NewReader("a\r\nabc"))
	if _, err := io.ReadAll(cr); err != io.ErrUnexpectedEOF {
		t.Errorf("err = %v, want ErrUnexpectedEOF", err)
	}
}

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
