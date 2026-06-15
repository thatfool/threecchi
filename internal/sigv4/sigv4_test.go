package sigv4

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestURIEncode(t *testing.T) {
	for _, tc := range []struct {
		in          string
		encodeSlash bool
		want        string
	}{
		{"abcXYZ0189", true, "abcXYZ0189"},     // unreserved pass through
		{"-._~", true, "-._~"},                 // the four unreserved punctuation
		{"a b", true, "a%20b"},                 // space
		{"a/b", false, "a/b"},                  // slash kept in a path
		{"a/b", true, "a%2Fb"},                 // slash encoded in a query value
		{"!*'()", true, "%21%2A%27%28%29"},     // RFC3986 sub-delims are encoded
		{"key=va&lue", true, "key%3Dva%26lue"}, // = and & encoded
		{"ünïcode", true, "%C3%BCn%C3%AFcode"}, // UTF-8 bytes, uppercase hex
	} {
		if got := uriEncode(tc.in, tc.encodeSlash); got != tc.want {
			t.Errorf("uriEncode(%q, %v) = %q, want %q", tc.in, tc.encodeSlash, got, tc.want)
		}
	}
}

func TestCanonicalQuery(t *testing.T) {
	// keys sort, repeated values sort, everything is percent-encoded
	q := httptest.NewRequest("GET", "/?b=2&a=z&a=a&k%20ey=v", nil).URL.Query()
	if got, want := canonicalQuery(q), "a=a&a=z&b=2&k%20ey=v"; got != want {
		t.Errorf("canonicalQuery = %q, want %q", got, want)
	}
	if canonicalQuery(httptest.NewRequest("GET", "/", nil).URL.Query()) != "" {
		t.Error("empty query should canonicalize to empty string")
	}
}

func TestHeaderValue(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.Host = "example.com"
	r.Header.Set("X-Test", "  spaced  ")
	if got := headerValue(r, "host"); got != "example.com" {
		t.Errorf("host = %q", got)
	}
	if got := headerValue(r, "content-length"); got != "0" {
		t.Errorf("content-length = %q, want 0", got)
	}
	if got := headerValue(r, "x-test"); got != "spaced" {
		t.Errorf("x-test = %q, want trimmed", got)
	}
}

func TestParseAuthHeader(t *testing.T) {
	const valid = "AWS4-HMAC-SHA256 Credential=AKID/20130524/us-east-1/s3/aws4_request," +
		"SignedHeaders=host;x-amz-date,Signature=abc123"
	cred, signed, sig, err := ParseAuthHeader(valid)
	if err != nil {
		t.Fatalf("valid header: %v", err)
	}
	if cred != (Credential{AccessKeyID: "AKID", Date: "20130524", Region: "us-east-1", Service: "s3"}) {
		t.Errorf("cred = %+v", cred)
	}
	if !reflect.DeepEqual(signed, []string{"host", "x-amz-date"}) {
		t.Errorf("signed headers = %v", signed)
	}
	if sig != "abc123" {
		t.Errorf("sig = %q", sig)
	}

	for name, h := range map[string]string{
		"wrong scheme":      "AWS3-HMAC Credential=x,SignedHeaders=host,Signature=s",
		"missing component": "AWS4-HMAC-SHA256 Credential=x/y/z/s/aws4_request,Signature=s",
		"malformed pair":    "AWS4-HMAC-SHA256 Credentialonly",
		"bad scope":         "AWS4-HMAC-SHA256 Credential=AKID/d/r/s,SignedHeaders=host,Signature=s",
	} {
		if _, _, _, err := ParseAuthHeader(h); err == nil {
			t.Errorf("%s: expected error, got none", name)
		}
	}
}

func TestHMACSHA256Vector(t *testing.T) {
	// published HMAC-SHA256 test vector
	got := hex.EncodeToString(HMACSHA256([]byte("key"), "The quick brown fox jumps over the lazy dog"))
	const want = "f7bc83f430538424b13298e6aa6fb143ef4d59a14946175997479dbc2d1a3cd8"
	if got != want {
		t.Errorf("HMACSHA256 = %s, want %s", got, want)
	}
}

func TestDeriveSigningKeyChain(t *testing.T) {
	cred := Credential{Date: "20130524", Region: "us-east-1", Service: "s3"}
	got := DeriveSigningKey("secret", cred)

	// independent reimplementation guards the four-step order
	mac := func(key []byte, data string) []byte {
		h := hmac.New(sha256.New, key)
		h.Write([]byte(data))
		return h.Sum(nil)
	}
	want := mac(mac(mac(mac([]byte("AWS4secret"), "20130524"), "us-east-1"), "s3"), "aws4_request")
	if !hmac.Equal(got, want) {
		t.Errorf("DeriveSigningKey chain mismatch:\n got %x\nwant %x", got, want)
	}
}

func TestStringToSignFormat(t *testing.T) {
	cred := Credential{Date: "20130524", Region: "us-east-1", Service: "s3"}
	sum := sha256.Sum256([]byte("canonical"))
	want := "AWS4-HMAC-SHA256\n20130524T000000Z\n20130524/us-east-1/s3/aws4_request\n" + hex.EncodeToString(sum[:])
	if got := StringToSign("20130524T000000Z", cred, "canonical"); got != want {
		t.Errorf("StringToSign = %q, want %q", got, want)
	}
}

func TestCanonicalRequest(t *testing.T) {
	r := httptest.NewRequest("GET", "http://example.com/photos/foo%20bar.jpg?b=2&a=1", nil)
	got := CanonicalRequest(r, []string{"host"}, r.URL.Query(), "UNSIGNED-PAYLOAD")
	want := "GET\n/photos/foo%20bar.jpg\na=1&b=2\nhost:example.com\n\nhost\nUNSIGNED-PAYLOAD"
	if got != want {
		t.Errorf("CanonicalRequest =\n%q\nwant\n%q", got, want)
	}
}
