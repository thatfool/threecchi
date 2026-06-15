package server

import (
	"encoding/xml"
	"testing"
)

const sseHeader = "X-Amz-Server-Side-Encryption"

// TestSSERejectedByDefault: without -fake-sse, any server-side-encryption
// request is refused rather than silently stored as plaintext.
func TestSSERejectedByDefault(t *testing.T) {
	s, _ := testServer(t) // fakeSSE is false

	sse := map[string]string{sseHeader: "AES256"}
	checkError(t, doPut(t, s, "/test-bucket/enc.txt", "data", sse), 501, "NotImplemented")
	checkError(t, doCopy(t, s, "/test-bucket/copy.txt", "/test-bucket/hello.txt", sse), 501, "NotImplemented")
	checkError(t, doRequestH(t, s, "POST", "/test-bucket/mp.bin?uploads", sse), 501, "NotImplemented")

	// a plain write still succeeds and echoes nothing
	rec := doPut(t, s, "/test-bucket/plain.txt", "data", nil)
	if rec.Code != 200 {
		t.Fatalf("plain put = %d", rec.Code)
	}
	if got := rec.Header().Get(sseHeader); got != "" {
		t.Errorf("plain put echoed SSE header %q", got)
	}
}

// TestFakeSSEEchoed: with -fake-sse, the requested algorithm is recorded and
// echoed back across the object's lifecycle, though nothing is encrypted.
func TestFakeSSEEchoed(t *testing.T) {
	s, _ := testServer(t)
	s.fakeSSE = true

	// PUT records and echoes the algorithm...
	rec := doPut(t, s, "/test-bucket/enc.txt", "secret", map[string]string{sseHeader: "AES256"})
	if rec.Code != 200 {
		t.Fatalf("put = %d, body = %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get(sseHeader); got != "AES256" {
		t.Errorf("put echo = %q, want AES256", got)
	}
	// ...and HEAD/GET report it on later requests (persisted in metadata)
	if got := doRequest(t, s, "HEAD", "/test-bucket/enc.txt").Header().Get(sseHeader); got != "AES256" {
		t.Errorf("head echo = %q, want AES256", got)
	}
	get := doRequest(t, s, "GET", "/test-bucket/enc.txt")
	if got := get.Header().Get(sseHeader); got != "AES256" {
		t.Errorf("get echo = %q, want AES256", got)
	}
	if get.Body.String() != "secret" { // plaintext: we never encrypted
		t.Errorf("body = %q", get.Body.String())
	}

	// copy carries the destination's requested algorithm
	rec = doCopy(t, s, "/test-bucket/enc-copy.txt", "/test-bucket/hello.txt", map[string]string{sseHeader: "aws:kms"})
	if rec.Code != 200 || rec.Header().Get(sseHeader) != "aws:kms" {
		t.Errorf("copy = %d, echo = %q", rec.Code, rec.Header().Get(sseHeader))
	}

	// multipart: initiate -> complete -> head all carry the algorithm
	rec = doRequestH(t, s, "POST", "/test-bucket/mp.bin?uploads", map[string]string{sseHeader: "AES256"})
	if rec.Code != 200 || rec.Header().Get(sseHeader) != "AES256" {
		t.Fatalf("initiate = %d, echo = %q, body = %s", rec.Code, rec.Header().Get(sseHeader), rec.Body)
	}
	var init initiateMultipartUploadResult
	if err := xml.Unmarshal(rec.Body.Bytes(), &init); err != nil {
		t.Fatal(err)
	}
	e1 := uploadPart(t, s, "test-bucket", "mp.bin", init.UploadID, 1, "the only part")
	body := `<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>` + e1 + `</ETag></Part></CompleteMultipartUpload>`
	rec = mpDo(t, s, "POST", "/test-bucket/mp.bin?uploadId="+init.UploadID, body)
	if rec.Code != 200 || rec.Header().Get(sseHeader) != "AES256" {
		t.Fatalf("complete = %d, echo = %q, body = %s", rec.Code, rec.Header().Get(sseHeader), rec.Body)
	}
	if got := doRequest(t, s, "HEAD", "/test-bucket/mp.bin").Header().Get(sseHeader); got != "AES256" {
		t.Errorf("multipart head echo = %q, want AES256", got)
	}
}
