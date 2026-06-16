package server

import (
	"encoding/xml"
	"net/http/httptest"
	"strings"
	"testing"
)

// taggingBody marshals a TagSet into the request body shape S3 expects.
func taggingBody(t *testing.T, tags ...tag) string {
	t.Helper()
	var doc tagging
	doc.TagSet.Tags = tags
	b, err := xml.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// getTags fetches and decodes the stored tag set for an object.
func getTags(t *testing.T, s *server, target string) []tag {
	t.Helper()
	rec := doRequest(t, s, "GET", target+"?tagging")
	if rec.Code != 200 {
		t.Fatalf("get tagging status = %d, body = %s", rec.Code, rec.Body)
	}
	var doc tagging
	if err := xml.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("tagging response not valid XML: %v", err)
	}
	return doc.TagSet.Tags
}

func TestObjectTaggingRoundtrip(t *testing.T) {
	s, _ := testServer(t)

	// no tags yet: empty set
	if got := getTags(t, s, "/test-bucket/hello.txt"); len(got) != 0 {
		t.Fatalf("fresh object tags = %v, want none", got)
	}

	body := taggingBody(t, tag{"env", "prod"}, tag{"team", "core"})
	if rec := doPut(t, s, "/test-bucket/hello.txt?tagging", body, nil); rec.Code != 200 {
		t.Fatalf("put tagging status = %d, body = %s", rec.Code, rec.Body)
	}

	// stored, and returned sorted by key
	got := getTags(t, s, "/test-bucket/hello.txt")
	want := []tag{{"env", "prod"}, {"team", "core"}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("tags = %v, want %v", got, want)
	}

	// replace
	if rec := doPut(t, s, "/test-bucket/hello.txt?tagging", taggingBody(t, tag{"env", "dev"}), nil); rec.Code != 200 {
		t.Fatalf("replace status = %d", rec.Code)
	}
	if got := getTags(t, s, "/test-bucket/hello.txt"); len(got) != 1 || got[0] != (tag{"env", "dev"}) {
		t.Fatalf("after replace = %v", got)
	}

	// delete
	if rec := doRequest(t, s, "DELETE", "/test-bucket/hello.txt?tagging"); rec.Code != 204 {
		t.Fatalf("delete tagging status = %d", rec.Code)
	}
	if got := getTags(t, s, "/test-bucket/hello.txt"); len(got) != 0 {
		t.Fatalf("after delete = %v", got)
	}
}

func TestPutObjectTaggingHeader(t *testing.T) {
	s, _ := testServer(t)
	headers := map[string]string{"X-Amz-Tagging": "env=prod&team=core"}
	if rec := doPut(t, s, "/test-bucket/tagged.txt", "data", headers); rec.Code != 200 {
		t.Fatalf("put status = %d, body = %s", rec.Code, rec.Body)
	}
	got := getTags(t, s, "/test-bucket/tagged.txt")
	if len(got) != 2 {
		t.Fatalf("tags = %v, want 2", got)
	}
}

func TestCopyObjectTagging(t *testing.T) {
	s, _ := testServer(t)
	// seed a source object with tags
	if rec := doPut(t, s, "/test-bucket/src.txt", "data", map[string]string{"X-Amz-Tagging": "env=prod"}); rec.Code != 200 {
		t.Fatalf("seed status = %d", rec.Code)
	}

	// default directive (COPY) inherits source tags
	copyHdr := map[string]string{"X-Amz-Copy-Source": "/test-bucket/src.txt"}
	if rec := doPut(t, s, "/test-bucket/copy.txt", "", copyHdr); rec.Code != 200 {
		t.Fatalf("copy status = %d, body = %s", rec.Code, rec.Body)
	}
	if got := getTags(t, s, "/test-bucket/copy.txt"); len(got) != 1 || got[0] != (tag{"env", "prod"}) {
		t.Fatalf("copied tags = %v", got)
	}

	// REPLACE sets fresh tags from the header
	replaceHdr := map[string]string{
		"X-Amz-Copy-Source":       "/test-bucket/src.txt",
		"X-Amz-Tagging-Directive": "REPLACE",
		"X-Amz-Tagging":           "env=dev",
	}
	if rec := doPut(t, s, "/test-bucket/replaced.txt", "", replaceHdr); rec.Code != 200 {
		t.Fatalf("replace copy status = %d, body = %s", rec.Code, rec.Body)
	}
	if got := getTags(t, s, "/test-bucket/replaced.txt"); len(got) != 1 || got[0] != (tag{"env", "dev"}) {
		t.Fatalf("replaced tags = %v", got)
	}
}

func TestMultipartTagging(t *testing.T) {
	s, _ := testServer(t)

	// create with an x-amz-tagging header, upload one part, complete
	create := httptest.NewRequest("POST", "/test-bucket/mp.bin?uploads", nil)
	create.Header.Set("X-Amz-Tagging", "env=prod")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, create)
	if rec.Code != 200 {
		t.Fatalf("create status = %d, body = %s", rec.Code, rec.Body)
	}
	var init initiateMultipartUploadResult
	if err := xml.Unmarshal(rec.Body.Bytes(), &init); err != nil {
		t.Fatalf("initiate response: %v", err)
	}

	part := doPut(t, s, "/test-bucket/mp.bin?partNumber=1&uploadId="+init.UploadID, "multipart body", nil)
	if part.Code != 200 {
		t.Fatalf("upload part status = %d, body = %s", part.Code, part.Body)
	}
	etag := part.Header().Get("ETag")

	complete := "<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>" +
		etag + "</ETag></Part></CompleteMultipartUpload>"
	if rec := mpDo(t, s, "POST", "/test-bucket/mp.bin?uploadId="+init.UploadID, complete); rec.Code != 200 {
		t.Fatalf("complete status = %d, body = %s", rec.Code, rec.Body)
	}

	// the create-time tags survive onto the finished object
	if got := getTags(t, s, "/test-bucket/mp.bin"); len(got) != 1 || got[0] != (tag{"env", "prod"}) {
		t.Fatalf("multipart tags = %v, want env=prod", got)
	}
}

func TestObjectTaggingErrors(t *testing.T) {
	s, _ := testServer(t)

	// tagging a missing object
	if rec := doPut(t, s, "/test-bucket/missing.txt?tagging", taggingBody(t, tag{"a", "b"}), nil); rec.Code != 404 {
		t.Errorf("missing object: status = %d, want 404", rec.Code)
	}

	// over the 10-tag limit
	var many []tag
	for i := 0; i < 11; i++ {
		many = append(many, tag{Key: "k" + strings.Repeat("x", i), Value: "v"})
	}
	checkError(t, doPut(t, s, "/test-bucket/hello.txt?tagging", taggingBody(t, many...), nil), 400, "BadRequest")

	// invalid charset in a key
	checkError(t, doPut(t, s, "/test-bucket/hello.txt?tagging", taggingBody(t, tag{"bad key!", "v"}), nil), 400, "InvalidTag")

	// duplicate keys
	checkError(t, doPut(t, s, "/test-bucket/hello.txt?tagging", taggingBody(t, tag{"k", "1"}, tag{"k", "2"}), nil), 400, "InvalidTag")

	// malformed body
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("PUT", "/test-bucket/hello.txt?tagging", strings.NewReader("<not-tagging>")))
	if rec.Code != 400 {
		t.Errorf("malformed body status = %d, want 400", rec.Code)
	}

	// bad header on PutObject
	checkError(t, doPut(t, s, "/test-bucket/hdr.txt", "data", map[string]string{"X-Amz-Tagging": "key!=v"}), 400, "InvalidTag")
}
