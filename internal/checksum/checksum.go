// Package checksum validates optional request checksums (Content-MD5 and the
// x-amz-checksum-* algorithms) against the decoded payload.
package checksum

import (
	"bytes"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"hash"
	"hash/crc32"
	"hash/crc64"
	"net/http"
	"strings"
)

var crc32cTable = crc32.MakeTable(crc32.Castagnoli)

// checksumAlgos maps an x-amz-checksum-<suffix> to a fresh hash. Each digest
// is compared base64-encoded big-endian, matching what S3 clients send.
var checksumAlgos = map[string]func() hash.Hash{
	"crc32":     func() hash.Hash { return crc32.NewIEEE() },
	"crc32c":    func() hash.Hash { return crc32.New(crc32cTable) },
	"crc64nvme": func() hash.Hash { return crc64.New(crc64NVMETable) },
	"sha1":      sha1.New,
	"sha256":    sha256.New,
}

// Validator checks an optional request checksum against the decoded
// payload: Content-MD5 and/or one x-amz-checksum-* algorithm, the latter
// carried either as a header or as an aws-chunked trailer.
type Validator struct {
	contentMD5  string    // base64 expected MD5, "" if no Content-MD5 header
	algo        hash.Hash // the x-amz-checksum algorithm, nil if none
	algoName    string    // header/trailer name, e.g. "x-amz-checksum-crc32"
	fromTrailer bool      // expected value arrives as a trailer, not a header
}

// NewValidator returns nil when the request carries nothing to check.
func NewValidator(r *http.Request) *Validator {
	c := &Validator{contentMD5: r.Header.Get("Content-MD5")}
	for suffix, newHash := range checksumAlgos {
		name := "x-amz-checksum-" + suffix
		if r.Header.Get(name) != "" {
			c.algo, c.algoName = newHash(), name
			break
		}
	}
	if c.algo == nil { // declared as a trailer to follow the body
		for _, decl := range strings.Split(r.Header.Get("X-Amz-Trailer"), ",") {
			name := strings.ToLower(strings.TrimSpace(decl))
			if newHash, ok := checksumAlgos[strings.TrimPrefix(name, "x-amz-checksum-")]; ok {
				c.algo, c.algoName, c.fromTrailer = newHash(), name, true
				break
			}
		}
	}
	if c.contentMD5 == "" && c.algo == nil {
		return nil
	}
	return c
}

// Hash returns the running x-amz-checksum hash to feed payload bytes into, or
// nil when no such algorithm was requested.
func (c *Validator) Hash() hash.Hash { return c.algo }

// Validate compares the computed digests against the client's. trailers may
// be nil for a non-chunked body. It returns an S3 error code and message,
// and false, on any mismatch.
func (c *Validator) Validate(r *http.Request, trailers http.Header, md5sum []byte) (code, msg string, ok bool) {
	if c.contentMD5 != "" {
		want, err := base64.StdEncoding.DecodeString(c.contentMD5)
		if err != nil || len(want) != md5.Size {
			return "InvalidDigest", "the Content-MD5 you specified is not valid", false
		}
		if !bytes.Equal(want, md5sum) {
			return "BadDigest", "the Content-MD5 you specified did not match what we received", false
		}
	}
	if c.algo != nil {
		want := r.Header.Get(c.algoName)
		if c.fromTrailer {
			want = ""
			if trailers != nil {
				want = trailers.Get(c.algoName)
			}
		}
		if want == "" {
			return "InvalidRequest", "the declared checksum " + c.algoName + " was not received", false
		}
		got := base64.StdEncoding.EncodeToString(c.algo.Sum(nil))
		if want != got {
			return "BadDigest", "the " + c.algoName + " you specified did not match what we received", false
		}
	}
	return "", "", true
}

// crc64NVMETable drives CRC-64/NVME, the default checksum algorithm of recent
// AWS SDKs. Go's crc64 is a reflected implementation that already applies the
// all-ones init and xorout, so it just needs the reversed polynomial.
var crc64NVMETable = crc64.MakeTable(reverse64(0xad93d23594c93659))

func reverse64(x uint64) uint64 {
	var r uint64
	for range 64 {
		r = r<<1 | x&1
		x >>= 1
	}
	return r
}
