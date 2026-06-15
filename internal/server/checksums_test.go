package main

import (
	"crypto/md5"
	"encoding/base64"
	"encoding/binary"
	"hash/crc32"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

// crc32B64 is the base64 IEEE CRC32 of s, as S3 clients encode it.
func crc32B64(s string) string {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], crc32.ChecksumIEEE([]byte(s)))
	return base64.StdEncoding.EncodeToString(b[:])
}

// md5B64 is the base64 MD5 of s, the Content-MD5 encoding.
func md5B64(s string) string {
	sum := md5.Sum([]byte(s))
	return base64.StdEncoding.EncodeToString(sum[:])
}

// TestCRC64NVME pins the implementation to the standard check value: the
// CRC-64/NVME of "123456789" is 0xae8b14860a799888.
func TestCRC64NVME(t *testing.T) {
	h := checksumAlgos["crc64nvme"]()
	h.Write([]byte("123456789"))
	got := binary.BigEndian.Uint64(h.Sum(nil))
	if got != 0xae8b14860a799888 {
		t.Errorf("CRC64NVME check = %#016x, want 0xae8b14860a799888", got)
	}
}

// signedPutH signs a plain PUT with extra headers and runs it through the
// authed server, returning the recorder.
func signedPutH(t *testing.T, s *server, key, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("PUT", "http://threecchi.test/test-bucket/"+key, strings.NewReader(body))
	req.Header.Set("X-Amz-Content-Sha256", "UNSIGNED-PAYLOAD")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	creds := aws.Credentials{AccessKeyID: testAccessKey, SecretAccessKey: testSecret}
	if err := v4.NewSigner().SignHTTP(t.Context(), creds, req, "UNSIGNED-PAYLOAD", "s3", "us-east-1", time.Now()); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func TestPutHeaderChecksum(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	body := "payload validated by a header checksum"

	// matching crc32 header succeeds
	if rec := signedPutH(t, s, "ok.txt", body, map[string]string{"X-Amz-Checksum-Crc32": crc32B64(body)}); rec.Code != 200 {
		t.Fatalf("matching checksum = %d, body %s", rec.Code, rec.Body)
	}
	// wrong crc32 header is rejected
	rec := signedPutH(t, s, "bad.txt", body, map[string]string{"X-Amz-Checksum-Crc32": crc32B64("different")})
	checkError(t, rec, 400, "BadDigest")
}

func TestPutContentMD5(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	body := "content checked by md5"
	good := md5B64(body)

	if rec := signedPutH(t, s, "md5.txt", body, map[string]string{"Content-MD5": good}); rec.Code != 200 {
		t.Fatalf("matching Content-MD5 = %d, body %s", rec.Code, rec.Body)
	}
	rec := signedPutH(t, s, "md5bad.txt", body, map[string]string{"Content-MD5": md5B64("other")})
	checkError(t, rec, 400, "BadDigest")
	// malformed Content-MD5 is InvalidDigest
	rec = signedPutH(t, s, "md5junk.txt", body, map[string]string{"Content-MD5": "not-base64!!"})
	checkError(t, rec, 400, "InvalidDigest")
}

func TestChunkedTrailerChecksumMismatch(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	payload := "trailer checksum should be validated"
	encoded := awsChunkedEncode(payload, map[string]string{"x-amz-checksum-crc32": crc32B64("wrong data")})

	req := httptest.NewRequest("PUT", "http://threecchi.test/test-bucket/mismatch.txt", strings.NewReader(encoded))
	req.Header.Set("Content-Encoding", "aws-chunked")
	req.Header.Set("X-Amz-Content-Sha256", "STREAMING-UNSIGNED-PAYLOAD-TRAILER")
	req.Header.Set("X-Amz-Trailer", "x-amz-checksum-crc32")
	creds := aws.Credentials{AccessKeyID: testAccessKey, SecretAccessKey: testSecret}
	if err := v4.NewSigner().SignHTTP(t.Context(), creds, req,
		"STREAMING-UNSIGNED-PAYLOAD-TRAILER", "s3", "us-east-1", time.Now()); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	checkError(t, rec, 400, "BadDigest")
}
