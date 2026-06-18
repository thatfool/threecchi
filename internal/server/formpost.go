package server

import (
	"crypto/hmac"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"codeberg.org/snokatt/threecchi/internal/sigv4"
	"codeberg.org/snokatt/threecchi/internal/store"
)

// Browser-based POST uploads (presigned POST). The client POSTs a
// multipart/form-data body to the bucket root; the form carries the object
// key, metadata, and a base64 policy document signed with SigV4. Unlike header
// or query auth, the signature covers only the policy, and the policy's
// conditions constrain the other form fields.

const (
	// maxPostField bounds any single non-file form field, generous for a
	// base64 policy yet small enough to read fully into memory.
	maxPostField = 64 << 10
	// maxPostFields caps the number of form fields before the file part.
	maxPostFields = 100
)

// isBrowserUpload reports whether r is a browser-based POST upload, i.e. a POST
// with a multipart/form-data body. These authenticate via the signed policy in
// the body, so authenticate defers them to postObject.
func isBrowserUpload(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mt == "multipart/form-data"
}

// postObject handles a browser-based POST upload to the bucket root. It streams
// the form, finding the trailing file part after the metadata fields, then
// authenticates and stores it like a PUT.
func (s *server) postObject(w http.ResponseWriter, r *http.Request, bucket string) {
	mr, err := r.MultipartReader()
	if err != nil {
		s.error(w, r, http.StatusBadRequest, "MalformedPOSTRequest", "the body of the POST request is not well-formed multipart/form-data")
		return
	}

	// Field names are case-insensitive; lowercasing lets policy conditions and
	// known field lookups match regardless of how the client cased them.
	fields := map[string]string{}
	var file *multipart.Part
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			s.error(w, r, http.StatusBadRequest, "MalformedPOSTRequest", "the body of the POST request is not well-formed multipart/form-data")
			return
		}
		// "file" must be the last field; everything after it is ignored, so we
		// stop reading and stream it as the payload.
		if strings.ToLower(part.FormName()) == "file" {
			file = part
			break
		}
		if len(fields) >= maxPostFields {
			part.Close()
			s.error(w, r, http.StatusBadRequest, "MaxMessageLengthExceeded", "the POST request has too many form fields")
			return
		}
		val, err := io.ReadAll(io.LimitReader(part, maxPostField+1))
		part.Close()
		if err != nil || len(val) > maxPostField {
			s.error(w, r, http.StatusBadRequest, "MalformedPOSTRequest", "a form field is missing or too large")
			return
		}
		fields[strings.ToLower(part.FormName())] = string(val)
	}
	if file == nil {
		s.error(w, r, http.StatusBadRequest, "InvalidArgument", "the POST request requires a file field")
		return
	}
	defer file.Close()

	// Authenticate against the signed policy and parse its conditions. Open
	// (anonymous) mode skips both, accepting whatever the form declares.
	var apiKey store.APIKey
	var conds []policyCondition
	if !s.anonymous {
		var code, msg string
		apiKey, conds, code, msg = s.verifyPostPolicy(r, fields)
		if code != "" {
			status := http.StatusForbidden
			if code == "MalformedPOSTRequest" || code == "InvalidPolicyDocument" {
				status = http.StatusBadRequest
			}
			s.error(w, r, status, code, msg)
			return
		}
	}

	key := fields["key"]
	if key == "" {
		s.error(w, r, http.StatusBadRequest, "InvalidArgument", "the POST request requires a key field")
		return
	}
	// ${filename} expands to the uploaded file's own name (basename only).
	key = strings.ReplaceAll(key, "${filename}", baseName(file.FileName()))
	if strings.HasSuffix(key, "/") || !safeKey(key) {
		s.error(w, r, http.StatusBadRequest, "InvalidArgument", "threecchi does not support this object key")
		return
	}

	// Enforce the policy conditions and scope. Open mode has no policy, so it
	// accepts whatever the form declares.
	if !s.anonymous {
		if code, msg := enforceConditions(conds, fields, bucket); code != "" {
			s.error(w, r, http.StatusForbidden, code, msg)
			return
		}
		if !apiKey.Allows(true, bucket+"/"+key) {
			s.error(w, r, http.StatusForbidden, "AccessDenied", "the api key is not allowed to access this resource")
			return
		}
	}

	sse := fields["x-amz-server-side-encryption"]
	if sse != "" && !s.fakeSSE {
		s.error(w, r, http.StatusNotImplemented, "NotImplemented",
			"server-side encryption is not supported; start threecchi with -fake-sse to accept it without encrypting")
		return
	}
	if !s.bucketExists(w, r, bucket) {
		return
	}

	// content-length-range bounds the payload: cap the spool so an oversized
	// upload is cut off rather than written in full, then check the size.
	min, max, hasMax := lengthRange(conds)
	src := io.Reader(file)
	if hasMax {
		src = io.LimitReader(file, max+1)
	}
	tmp, etag, ok := s.spoolTemp(w, r, src, "IncompleteBody")
	if !ok {
		return
	}
	defer os.Remove(tmp) // no-op after a successful rename

	if size, err := fileSize(tmp); err != nil {
		s.error(w, r, http.StatusInternalServerError, "InternalError", "could not store object")
		return
	} else if hasMax && size > max {
		s.error(w, r, http.StatusBadRequest, "EntityTooLarge", "your proposed upload exceeds the maximum allowed size")
		return
	} else if size < min {
		s.error(w, r, http.StatusBadRequest, "EntityTooSmall", "your proposed upload is smaller than the minimum allowed size")
		return
	}

	userMeta, ok := postUserMeta(fields)
	if !ok {
		s.error(w, r, http.StatusBadRequest, "MetadataTooLarge", "user metadata exceeds the size limit")
		return
	}
	acl, ok := cannedACL(fields["acl"])
	if !ok {
		s.error(w, r, http.StatusBadRequest, "InvalidArgument",
			"unsupported acl; threecchi supports only private and public-read")
		return
	}
	meta := store.ObjectMeta{Etag: etag, ContentType: fields["content-type"], UserMeta: userMeta, SSE: sse, ACL: acl}
	if !s.commitObject(w, r, bucket, key, tmp, "", "", meta) {
		return
	}
	echoSSE(w, sse)
	s.postSuccess(w, r, bucket, key, etag, fields)
}

// postSuccess writes the upload's success response. A success_action_redirect
// turns it into a 303 with the result appended; otherwise success_action_status
// selects 200, 201 (with an XML body), or the 204 default.
func (s *server) postSuccess(w http.ResponseWriter, r *http.Request, bucket, key, etag string, fields map[string]string) {
	w.Header().Set("ETag", etag)
	redirect := fields["success_action_redirect"]
	if redirect == "" {
		redirect = fields["redirect"] // legacy field name
	}
	if u, err := url.Parse(redirect); redirect != "" && err == nil && u.IsAbs() {
		q := u.Query()
		q.Set("bucket", bucket)
		q.Set("key", key)
		q.Set("etag", etag)
		u.RawQuery = q.Encode()
		w.Header().Set("Location", u.String())
		w.WriteHeader(http.StatusSeeOther)
		return
	}

	switch fields["success_action_status"] {
	case "200":
		w.WriteHeader(http.StatusOK)
	case "201":
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(xml.Header))
		xml.NewEncoder(w).Encode(postResponse{
			Location: scheme + "://" + r.Host + "/" + bucket + "/" + key,
			Bucket:   bucket,
			Key:      key,
			ETag:     etag,
		})
	default: // "204", unset, or invalid
		w.WriteHeader(http.StatusNoContent)
	}
}

type postResponse struct {
	XMLName  xml.Name `xml:"PostResponse"`
	Location string   `xml:"Location"`
	Bucket   string   `xml:"Bucket"`
	Key      string   `xml:"Key"`
	ETag     string   `xml:"ETag"`
}

// verifyPostPolicy authenticates a browser upload: it checks the policy
// signature, rejects an expired policy, and returns the matched key with the
// parsed conditions. The signed string is the base64 policy itself.
func (s *server) verifyPostPolicy(r *http.Request, fields map[string]string) (store.APIKey, []policyCondition, string, string) {
	policyB64 := fields["policy"]
	providedSig := fields["x-amz-signature"]
	credStr := fields["x-amz-credential"]
	amzDate := fields["x-amz-date"]
	if policyB64 == "" || providedSig == "" || credStr == "" || amzDate == "" {
		return store.APIKey{}, nil, "MalformedPOSTRequest", "the POST request is missing required policy or signature fields"
	}
	if fields["x-amz-algorithm"] != "AWS4-HMAC-SHA256" {
		return store.APIKey{}, nil, "MalformedPOSTRequest", "unsupported or missing x-amz-algorithm"
	}
	cs := strings.Split(credStr, "/")
	if len(cs) != 5 || cs[4] != "aws4_request" {
		return store.APIKey{}, nil, "MalformedPOSTRequest", "malformed credential scope"
	}
	cred := sigv4.Credential{AccessKeyID: cs[0], Date: cs[1], Region: cs[2], Service: cs[3]}
	if s.enforcedRegion != "" && cred.Region != s.enforcedRegion {
		return store.APIKey{}, nil, "MalformedPOSTRequest", regionMismatchMsg(cred.Region, s.enforcedRegion)
	}
	key, ok := s.st.GetAPIKey(cred.AccessKeyID)
	if !ok {
		return store.APIKey{}, nil, "InvalidAccessKeyId", "the access key id does not exist in our records"
	}

	expected := hex.EncodeToString(sigv4.HMACSHA256(sigv4.DeriveSigningKey(key.Secret, cred), policyB64))
	if !hmac.Equal([]byte(expected), []byte(providedSig)) {
		return store.APIKey{}, nil, "SignatureDoesNotMatch", "the request signature we calculated does not match the signature you provided"
	}

	// signature verified: the policy bytes are now trustworthy
	raw, err := base64.StdEncoding.DecodeString(policyB64)
	if err != nil {
		return store.APIKey{}, nil, "InvalidPolicyDocument", "the policy is not valid base64"
	}
	var pol postPolicy
	if json.Unmarshal(raw, &pol) != nil {
		return store.APIKey{}, nil, "InvalidPolicyDocument", "the policy is not valid JSON"
	}
	exp, err := time.Parse(time.RFC3339, pol.Expiration)
	if err != nil {
		return store.APIKey{}, nil, "InvalidPolicyDocument", "the policy expiration is malformed"
	}
	if time.Now().After(exp) {
		return store.APIKey{}, nil, "AccessDenied", "Invalid according to Policy: Policy expired"
	}
	conds, err := parseConditions(pol.Conditions)
	if err != nil {
		return store.APIKey{}, nil, "InvalidPolicyDocument", err.Error()
	}
	return key, conds, "", ""
}

type postPolicy struct {
	Expiration string            `json:"expiration"`
	Conditions []json.RawMessage `json:"conditions"`
}

// policyCondition is one normalized condition. A content-length-range carries
// min/max; every other form is a field match, exact unless startsWith.
type policyCondition struct {
	field      string
	value      string
	startsWith bool

	isLengthRange bool
	min, max      int64
}

// parseConditions normalizes the heterogeneous JSON condition list: object form
// {"field":"value"} is an exact match; array form is ["eq"|"starts-with",
// "$field", "value"] or ["content-length-range", min, max].
func parseConditions(raw []json.RawMessage) ([]policyCondition, error) {
	malformed := errors.New("the policy contains a malformed condition")
	var conds []policyCondition
	for _, rc := range raw {
		var obj map[string]string
		if json.Unmarshal(rc, &obj) == nil {
			if len(obj) != 1 {
				return nil, malformed
			}
			for k, v := range obj {
				conds = append(conds, policyCondition{field: strings.ToLower(k), value: v})
			}
			continue
		}
		var arr []json.RawMessage
		if json.Unmarshal(rc, &arr) != nil || len(arr) != 3 {
			return nil, malformed
		}
		var op string
		if json.Unmarshal(arr[0], &op) != nil {
			return nil, malformed
		}
		switch strings.ToLower(op) {
		case "eq", "starts-with":
			var field, val string
			if json.Unmarshal(arr[1], &field) != nil || json.Unmarshal(arr[2], &val) != nil {
				return nil, malformed
			}
			conds = append(conds, policyCondition{
				field:      strings.ToLower(strings.TrimPrefix(field, "$")),
				value:      val,
				startsWith: op == "starts-with",
			})
		case "content-length-range":
			var lo, hi int64
			if json.Unmarshal(arr[1], &lo) != nil || json.Unmarshal(arr[2], &hi) != nil {
				return nil, malformed
			}
			conds = append(conds, policyCondition{isLengthRange: true, min: lo, max: hi})
		default:
			return nil, malformed
		}
	}
	return conds, nil
}

// postExemptFields are the only form fields a policy need not cover: the policy
// document and its signature. Every other field, including the x-amz-* auth
// fields, must be constrained by a condition, as real S3 requires.
var postExemptFields = map[string]bool{
	"policy":          true,
	"x-amz-signature": true,
}

// enforceConditions checks the form against the policy: every exact/starts-with
// condition must hold, and every submitted field (bar the exempt ones) must be
// covered by a condition, as real S3 requires. The bucket is matched from the
// URL rather than a form field. content-length-range is checked elsewhere
// against the actual payload size.
func enforceConditions(conds []policyCondition, fields map[string]string, bucket string) (code, msg string) {
	covered := map[string]bool{}
	for _, c := range conds {
		if c.isLengthRange {
			continue
		}
		val := fields[c.field]
		if c.field == "bucket" {
			val = bucket
		} else if _, ok := fields[c.field]; !ok {
			return "AccessDenied", "Invalid according to Policy: a required field is missing: " + c.field
		}
		if c.startsWith && !strings.HasPrefix(val, c.value) || !c.startsWith && val != c.value {
			return "AccessDenied", "Invalid according to Policy: condition failed for " + c.field
		}
		covered[c.field] = true
	}
	for name := range fields {
		if postExemptFields[name] || strings.HasPrefix(name, "x-ignore-") || covered[name] {
			continue
		}
		return "AccessDenied", "Invalid according to Policy: extra input field not allowed: " + name
	}
	return "", ""
}

// lengthRange returns the content-length-range bounds from the conditions, if
// any. hasMax is false when no range was declared, leaving the size unbounded.
func lengthRange(conds []policyCondition) (min, max int64, hasMax bool) {
	for _, c := range conds {
		if c.isLengthRange {
			return c.min, c.max, true
		}
	}
	return 0, 0, false
}

// postUserMeta collects x-amz-meta-* form fields into the stored JSON encoding,
// enforcing the same size cap as header uploads. ok is false when it overflows.
func postUserMeta(fields map[string]string) (encoded string, ok bool) {
	m := map[string]string{}
	total := 0
	for name, v := range fields {
		key, found := strings.CutPrefix(name, "x-amz-meta-")
		if !found {
			continue
		}
		m[key] = v
		total += len(key) + len(v)
	}
	if total > maxUserMetaBytes {
		return "", false
	}
	if len(m) == 0 {
		return "", true
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "", true
	}
	return string(b), true
}

// baseName strips any directory portion a client put in a multipart filename,
// handling both slash conventions.
func baseName(name string) string {
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		return name[i+1:]
	}
	return name
}

// fileSize returns the byte size of a spooled temp file.
func fileSize(path string) (int64, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return fi.Size(), nil
}
