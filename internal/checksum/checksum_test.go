package checksum

import (
	"crypto/md5"
	"encoding/base64"
	"encoding/binary"
	"hash/crc32"
	"net/http"
	"net/http/httptest"
	"testing"
)

func md5B64(b []byte) string {
	s := md5.Sum(b)
	return base64.StdEncoding.EncodeToString(s[:])
}

func crc32B64(b []byte) string {
	var x [4]byte
	binary.BigEndian.PutUint32(x[:], crc32.ChecksumIEEE(b))
	return base64.StdEncoding.EncodeToString(x[:])
}

func TestNewValidatorNilWhenNothingToCheck(t *testing.T) {
	r := httptest.NewRequest("PUT", "/o", nil)
	if NewValidator(r) != nil {
		t.Error("NewValidator with no checksum headers should be nil")
	}
}

func TestValidateContentMD5(t *testing.T) {
	body := []byte("hello world")
	sum := md5.Sum(body)

	r := httptest.NewRequest("PUT", "/o", nil)
	r.Header.Set("Content-MD5", md5B64(body))
	if code, _, ok := NewValidator(r).Validate(r, nil, sum[:]); !ok {
		t.Errorf("matching Content-MD5 rejected: %s", code)
	}

	bad := httptest.NewRequest("PUT", "/o", nil)
	bad.Header.Set("Content-MD5", md5B64([]byte("different")))
	if code, _, ok := NewValidator(bad).Validate(bad, nil, sum[:]); ok || code != "BadDigest" {
		t.Errorf("mismatched Content-MD5 = %q, ok=%v; want BadDigest", code, ok)
	}

	invalid := httptest.NewRequest("PUT", "/o", nil)
	invalid.Header.Set("Content-MD5", "not-base64!!")
	if code, _, ok := NewValidator(invalid).Validate(invalid, nil, sum[:]); ok || code != "InvalidDigest" {
		t.Errorf("invalid Content-MD5 = %q, ok=%v; want InvalidDigest", code, ok)
	}
}

func TestValidateHeaderChecksum(t *testing.T) {
	body := []byte("hello world")

	r := httptest.NewRequest("PUT", "/o", nil)
	r.Header.Set("x-amz-checksum-crc32", crc32B64(body))
	c := NewValidator(r)
	if c == nil || c.Hash() == nil {
		t.Fatal("validator/hash should be set for x-amz-checksum-crc32")
	}
	c.Hash().Write(body)
	if code, _, ok := c.Validate(r, nil, nil); !ok {
		t.Errorf("matching crc32 rejected: %s", code)
	}

	bad := httptest.NewRequest("PUT", "/o", nil)
	bad.Header.Set("x-amz-checksum-crc32", crc32B64([]byte("other")))
	cb := NewValidator(bad)
	cb.Hash().Write(body)
	if code, _, ok := cb.Validate(bad, nil, nil); ok || code != "BadDigest" {
		t.Errorf("mismatched crc32 = %q, ok=%v; want BadDigest", code, ok)
	}
}

func TestValidateTrailerChecksum(t *testing.T) {
	body := []byte("trailing data")

	r := httptest.NewRequest("PUT", "/o", nil)
	r.Header.Set("X-Amz-Trailer", "x-amz-checksum-crc32")
	c := NewValidator(r)
	if c == nil || c.Hash() == nil {
		t.Fatal("validator should arm for a declared trailer")
	}
	c.Hash().Write(body)

	trailers := http.Header{}
	trailers.Set("x-amz-checksum-crc32", crc32B64(body))
	if code, _, ok := c.Validate(r, trailers, nil); !ok {
		t.Errorf("matching trailer crc32 rejected: %s", code)
	}

	// the declared trailer never arrives
	if code, _, ok := c.Validate(r, http.Header{}, nil); ok || code != "InvalidRequest" {
		t.Errorf("missing trailer = %q, ok=%v; want InvalidRequest", code, ok)
	}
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
