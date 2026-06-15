// Package sigv4 implements the pure AWS Signature Version 4 primitives:
// canonical request construction, the string-to-sign, and key derivation.
// The server layer drives these to authenticate requests.
package sigv4

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// PresignParams are the SigV4 query-string parameters. Handlers must ignore
// them in guardQuery, since they are authentication, not operation subresources.
var PresignParams = map[string]bool{
	"X-Amz-Algorithm":      true,
	"X-Amz-Credential":     true,
	"X-Amz-Date":           true,
	"X-Amz-Expires":        true,
	"X-Amz-SignedHeaders":  true,
	"X-Amz-Signature":      true,
	"X-Amz-Security-Token": true,
}

// Credential is the parsed Credential scope, e.g.
// AKID/20130524/us-east-1/s3/aws4_request.
type Credential struct {
	AccessKeyID string
	Date        string
	Region      string
	Service     string
}

// ParseAuthHeader splits "AWS4-HMAC-SHA256 Credential=.../...,SignedHeaders=...,Signature=...".
func ParseAuthHeader(h string) (Credential, []string, string, error) {
	const scheme = "AWS4-HMAC-SHA256 "
	if !strings.HasPrefix(h, scheme) {
		return Credential{}, nil, "", fmt.Errorf("unsupported authorization scheme")
	}
	fields := map[string]string{}
	for _, part := range strings.Split(h[len(scheme):], ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			return Credential{}, nil, "", fmt.Errorf("malformed authorization component %q", part)
		}
		fields[k] = v
	}
	credStr, sig := fields["Credential"], fields["Signature"]
	if credStr == "" || fields["SignedHeaders"] == "" || sig == "" {
		return Credential{}, nil, "", fmt.Errorf("missing authorization component")
	}
	cs := strings.Split(credStr, "/")
	if len(cs) != 5 || cs[4] != "aws4_request" {
		return Credential{}, nil, "", fmt.Errorf("malformed credential scope")
	}
	signed := strings.Split(fields["SignedHeaders"], ";")
	sort.Strings(signed)
	return Credential{AccessKeyID: cs[0], Date: cs[1], Region: cs[2], Service: cs[3]}, signed, sig, nil
}

// CanonicalRequest builds the AWS canonical request string over the given
// signed query and payload hash. Header auth passes the full query and the
// x-amz-content-sha256 value; presigned auth passes the query minus the
// signature and a literal UNSIGNED-PAYLOAD.
func CanonicalRequest(r *http.Request, signedHeaders []string, query url.Values, payload string) string {
	var headers strings.Builder
	for _, h := range signedHeaders {
		headers.WriteString(h)
		headers.WriteByte(':')
		headers.WriteString(headerValue(r, h))
		headers.WriteByte('\n')
	}
	return strings.Join([]string{
		r.Method,
		uriEncode(r.URL.Path, false),
		canonicalQuery(query),
		headers.String(),
		strings.Join(signedHeaders, ";"),
		payload,
	}, "\n")
}

func StringToSign(amzDate string, cred Credential, canonical string) string {
	scope := cred.Date + "/" + cred.Region + "/" + cred.Service + "/aws4_request"
	sum := sha256.Sum256([]byte(canonical))
	return "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(sum[:])
}

func DeriveSigningKey(secret string, cred Credential) []byte {
	k := HMACSHA256([]byte("AWS4"+secret), cred.Date)
	k = HMACSHA256(k, cred.Region)
	k = HMACSHA256(k, cred.Service)
	return HMACSHA256(k, "aws4_request")
}

func HMACSHA256(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

// headerValue returns the signed value of a header. host and content-length
// live outside r.Header in Go and need special handling.
func headerValue(r *http.Request, name string) string {
	switch name {
	case "host":
		return r.Host
	case "content-length":
		if r.ContentLength >= 0 {
			return strconv.FormatInt(r.ContentLength, 10)
		}
	}
	vals := r.Header.Values(http.CanonicalHeaderKey(name))
	for i := range vals {
		vals[i] = strings.TrimSpace(vals[i])
	}
	return strings.Join(vals, ",")
}

// canonicalQuery sorts and re-encodes the query string per AWS rules.
func canonicalQuery(q url.Values) string {
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		vals := append([]string(nil), q[k]...)
		sort.Strings(vals)
		for _, v := range vals {
			parts = append(parts, uriEncode(k, true)+"="+uriEncode(v, true))
		}
	}
	return strings.Join(parts, "&")
}

// uriEncode percent-encodes per AWS SigV4: unreserved characters pass
// through, everything else is encoded. In paths the slash is preserved; in
// query components it is encoded.
func uriEncode(s string, encodeSlash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9',
			c == '-', c == '.', c == '_', c == '~':
			b.WriteByte(c)
		case c == '/' && !encodeSlash:
			b.WriteByte('/')
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
