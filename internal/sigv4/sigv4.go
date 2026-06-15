package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// presignParams are the SigV4 query-string parameters. Handlers must ignore
// them in guardQuery, since they are authentication, not operation subresources.
var presignParams = map[string]bool{
	"X-Amz-Algorithm":      true,
	"X-Amz-Credential":     true,
	"X-Amz-Date":           true,
	"X-Amz-Expires":        true,
	"X-Amz-SignedHeaders":  true,
	"X-Amz-Signature":      true,
	"X-Amz-Security-Token": true,
}

// SigV4 header authentication (AWS Signature Version 4, Authorization
// header form). Here we verify the header signature over the declared
// payload hash and enforce key scope.

// credential is the parsed Credential scope, e.g.
// AKID/20130524/us-east-1/s3/aws4_request.
type credential struct {
	accessKeyID string
	date        string
	region      string
	service     string
}

// authenticate verifies the request and enforces the key's scope, writing
// the appropriate S3 error and returning false on any failure. Anonymous
// mode bypasses both. It returns the request, possibly carrying a chunk
// verifier in its context for a streaming-signed payload.
func (s *server) authenticate(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	if s.anonymous {
		return r, true
	}
	var key apiKey
	var cv *chunkVerifier
	var code, msg string
	switch {
	case r.Header.Get("Authorization") != "":
		key, cv, code, msg = s.verifySigV4(r)
	case r.URL.Query().Get("X-Amz-Algorithm") != "":
		key, code, msg = s.verifyPresigned(r)
	default:
		s.error(w, r, http.StatusForbidden, "AccessDenied", "anonymous access is not allowed")
		return r, false
	}
	if code != "" {
		status := http.StatusForbidden
		switch code {
		case "AuthorizationHeaderMalformed", "AuthorizationQueryParametersError":
			status = http.StatusBadRequest
		}
		s.error(w, r, status, code, msg)
		return r, false
	}
	// scope is enforced over "bucket/key", resolved the same way as routing
	// so virtual hosted style requests keep the bucket in their resource path
	bucket, objKey := s.resolveBucket(r)
	resource := bucket
	if objKey != "" {
		resource += "/" + objKey
	}
	write := r.Method != http.MethodGet && r.Method != http.MethodHead
	if !key.allows(write, resource) {
		s.error(w, r, http.StatusForbidden, "AccessDenied", "the api key is not allowed to access this resource")
		return r, false
	}
	if cv != nil {
		r = r.WithContext(context.WithValue(r.Context(), chunkVerifierKey{}, cv))
	}
	return r, true
}

// verifySigV4 returns the matched key, or an S3 error code and message. The
// signing key is derived with the region from the client's own credential
// scope, never our configured one, so clients set to any region verify. For
// a streaming-signed payload it also returns a chunk verifier seeded with the
// request signature, to verify the per-chunk signature chain.
func (s *server) verifySigV4(r *http.Request) (apiKey, *chunkVerifier, string, string) {
	cred, signedHeaders, providedSig, err := parseAuthHeader(r.Header.Get("Authorization"))
	if err != nil {
		return apiKey{}, nil, "AuthorizationHeaderMalformed", err.Error()
	}
	key, ok := s.st.getAPIKey(cred.accessKeyID)
	if !ok {
		return apiKey{}, nil, "InvalidAccessKeyId", "the access key id does not exist in our records"
	}
	amzDate := r.Header.Get("X-Amz-Date")
	if amzDate == "" {
		return apiKey{}, nil, "AccessDenied", "missing X-Amz-Date header"
	}

	payload := r.Header.Get("X-Amz-Content-Sha256")
	if payload == "" {
		payload = "UNSIGNED-PAYLOAD"
	}
	canonical := canonicalRequest(r, signedHeaders, r.URL.Query(), payload)
	sts := stringToSign(amzDate, cred, canonical)
	signing := deriveSigningKey(key.secret, cred)
	expected := hex.EncodeToString(hmacSHA256(signing, sts))
	if !hmac.Equal([]byte(expected), []byte(providedSig)) {
		return apiKey{}, nil, "SignatureDoesNotMatch", "the request signature we calculated does not match the signature you provided"
	}

	var cv *chunkVerifier
	if payload == "STREAMING-AWS4-HMAC-SHA256-PAYLOAD" || payload == "STREAMING-AWS4-HMAC-SHA256-PAYLOAD-TRAILER" {
		cv = &chunkVerifier{
			signingKey: signing,
			scope:      cred.date + "/" + cred.region + "/" + cred.service + "/aws4_request",
			dateTime:   amzDate,
			prevSig:    providedSig, // the seed signature chains into the first chunk
		}
	}
	return key, cv, "", ""
}

// verifyPresigned validates a query-string (presigned URL) signature and
// enforces its expiry window. The signed payload is always UNSIGNED-PAYLOAD,
// and X-Amz-Signature is the one query parameter excluded from the signature.
func (s *server) verifyPresigned(r *http.Request) (apiKey, string, string) {
	q := r.URL.Query()
	if q.Get("X-Amz-Algorithm") != "AWS4-HMAC-SHA256" {
		return apiKey{}, "AuthorizationQueryParametersError", "unsupported or missing X-Amz-Algorithm"
	}
	providedSig := q.Get("X-Amz-Signature")
	amzDate := q.Get("X-Amz-Date")
	signedHeadersRaw := q.Get("X-Amz-SignedHeaders")
	credStr := q.Get("X-Amz-Credential")
	if providedSig == "" || amzDate == "" || signedHeadersRaw == "" || credStr == "" {
		return apiKey{}, "AuthorizationQueryParametersError", "missing presigned query parameter"
	}
	cs := strings.Split(credStr, "/")
	if len(cs) != 5 || cs[4] != "aws4_request" {
		return apiKey{}, "AuthorizationQueryParametersError", "malformed credential scope"
	}
	cred := credential{accessKeyID: cs[0], date: cs[1], region: cs[2], service: cs[3]}

	expires, err := strconv.Atoi(q.Get("X-Amz-Expires"))
	if err != nil || expires <= 0 || expires > 604800 {
		return apiKey{}, "AuthorizationQueryParametersError", "X-Amz-Expires must be a number of seconds between 1 and 604800"
	}
	key, ok := s.st.getAPIKey(cred.accessKeyID)
	if !ok {
		return apiKey{}, "InvalidAccessKeyId", "the access key id does not exist in our records"
	}

	signed := strings.Split(signedHeadersRaw, ";")
	sort.Strings(signed)
	// every query parameter except the signature itself is signed
	signedQuery := make(url.Values, len(q))
	for k, v := range q {
		if k != "X-Amz-Signature" {
			signedQuery[k] = v
		}
	}
	canonical := canonicalRequest(r, signed, signedQuery, "UNSIGNED-PAYLOAD")
	sts := stringToSign(amzDate, cred, canonical)
	expected := hex.EncodeToString(hmacSHA256(deriveSigningKey(key.secret, cred), sts))
	if !hmac.Equal([]byte(expected), []byte(providedSig)) {
		return apiKey{}, "SignatureDoesNotMatch", "the request signature we calculated does not match the signature you provided"
	}

	// the date and expiry are now signature-verified, so trustworthy
	start, err := time.Parse("20060102T150405Z", amzDate)
	if err != nil {
		return apiKey{}, "AuthorizationQueryParametersError", "malformed X-Amz-Date"
	}
	if time.Now().After(start.Add(time.Duration(expires) * time.Second)) {
		return apiKey{}, "AccessDenied", "Request has expired"
	}
	return key, "", ""
}

// parseAuthHeader splits "AWS4-HMAC-SHA256 Credential=.../...,SignedHeaders=...,Signature=...".
func parseAuthHeader(h string) (credential, []string, string, error) {
	const scheme = "AWS4-HMAC-SHA256 "
	if !strings.HasPrefix(h, scheme) {
		return credential{}, nil, "", fmt.Errorf("unsupported authorization scheme")
	}
	fields := map[string]string{}
	for _, part := range strings.Split(h[len(scheme):], ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			return credential{}, nil, "", fmt.Errorf("malformed authorization component %q", part)
		}
		fields[k] = v
	}
	credStr, sig := fields["Credential"], fields["Signature"]
	if credStr == "" || fields["SignedHeaders"] == "" || sig == "" {
		return credential{}, nil, "", fmt.Errorf("missing authorization component")
	}
	cs := strings.Split(credStr, "/")
	if len(cs) != 5 || cs[4] != "aws4_request" {
		return credential{}, nil, "", fmt.Errorf("malformed credential scope")
	}
	signed := strings.Split(fields["SignedHeaders"], ";")
	sort.Strings(signed)
	return credential{accessKeyID: cs[0], date: cs[1], region: cs[2], service: cs[3]}, signed, sig, nil
}

// canonicalRequest builds the AWS canonical request string over the given
// signed query and payload hash. Header auth passes the full query and the
// x-amz-content-sha256 value; presigned auth passes the query minus the
// signature and a literal UNSIGNED-PAYLOAD.
func canonicalRequest(r *http.Request, signedHeaders []string, query url.Values, payload string) string {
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

func stringToSign(amzDate string, cred credential, canonical string) string {
	scope := cred.date + "/" + cred.region + "/" + cred.service + "/aws4_request"
	sum := sha256.Sum256([]byte(canonical))
	return "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(sum[:])
}

func deriveSigningKey(secret string, cred credential) []byte {
	k := hmacSHA256([]byte("AWS4"+secret), cred.date)
	k = hmacSHA256(k, cred.region)
	k = hmacSHA256(k, cred.service)
	return hmacSHA256(k, "aws4_request")
}

func hmacSHA256(key []byte, data string) []byte {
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
