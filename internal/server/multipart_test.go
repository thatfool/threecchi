package server

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mpDo(t *testing.T, s *server, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

// multipartETag computes the expected "-N" ETag for the given part bodies.
func multipartETag(parts ...string) string {
	var digests []byte
	for _, p := range parts {
		sum := md5.Sum([]byte(p))
		digests = append(digests, sum[:]...)
	}
	final := md5.Sum(digests)
	return fmt.Sprintf(`"%s-%d"`, hex.EncodeToString(final[:]), len(parts))
}

func initiateUpload(t *testing.T, s *server, bucket, key string) string {
	t.Helper()
	rec := mpDo(t, s, "POST", "/"+bucket+"/"+key+"?uploads", "")
	if rec.Code != 200 {
		t.Fatalf("initiate = %d, body = %s", rec.Code, rec.Body)
	}
	var res initiateMultipartUploadResult
	if err := xml.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.UploadID == "" {
		t.Fatal("empty UploadId")
	}
	return res.UploadID
}

func uploadPart(t *testing.T, s *server, bucket, key, id string, n int, body string) string {
	t.Helper()
	rec := mpDo(t, s, "PUT", fmt.Sprintf("/%s/%s?partNumber=%d&uploadId=%s", bucket, key, n, id), body)
	if rec.Code != 200 {
		t.Fatalf("upload part %d = %d, body = %s", n, rec.Code, rec.Body)
	}
	et := rec.Header().Get("ETag")
	if et != fmt.Sprintf(`"%x"`, md5.Sum([]byte(body))) {
		t.Errorf("part %d ETag = %q", n, et)
	}
	return et
}

func TestMultipartLifecycle(t *testing.T) {
	s, _ := testServer(t)
	const p1 = "first part of the object "
	const p2 = "and the second part here"

	id := initiateUpload(t, s, "test-bucket", "big/obj.dat")
	e1 := uploadPart(t, s, "test-bucket", "big/obj.dat", id, 1, p1)
	e2 := uploadPart(t, s, "test-bucket", "big/obj.dat", id, 2, p2)

	body := fmt.Sprintf(`<CompleteMultipartUpload>
		<Part><PartNumber>1</PartNumber><ETag>%s</ETag></Part>
		<Part><PartNumber>2</PartNumber><ETag>%s</ETag></Part>
	</CompleteMultipartUpload>`, e1, e2)
	rec := mpDo(t, s, "POST", "/test-bucket/big/obj.dat?uploadId="+id, body)
	if rec.Code != 200 {
		t.Fatalf("complete = %d, body = %s", rec.Code, rec.Body)
	}
	var res completeMultipartUploadResult
	if err := xml.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.ETag != multipartETag(p1, p2) {
		t.Errorf("complete ETag = %q, want %q", res.ETag, multipartETag(p1, p2))
	}

	// assembled object is served with the multipart ETag
	get := doRequest(t, s, "GET", "/test-bucket/big/obj.dat")
	if get.Body.String() != p1+p2 {
		t.Errorf("assembled body = %q", get.Body.String())
	}
	if get.Header().Get("ETag") != multipartETag(p1, p2) {
		t.Errorf("GET ETag = %q", get.Header().Get("ETag"))
	}

	// upload state is gone
	if rec := mpDo(t, s, "GET", "/test-bucket/big/obj.dat?uploadId="+id, ""); rec.Code != 404 {
		t.Errorf("ListParts after complete = %d, want 404", rec.Code)
	}
}

// TestMultipartCompleteConditional: If-None-Match on completion must be
// honored, not silently ignored (conditional-write locking).
// TestUploadPartCopy: parts whose bytes come from an existing object (here two
// byte ranges of one source) reassemble into the destination, completing with
// the same ETag scheme as body-uploaded parts.
func TestUploadPartCopy(t *testing.T) {
	s, dir := testServer(t)
	const src = "0123456789abcdef" // 16-byte source
	if err := os.WriteFile(filepath.Join(dir, "test-bucket", "src.bin"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	copyPart := func(id string, n int, rng string) copyPartResult {
		t.Helper()
		h := map[string]string{"X-Amz-Copy-Source": "/test-bucket/src.bin"}
		if rng != "" {
			h["X-Amz-Copy-Source-Range"] = rng
		}
		rec := doRequestH(t, s, "PUT", fmt.Sprintf("/test-bucket/dest.bin?partNumber=%d&uploadId=%s", n, id), h)
		if rec.Code != 200 {
			t.Fatalf("copy part %d = %d, body = %s", n, rec.Code, rec.Body)
		}
		var res copyPartResult
		if err := xml.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatal(err)
		}
		return res
	}

	id := initiateUpload(t, s, "test-bucket", "dest.bin")
	r1 := copyPart(id, 1, "bytes=0-7")
	r2 := copyPart(id, 2, "bytes=8-15")
	if r1.ETag != multipartPartETag(src[:8]) || r2.ETag != multipartPartETag(src[8:]) {
		t.Errorf("copy-part ETags = %q, %q", r1.ETag, r2.ETag)
	}

	body := fmt.Sprintf(`<CompleteMultipartUpload>
		<Part><PartNumber>1</PartNumber><ETag>%s</ETag></Part>
		<Part><PartNumber>2</PartNumber><ETag>%s</ETag></Part>
	</CompleteMultipartUpload>`, r1.ETag, r2.ETag)
	if rec := mpDo(t, s, "POST", "/test-bucket/dest.bin?uploadId="+id, body); rec.Code != 200 {
		t.Fatalf("complete = %d, body = %s", rec.Code, rec.Body)
	}
	if get := doRequest(t, s, "GET", "/test-bucket/dest.bin"); get.Body.String() != src {
		t.Errorf("assembled body = %q, want %q", get.Body.String(), src)
	}
}

func TestUploadPartCopyErrors(t *testing.T) {
	s, _ := testServer(t)
	id := initiateUpload(t, s, "test-bucket", "dest.bin")
	cp := func(uploadID, source, rng string) *httptest.ResponseRecorder {
		h := map[string]string{"X-Amz-Copy-Source": source}
		if rng != "" {
			h["X-Amz-Copy-Source-Range"] = rng
		}
		return doRequestH(t, s, "PUT", "/test-bucket/dest.bin?partNumber=1&uploadId="+uploadID, h)
	}
	checkError(t, cp(id, "/test-bucket/nope.bin", ""), 404, "NoSuchKey")
	checkError(t, cp(id, "/no-bucket/x", ""), 404, "NoSuchBucket")
	checkError(t, cp(id, "/test-bucket/hello.txt", "bytes=0-9999"), 400, "InvalidArgument") // past EOF
	checkError(t, cp(id, "/test-bucket/hello.txt", "bytes=0-"), 400, "InvalidArgument")     // missing bound
	checkError(t, cp("nope", "/test-bucket/hello.txt", ""), 404, "NoSuchUpload")
}

// TestMultipartCompleteConditional: If-None-Match on completion must be
// honored, not silently ignored (conditional-write locking).
func TestMultipartCompleteConditional(t *testing.T) {
	s, _ := testServer(t)

	complete := func(key, id, etag, ifNoneMatch string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>%s</ETag></Part></CompleteMultipartUpload>`, etag)
		req := httptest.NewRequest("POST", "/test-bucket/"+key+"?uploadId="+id, strings.NewReader(body))
		req.Header.Set("If-None-Match", ifNoneMatch)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		return rec
	}

	// completing onto an existing key with If-None-Match:* fails the precondition
	id := initiateUpload(t, s, "test-bucket", "hello.txt")
	e1 := uploadPart(t, s, "test-bucket", "hello.txt", id, 1, "overwrite")
	checkError(t, complete("hello.txt", id, e1, "*"), 412, "PreconditionFailed")

	// the same on a fresh key succeeds
	id2 := initiateUpload(t, s, "test-bucket", "fresh.dat")
	e2 := uploadPart(t, s, "test-bucket", "fresh.dat", id2, 1, "brandnew")
	if rec := complete("fresh.dat", id2, e2, "*"); rec.Code != 200 {
		t.Fatalf("conditional complete on fresh key = %d, body = %s", rec.Code, rec.Body)
	}
}

// TestMultipartUnknownQueryParam: every multipart operation rejects query
// parameters it does not implement instead of silently ignoring them. The
// guard runs before the upload lookup, so a bogus uploadId still 501s.
func TestMultipartUnknownQueryParam(t *testing.T) {
	s, _ := testServer(t)
	for _, tc := range []struct{ method, target string }{
		{"POST", "/test-bucket/k.dat?uploads&garbage=1"},          // create
		{"GET", "/test-bucket?uploads&garbage=1"},                 // list uploads
		{"PUT", "/test-bucket/k.dat?partNumber=1&uploadId=x&y=1"}, // upload part
		{"POST", "/test-bucket/k.dat?uploadId=x&garbage=1"},       // complete
		{"DELETE", "/test-bucket/k.dat?uploadId=x&garbage=1"},     // abort
		{"GET", "/test-bucket/k.dat?uploadId=x&garbage=1"},        // list parts
	} {
		t.Run(tc.method+" "+tc.target, func(t *testing.T) {
			checkError(t, mpDo(t, s, tc.method, tc.target, ""), 501, "NotImplemented")
		})
	}
}

func TestMultipartListPartsAndUploads(t *testing.T) {
	s, _ := testServer(t)
	id := initiateUpload(t, s, "test-bucket", "k.dat")
	uploadPart(t, s, "test-bucket", "k.dat", id, 1, "aaaa")
	uploadPart(t, s, "test-bucket", "k.dat", id, 2, "bb")

	rec := mpDo(t, s, "GET", "/test-bucket/k.dat?uploadId="+id, "")
	var parts listPartsResult
	if err := xml.Unmarshal(rec.Body.Bytes(), &parts); err != nil {
		t.Fatal(err)
	}
	if len(parts.Parts) != 2 || parts.Parts[0].Size != 4 || parts.Parts[1].Size != 2 {
		t.Errorf("ListParts = %+v", parts.Parts)
	}

	rec = doRequest(t, s, "GET", "/test-bucket?uploads")
	var ups listMultipartUploadsResult
	if err := xml.Unmarshal(rec.Body.Bytes(), &ups); err != nil {
		t.Fatal(err)
	}
	if len(ups.Uploads) != 1 || ups.Uploads[0].UploadID != id || ups.Uploads[0].Key != "k.dat" {
		t.Errorf("ListMultipartUploads = %+v", ups.Uploads)
	}
}

func TestMultipartAbort(t *testing.T) {
	s, dir := testServer(t)
	id := initiateUpload(t, s, "test-bucket", "k.dat")
	uploadPart(t, s, "test-bucket", "k.dat", id, 1, "data")

	if rec := mpDo(t, s, "DELETE", "/test-bucket/k.dat?uploadId="+id, ""); rec.Code != 204 {
		t.Fatalf("abort = %d", rec.Code)
	}
	// part dir is gone and the upload no longer lists
	if _, err := os.Stat(filepath.Join(dir, ".threecchi", "uploads", id)); !os.IsNotExist(err) {
		t.Errorf("part directory survived abort: %v", err)
	}
	rec := doRequest(t, s, "GET", "/test-bucket?uploads")
	var ups listMultipartUploadsResult
	xml.Unmarshal(rec.Body.Bytes(), &ups)
	if len(ups.Uploads) != 0 {
		t.Errorf("upload still listed after abort: %+v", ups.Uploads)
	}
	// the object was never created
	if rec := doRequest(t, s, "GET", "/test-bucket/k.dat"); rec.Code != 404 {
		t.Errorf("aborted object exists: %d", rec.Code)
	}
}

func TestMultipartErrors(t *testing.T) {
	s, _ := testServer(t)
	id := initiateUpload(t, s, "test-bucket", "k.dat")
	uploadPart(t, s, "test-bucket", "k.dat", id, 1, "hello")

	// unknown upload id
	checkError(t, mpDo(t, s, "GET", "/test-bucket/k.dat?uploadId=nope", ""), 404, "NoSuchUpload")
	checkError(t, mpDo(t, s, "PUT", "/test-bucket/k.dat?partNumber=1&uploadId=nope", "x"), 404, "NoSuchUpload")

	// invalid part number
	checkError(t, mpDo(t, s, "PUT", "/test-bucket/k.dat?partNumber=0&uploadId="+id, "x"), 400, "InvalidArgument")

	// wrong etag in complete
	bad := `<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>"deadbeef"</ETag></Part></CompleteMultipartUpload>`
	checkError(t, mpDo(t, s, "POST", "/test-bucket/k.dat?uploadId="+id, bad), 400, "InvalidPart")

	// out of order
	uploadPart(t, s, "test-bucket", "k.dat", id, 2, "world")
	ooo := fmt.Sprintf(`<CompleteMultipartUpload>
		<Part><PartNumber>2</PartNumber><ETag>%s</ETag></Part>
		<Part><PartNumber>1</PartNumber><ETag>%s</ETag></Part>
	</CompleteMultipartUpload>`, multipartPartETag("world"), multipartPartETag("hello"))
	checkError(t, mpDo(t, s, "POST", "/test-bucket/k.dat?uploadId="+id, ooo), 400, "InvalidPartOrder")

	// empty complete body
	checkError(t, mpDo(t, s, "POST", "/test-bucket/k.dat?uploadId="+id, "<CompleteMultipartUpload></CompleteMultipartUpload>"), 400, "MalformedXML")
}

func multipartPartETag(body string) string {
	return fmt.Sprintf(`"%x"`, md5.Sum([]byte(body)))
}

func TestMultipartEntityTooSmall(t *testing.T) {
	s, _ := testServer(t)
	s.minPartSize = 100 // enforce a small-but-nonzero minimum for the test

	id := initiateUpload(t, s, "test-bucket", "k.dat")
	e1 := uploadPart(t, s, "test-bucket", "k.dat", id, 1, "tiny") // 4 bytes, non-final
	e2 := uploadPart(t, s, "test-bucket", "k.dat", id, 2, "last part")

	body := fmt.Sprintf(`<CompleteMultipartUpload>
		<Part><PartNumber>1</PartNumber><ETag>%s</ETag></Part>
		<Part><PartNumber>2</PartNumber><ETag>%s</ETag></Part>
	</CompleteMultipartUpload>`, e1, e2)
	// non-final part below the minimum is rejected like real S3
	checkError(t, mpDo(t, s, "POST", "/test-bucket/k.dat?uploadId="+id, body), 400, "EntityTooSmall")

	// a single (final) part is exempt from the minimum
	id2 := initiateUpload(t, s, "test-bucket", "solo.dat")
	es := uploadPart(t, s, "test-bucket", "solo.dat", id2, 1, "x")
	solo := fmt.Sprintf(`<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>%s</ETag></Part></CompleteMultipartUpload>`, es)
	if rec := mpDo(t, s, "POST", "/test-bucket/solo.dat?uploadId="+id2, solo); rec.Code != 200 {
		t.Errorf("single-part complete = %d, want 200 (last part exempt)", rec.Code)
	}
}
