package server

import (
	"context"
	"crypto/hmac"
	"encoding/hex"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"codeberg.org/snokatt/threecchi/internal/awschunked"
	"codeberg.org/snokatt/threecchi/internal/sigv4"
	"codeberg.org/snokatt/threecchi/internal/store"
)

// SigV4 header authentication (AWS Signature Version 4, Authorization
// header form). Here we verify the header signature over the declared
// payload hash and enforce key scope.

// regionMismatchMsg mirrors S3's wording when a request's credential-scope
// region differs from the bucket's region.
func regionMismatchMsg(got, want string) string {
	return "the region '" + got + "' is wrong; expecting '" + want + "'"
}

// authenticate verifies the request and enforces the key's scope, writing
// the appropriate S3 error and returning false on any failure. Anonymous
// mode bypasses both. It returns the request, possibly carrying a chunk
// verifier in its context for a streaming-signed payload.
func (s *server) authenticate(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	if s.anonymous {
		return r, true
	}
	// Browser-based POST uploads carry their signature in the form body, so
	// they authenticate after the form is parsed, in postObject.
	if isBrowserUpload(r) {
		return r, true
	}
	var key store.APIKey
	var cv *awschunked.ChunkVerifier
	var code, msg string
	switch {
	case r.Header.Get("Authorization") != "":
		key, cv, code, msg = s.verifySigV4(r)
	case r.URL.Query().Get("X-Amz-Algorithm") != "":
		key, code, msg = s.verifyPresigned(r)
	default:
		// An unsigned GET/HEAD may still be served if the target object is
		// public-read; let it through marked anonymous and defer the ACL check
		// to the object handler. Any other unsigned request is refused here.
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			return markAnonRequest(r), true
		}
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
	if !key.Allows(write, resource) {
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
func (s *server) verifySigV4(r *http.Request) (store.APIKey, *awschunked.ChunkVerifier, string, string) {
	cred, signedHeaders, providedSig, err := sigv4.ParseAuthHeader(r.Header.Get("Authorization"))
	if err != nil {
		return store.APIKey{}, nil, "AuthorizationHeaderMalformed", err.Error()
	}
	if s.enforcedRegion != "" && cred.Region != s.enforcedRegion {
		return store.APIKey{}, nil, "AuthorizationHeaderMalformed", regionMismatchMsg(cred.Region, s.enforcedRegion)
	}
	key, ok := s.st.GetAPIKey(cred.AccessKeyID)
	if !ok {
		return store.APIKey{}, nil, "InvalidAccessKeyId", "the access key id does not exist in our records"
	}
	amzDate := r.Header.Get("X-Amz-Date")
	if amzDate == "" {
		return store.APIKey{}, nil, "AccessDenied", "missing X-Amz-Date header"
	}

	payload := r.Header.Get("X-Amz-Content-Sha256")
	if payload == "" {
		payload = "UNSIGNED-PAYLOAD"
	}
	canonical := sigv4.CanonicalRequest(r, signedHeaders, r.URL.Query(), payload)
	sts := sigv4.StringToSign(amzDate, cred, canonical)
	signing := sigv4.DeriveSigningKey(key.Secret, cred)
	expected := hex.EncodeToString(sigv4.HMACSHA256(signing, sts))
	if !hmac.Equal([]byte(expected), []byte(providedSig)) {
		return store.APIKey{}, nil, "SignatureDoesNotMatch", "the request signature we calculated does not match the signature you provided"
	}

	var cv *awschunked.ChunkVerifier
	if payload == "STREAMING-AWS4-HMAC-SHA256-PAYLOAD" || payload == "STREAMING-AWS4-HMAC-SHA256-PAYLOAD-TRAILER" {
		scope := cred.Date + "/" + cred.Region + "/" + cred.Service + "/aws4_request"
		cv = awschunked.NewChunkVerifier(signing, scope, amzDate, providedSig)
	}
	return key, cv, "", ""
}

// verifyPresigned validates a query-string (presigned URL) signature and
// enforces its expiry window. The signed payload is always UNSIGNED-PAYLOAD,
// and X-Amz-Signature is the one query parameter excluded from the signature.
func (s *server) verifyPresigned(r *http.Request) (store.APIKey, string, string) {
	q := r.URL.Query()
	if q.Get("X-Amz-Algorithm") != "AWS4-HMAC-SHA256" {
		return store.APIKey{}, "AuthorizationQueryParametersError", "unsupported or missing X-Amz-Algorithm"
	}
	providedSig := q.Get("X-Amz-Signature")
	amzDate := q.Get("X-Amz-Date")
	signedHeadersRaw := q.Get("X-Amz-SignedHeaders")
	credStr := q.Get("X-Amz-Credential")
	if providedSig == "" || amzDate == "" || signedHeadersRaw == "" || credStr == "" {
		return store.APIKey{}, "AuthorizationQueryParametersError", "missing presigned query parameter"
	}
	cs := strings.Split(credStr, "/")
	if len(cs) != 5 || cs[4] != "aws4_request" {
		return store.APIKey{}, "AuthorizationQueryParametersError", "malformed credential scope"
	}
	cred := sigv4.Credential{AccessKeyID: cs[0], Date: cs[1], Region: cs[2], Service: cs[3]}
	if s.enforcedRegion != "" && cred.Region != s.enforcedRegion {
		return store.APIKey{}, "AuthorizationQueryParametersError", regionMismatchMsg(cred.Region, s.enforcedRegion)
	}

	expires, err := strconv.Atoi(q.Get("X-Amz-Expires"))
	if err != nil || expires <= 0 || expires > 604800 {
		return store.APIKey{}, "AuthorizationQueryParametersError", "X-Amz-Expires must be a number of seconds between 1 and 604800"
	}
	key, ok := s.st.GetAPIKey(cred.AccessKeyID)
	if !ok {
		return store.APIKey{}, "InvalidAccessKeyId", "the access key id does not exist in our records"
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
	canonical := sigv4.CanonicalRequest(r, signed, signedQuery, "UNSIGNED-PAYLOAD")
	sts := sigv4.StringToSign(amzDate, cred, canonical)
	expected := hex.EncodeToString(sigv4.HMACSHA256(sigv4.DeriveSigningKey(key.Secret, cred), sts))
	if !hmac.Equal([]byte(expected), []byte(providedSig)) {
		return store.APIKey{}, "SignatureDoesNotMatch", "the request signature we calculated does not match the signature you provided"
	}

	// the date and expiry are now signature-verified, so trustworthy
	start, err := time.Parse("20060102T150405Z", amzDate)
	if err != nil {
		return store.APIKey{}, "AuthorizationQueryParametersError", "malformed X-Amz-Date"
	}
	if time.Now().After(start.Add(time.Duration(expires) * time.Second)) {
		return store.APIKey{}, "AccessDenied", "Request has expired"
	}
	return key, "", ""
}
