package awschunked

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

const (
	testScope = "20130524/us-east-1/s3/aws4_request"
	testDate  = "20130524T000000Z"
)

var testKey = []byte("signing-key")

// signChunk reproduces the per-chunk signature so the test can frame a valid
// streaming-signed body, independently of the reader under test.
func signChunk(prevSig string, data []byte) string {
	dh := sha256.Sum256(data)
	sts := strings.Join([]string{
		"AWS4-HMAC-SHA256-PAYLOAD", testDate, testScope, prevSig,
		"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		hex.EncodeToString(dh[:]),
	}, "\n")
	m := hmac.New(sha256.New, testKey)
	m.Write([]byte(sts))
	return hex.EncodeToString(m.Sum(nil))
}

func TestSignedChunkedReader(t *testing.T) {
	const seed = "seedsignature"
	data := []byte("hello world")

	sig1 := signChunk(seed, data)
	sig2 := signChunk(sig1, nil) // terminating zero chunk signs the empty payload
	stream := fmt.Sprintf("%x;chunk-signature=%s\r\n%s\r\n0;chunk-signature=%s\r\nx-amz-checksum-crc32:abc==\r\n\r\n",
		len(data), sig1, data, sig2)

	r := NewSignedChunkedReader(strings.NewReader(stream), NewChunkVerifier(testKey, testScope, testDate, seed))
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != "hello world" {
		t.Errorf("decoded %q, want %q", got, "hello world")
	}
	if tr := r.Trailers().Get("X-Amz-Checksum-Crc32"); tr != "abc==" {
		t.Errorf("trailer = %q, want abc==", tr)
	}
}

func TestSignedChunkedReaderBadSignature(t *testing.T) {
	data := []byte("payload")
	stream := fmt.Sprintf("%x;chunk-signature=%s\r\n%s\r\n", len(data), "deadbeef", data)

	r := NewSignedChunkedReader(strings.NewReader(stream), NewChunkVerifier(testKey, testScope, testDate, "seed"))
	if _, err := io.ReadAll(r); !errors.Is(err, ErrChunkSignature) {
		t.Errorf("err = %v, want ErrChunkSignature", err)
	}
}
