package server

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"codeberg.org/snokatt/threecchi/internal/sigv4"
)

const testAmzDate = "20130524T000000Z"
const testCred = testAccessKey + "/20130524/us-east-1/s3/aws4_request"

// authConds are the conditions a real client adds for the auth form fields,
// which strict policy coverage requires.
func authConds() []any {
	return []any{
		map[string]string{"x-amz-algorithm": "AWS4-HMAC-SHA256"},
		map[string]string{"x-amz-credential": testCred},
		map[string]string{"x-amz-date": testAmzDate},
	}
}

// signedPost builds a browser POST upload to test-bucket signed with the test
// key. fields are the form fields beyond the auth set; conds are the policy
// conditions beyond the auth ones, which are supplied automatically.
func signedPost(t *testing.T, fields map[string]string, conds []any, content []byte) *http.Request {
	t.Helper()
	return signedPostConds(t, fields, append(authConds(), conds...), content)
}

// signedPostConds signs over exactly conds, without auto-adding the auth-field
// conditions. Tests use it to omit them and check strict coverage.
func signedPostConds(t *testing.T, fields map[string]string, conds []any, content []byte) *http.Request {
	t.Helper()
	pjson, err := json.Marshal(map[string]any{
		"expiration": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		"conditions": conds,
	})
	if err != nil {
		t.Fatal(err)
	}
	pB64 := base64.StdEncoding.EncodeToString(pjson)
	c := sigv4.Credential{AccessKeyID: testAccessKey, Date: "20130524", Region: "us-east-1", Service: "s3"}
	sig := hex.EncodeToString(sigv4.HMACSHA256(sigv4.DeriveSigningKey(testSecret, c), pB64))

	form := map[string]string{
		"x-amz-algorithm":  "AWS4-HMAC-SHA256",
		"x-amz-credential": testCred,
		"x-amz-date":       testAmzDate,
		"policy":           pB64,
		"x-amz-signature":  sig,
	}
	for k, v := range fields {
		form[k] = v
	}
	return buildPost(t, form, "upload.txt", content)
}

// buildPost assembles a multipart/form-data POST to test-bucket, writing the
// file part last as S3 requires.
func buildPost(t *testing.T, form map[string]string, fileName string, content []byte) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range form {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	fw, err := mw.CreateFormFile("file", fileName)
	if err != nil {
		t.Fatal(err)
	}
	fw.Write(content)
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/test-bucket", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req
}

// keyConds covers the bucket and an open-ended key, the minimum a happy-path
// upload of an arbitrary key needs.
func keyConds() []any {
	return []any{
		map[string]string{"bucket": "test-bucket"},
		[]any{"starts-with", "$key", ""},
	}
}

func serve(s *server, r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, r)
	return rec
}

func TestPostUploadStores(t *testing.T) {
	s, dir := authedServer(t, nil, nil)
	req := signedPost(t, map[string]string{"key": "uploads/hi.txt"}, keyConds(), []byte("payload"))

	rec := serve(s, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204; body %s", rec.Code, rec.Body)
	}
	got, err := os.ReadFile(filepath.Join(dir, "test-bucket", "uploads", "hi.txt"))
	if err != nil || string(got) != "payload" {
		t.Fatalf("stored object = %q, err %v", got, err)
	}
	if rec.Header().Get("Etag") == "" {
		t.Error("missing ETag header")
	}
}

// TestPostUploadFilename: ${filename} expands to the uploaded file's own name.
func TestPostUploadFilename(t *testing.T) {
	s, dir := authedServer(t, nil, nil)
	req := signedPost(t, map[string]string{"key": "u/${filename}"}, keyConds(), []byte("x"))

	if rec := serve(s, req); rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204; body %s", rec.Code, rec.Body)
	}
	if _, err := os.Stat(filepath.Join(dir, "test-bucket", "u", "upload.txt")); err != nil {
		t.Fatalf("object not stored under expanded name: %v", err)
	}
}

func TestPostUploadContentTypeAndMeta(t *testing.T) {
	s, _ := testServer(t) // anonymous, so the verifying GET below needs no signature
	fields := map[string]string{
		"key":            "doc",
		"content-type":   "text/plain",
		"x-amz-meta-who": "claude",
	}
	if rec := serve(s, buildPost(t, fields, "upload.txt", []byte("hi"))); rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204; body %s", rec.Code, rec.Body)
	}
	rec := serve(s, httptest.NewRequest("GET", "/test-bucket/doc", nil))
	if ct := rec.Header().Get("Content-Type"); ct != "text/plain" {
		t.Errorf("Content-Type = %q, want text/plain", ct)
	}
	if v, _ := rawHeader(rec.Header(), "x-amz-meta-who"); v != "claude" {
		t.Errorf("user metadata = %q, want claude", v)
	}
}

func TestPostUploadStatus201(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	fields := map[string]string{"key": "k", "success_action_status": "201"}
	conds := append(keyConds(), map[string]string{"success_action_status": "201"})

	rec := serve(s, signedPost(t, fields, conds, []byte("x")))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body %s", rec.Code, rec.Body)
	}
	var pr postResponse
	if err := xml.Unmarshal(rec.Body.Bytes(), &pr); err != nil {
		t.Fatalf("decode PostResponse: %v", err)
	}
	if pr.Bucket != "test-bucket" || pr.Key != "k" || pr.ETag == "" {
		t.Errorf("PostResponse = %+v", pr)
	}
}

func TestPostUploadRedirect(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	fields := map[string]string{"key": "k", "success_action_redirect": "https://example.com/done"}
	conds := append(keyConds(), map[string]string{"success_action_redirect": "https://example.com/done"})

	rec := serve(s, signedPost(t, fields, conds, []byte("x")))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303; body %s", rec.Code, rec.Body)
	}
	loc := rec.Header().Get("Location")
	if !strings.HasPrefix(loc, "https://example.com/done?") ||
		!strings.Contains(loc, "bucket=test-bucket") || !strings.Contains(loc, "key=k") {
		t.Errorf("Location = %q", loc)
	}
}

func TestPostUploadBadSignature(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	req := signedPost(t, map[string]string{"key": "k"}, keyConds(), []byte("x"))
	// re-build with a tampered signature field
	req = tamper(t, req, "x-amz-signature", "deadbeef")

	checkError(t, serve(s, req), http.StatusForbidden, "SignatureDoesNotMatch")
}

func TestPostUploadExpiredPolicy(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	pjson, _ := json.Marshal(map[string]any{
		"expiration": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
		"conditions": append(authConds(), keyConds()...),
	})
	pB64 := base64.StdEncoding.EncodeToString(pjson)
	c := sigv4.Credential{AccessKeyID: testAccessKey, Date: "20130524", Region: "us-east-1", Service: "s3"}
	sig := hex.EncodeToString(sigv4.HMACSHA256(sigv4.DeriveSigningKey(testSecret, c), pB64))
	req := buildPost(t, map[string]string{
		"key": "k", "policy": pB64, "x-amz-signature": sig,
		"x-amz-algorithm": "AWS4-HMAC-SHA256", "x-amz-credential": testCred, "x-amz-date": testAmzDate,
	}, "upload.txt", []byte("x"))

	checkError(t, serve(s, req), http.StatusForbidden, "AccessDenied")
}

// TestPostUploadUncoveredAuthField: strict coverage rejects an auth field the
// policy fails to constrain, even though the signature itself verifies.
func TestPostUploadUncoveredAuthField(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	// keyConds covers bucket and key but omits the x-amz-* auth conditions,
	// which the form still carries.
	req := signedPostConds(t, map[string]string{"key": "k"}, keyConds(), []byte("x"))

	checkError(t, serve(s, req), http.StatusForbidden, "AccessDenied")
}

func TestPostUploadConditionMismatch(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	conds := []any{
		map[string]string{"bucket": "test-bucket"},
		[]any{"starts-with", "$key", "allowed/"},
	}
	req := signedPost(t, map[string]string{"key": "denied/x"}, conds, []byte("x"))

	checkError(t, serve(s, req), http.StatusForbidden, "AccessDenied")
}

// TestPostUploadExtraField: a field with no covering condition is rejected, the
// guard that stops a signed policy from being widened by added form fields.
func TestPostUploadExtraField(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	req := signedPost(t, map[string]string{"key": "k", "acl": "public-read"}, keyConds(), []byte("x"))

	checkError(t, serve(s, req), http.StatusForbidden, "AccessDenied")
}

func TestPostUploadLengthRange(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	conds := append(keyConds(), []any{"content-length-range", 1, 4})

	if rec := serve(s, signedPost(t, map[string]string{"key": "ok"}, conds, []byte("123"))); rec.Code != http.StatusNoContent {
		t.Fatalf("in-range upload status = %d, want 204; body %s", rec.Code, rec.Body)
	}
	checkError(t, serve(s, signedPost(t, map[string]string{"key": "big"}, conds, []byte("toolong"))),
		http.StatusBadRequest, "EntityTooLarge")
}

func TestPostUploadMissingFile(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	// hand-build a form with no file part
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	mw.WriteField("key", "k")
	mw.Close()
	req := httptest.NewRequest("POST", "/test-bucket", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())

	checkError(t, serve(s, req), http.StatusBadRequest, "InvalidArgument")
}

// TestPostUploadScope: a write outside the key's scope is denied even with a
// valid signature.
func TestPostUploadScope(t *testing.T) {
	s, _ := authedServer(t, []string{".*"}, []string{"test-bucket/allowed/.*"})
	req := signedPost(t, map[string]string{"key": "other/x"}, keyConds(), []byte("x"))

	checkError(t, serve(s, req), http.StatusForbidden, "AccessDenied")
}

// TestPostUploadAnonymous: with auth disabled, an unsigned form upload works.
func TestPostUploadAnonymous(t *testing.T) {
	s, dir := testServer(t) // anonymous
	req := buildPost(t, map[string]string{"key": "anon.txt"}, "upload.txt", []byte("free"))

	if rec := serve(s, req); rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204; body %s", rec.Code, rec.Body)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "test-bucket", "anon.txt")); string(got) != "free" {
		t.Errorf("stored object = %q", got)
	}
}

// tamper rewrites one field of an already-built multipart request, preserving
// field order with the file last.
func tamper(t *testing.T, r *http.Request, field, value string) *http.Request {
	t.Helper()
	mr, err := r.MultipartReader()
	if err != nil {
		t.Fatal(err)
	}
	form := map[string]string{}
	var fileName string
	var fileContent []byte
	for {
		part, err := mr.NextPart()
		if err != nil {
			break
		}
		buf := new(bytes.Buffer)
		buf.ReadFrom(part)
		if part.FormName() == "file" {
			fileName = part.FileName()
			fileContent = buf.Bytes()
			continue
		}
		form[part.FormName()] = buf.String()
	}
	form[field] = value
	return buildPost(t, form, fileName, fileContent)
}
