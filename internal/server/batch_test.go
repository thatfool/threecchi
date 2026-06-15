package server

import (
	"encoding/xml"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func doBatchDelete(t *testing.T, s *server, bucket, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", "/"+bucket+"?delete", strings.NewReader(body))
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func TestDeleteObjects(t *testing.T) {
	s, dir := testServer(t)

	body := `<Delete>
		<Object><Key>hello.txt</Key></Object>
		<Object><Key>sub/nested.bin</Key></Object>
		<Object><Key>never-existed.txt</Key></Object>
	</Delete>`
	rec := doBatchDelete(t, s, "test-bucket", body)
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	var res deleteResult
	if err := xml.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Deleted) != 3 || len(res.Errors) != 0 {
		t.Fatalf("Deleted = %d, Errors = %d, want 3/0 (%s)", len(res.Deleted), len(res.Errors), rec.Body)
	}
	if rec := doRequest(t, s, "GET", "/test-bucket/hello.txt"); rec.Code != 404 {
		t.Error("hello.txt survived batch delete")
	}
	// emptied folder is pruned
	if _, err := os.Stat(filepath.Join(dir, "test-bucket", "sub")); !os.IsNotExist(err) {
		t.Errorf("empty folder survived: %v", err)
	}
}

func TestDeleteObjectsQuietAndErrors(t *testing.T) {
	s, _ := testServer(t)

	body := `<Delete>
		<Quiet>true</Quiet>
		<Object><Key>hello.txt</Key></Object>
		<Object><Key>versioned.txt</Key><VersionId>v1</VersionId></Object>
		<Object><Key>../escape.txt</Key></Object>
	</Delete>`
	rec := doBatchDelete(t, s, "test-bucket", body)
	if rec.Code != 200 {
		t.Fatalf("status = %d", rec.Code)
	}
	var res deleteResult
	if err := xml.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Deleted) != 0 {
		t.Errorf("quiet mode returned %d Deleted entries", len(res.Deleted))
	}
	if len(res.Errors) != 2 {
		t.Fatalf("Errors = %d, want 2 (%s)", len(res.Errors), rec.Body)
	}
	codes := map[string]string{}
	for _, e := range res.Errors {
		codes[e.Key] = e.Code
	}
	if codes["versioned.txt"] != "NotImplemented" {
		t.Errorf("versioned key code = %q", codes["versioned.txt"])
	}
	if codes["../escape.txt"] != "InvalidArgument" {
		t.Errorf("unsafe key code = %q", codes["../escape.txt"])
	}
	// the valid key was still deleted despite the errors
	if rec := doRequest(t, s, "GET", "/test-bucket/hello.txt"); rec.Code != 404 {
		t.Error("valid key survived mixed batch")
	}
}

func TestDeleteObjectsRejections(t *testing.T) {
	s, _ := testServer(t)

	checkError(t, doBatchDelete(t, s, "absent-bucket", `<Delete><Object><Key>k</Key></Object></Delete>`), 404, "NoSuchBucket")
	checkError(t, doBatchDelete(t, s, "test-bucket", "not xml"), 400, "MalformedXML")
	checkError(t, doBatchDelete(t, s, "test-bucket", `<Delete></Delete>`), 400, "MalformedXML")

	var big strings.Builder
	big.WriteString("<Delete>")
	for i := range maxBatchDelete + 1 {
		fmt.Fprintf(&big, "<Object><Key>k%d</Key></Object>", i)
	}
	big.WriteString("</Delete>")
	checkError(t, doBatchDelete(t, s, "test-bucket", big.String()), 400, "MalformedXML")

	// bare POST and other POST subresources stay unimplemented
	rec := doRequest(t, s, "POST", "/test-bucket")
	checkError(t, rec, 501, "NotImplemented")
	rec = doRequest(t, s, "POST", "/test-bucket?uploads")
	checkError(t, rec, 501, "NotImplemented")
}
