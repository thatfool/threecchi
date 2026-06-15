package server

import (
	"encoding/xml"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

// listingServer serves alpha-bucket with keys (in S3 key order):
// a.txt, dir.txt, dir/b.txt, dir/sub/c.txt, e.txt, sp ace.txt
// plus beta-bucket/x.txt, an invalid bucket dir, and a stray root file.
// Note dir.txt sorts before dir/b.txt but a filesystem walk visits dir/ first.
func listingServer(t *testing.T) *server {
	t.Helper()
	dir := t.TempDir()
	for _, f := range []string{
		"alpha-bucket/a.txt",
		"alpha-bucket/dir.txt",
		"alpha-bucket/dir/b.txt",
		"alpha-bucket/dir/sub/c.txt",
		"alpha-bucket/e.txt",
		"alpha-bucket/sp ace.txt",
		"beta-bucket/x.txt",
		"_not_a_bucket/y.txt",
		"stray.txt",
	} {
		path := filepath.Join(dir, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(f), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return newServerForTest(t, dir)
}

func listV2(t *testing.T, s *server, params url.Values) listBucketResultV2 {
	t.Helper()
	rec := doRequest(t, s, "GET", "/alpha-bucket?list-type=2&"+params.Encode())
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	var res listBucketResultV2
	if err := xml.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	return res
}

func keys(contents []xmlObject) []string {
	var out []string
	for _, c := range contents {
		out = append(out, c.Key)
	}
	return out
}

func prefixStrings(ps []xmlCommonPrefix) []string {
	var out []string
	for _, p := range ps {
		out = append(out, p.Prefix)
	}
	return out
}

func equalStrings(t *testing.T, what string, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s = %v, want %v", what, got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("%s = %v, want %v", what, got, want)
		}
	}
}

func TestListBuckets(t *testing.T) {
	s := listingServer(t)
	rec := doRequest(t, s, "GET", "/")
	if rec.Code != 200 {
		t.Fatalf("status = %d", rec.Code)
	}
	var res listAllMyBucketsResult
	if err := xml.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, b := range res.Buckets {
		names = append(names, b.Name)
		if b.CreationDate == "" {
			t.Errorf("bucket %s missing CreationDate", b.Name)
		}
	}
	equalStrings(t, "buckets", names, []string{"alpha-bucket", "beta-bucket"})
}

func TestListObjectsV2(t *testing.T) {
	s := listingServer(t)
	all := []string{"a.txt", "dir.txt", "dir/b.txt", "dir/sub/c.txt", "e.txt", "sp ace.txt"}

	res := listV2(t, s, url.Values{})
	equalStrings(t, "keys", keys(res.Contents), all)
	if res.KeyCount != 6 || res.IsTruncated {
		t.Errorf("KeyCount = %d, IsTruncated = %v", res.KeyCount, res.IsTruncated)
	}

	res = listV2(t, s, url.Values{"prefix": {"dir/"}})
	equalStrings(t, "keys", keys(res.Contents), []string{"dir/b.txt", "dir/sub/c.txt"})

	res = listV2(t, s, url.Values{"delimiter": {"/"}})
	equalStrings(t, "keys", keys(res.Contents), []string{"a.txt", "dir.txt", "e.txt", "sp ace.txt"})
	equalStrings(t, "prefixes", prefixStrings(res.CommonPrefixes), []string{"dir/"})

	res = listV2(t, s, url.Values{"prefix": {"dir/"}, "delimiter": {"/"}})
	equalStrings(t, "keys", keys(res.Contents), []string{"dir/b.txt"})
	equalStrings(t, "prefixes", prefixStrings(res.CommonPrefixes), []string{"dir/sub/"})

	res = listV2(t, s, url.Values{"start-after": {"dir/sub/c.txt"}})
	equalStrings(t, "keys", keys(res.Contents), []string{"e.txt", "sp ace.txt"})
}

func TestListObjectsV2Pagination(t *testing.T) {
	s := listingServer(t)
	var got []string
	params := url.Values{"max-keys": {"2"}}
	for range 10 {
		res := listV2(t, s, params)
		got = append(got, keys(res.Contents)...)
		if !res.IsTruncated {
			break
		}
		if res.NextContinuationToken == "" {
			t.Fatal("truncated without NextContinuationToken")
		}
		params = url.Values{"max-keys": {"2"}, "continuation-token": {res.NextContinuationToken}}
	}
	equalStrings(t, "paged keys", got,
		[]string{"a.txt", "dir.txt", "dir/b.txt", "dir/sub/c.txt", "e.txt", "sp ace.txt"})
}

func TestListObjectsV2PaginationWithDelimiter(t *testing.T) {
	s := listingServer(t)
	// merged item order: a.txt, dir.txt, dir/, e.txt, sp ace.txt
	res := listV2(t, s, url.Values{"delimiter": {"/"}, "max-keys": {"3"}})
	equalStrings(t, "page1 keys", keys(res.Contents), []string{"a.txt", "dir.txt"})
	equalStrings(t, "page1 prefixes", prefixStrings(res.CommonPrefixes), []string{"dir/"})
	if !res.IsTruncated {
		t.Fatal("expected truncation")
	}
	res = listV2(t, s, url.Values{"delimiter": {"/"}, "continuation-token": {res.NextContinuationToken}})
	equalStrings(t, "page2 keys", keys(res.Contents), []string{"e.txt", "sp ace.txt"})
	if len(res.CommonPrefixes) != 0 || res.IsTruncated {
		t.Errorf("page2 prefixes = %v, IsTruncated = %v", res.CommonPrefixes, res.IsTruncated)
	}
}

func TestListObjectsV1(t *testing.T) {
	s := listingServer(t)
	rec := doRequest(t, s, "GET", "/alpha-bucket?marker=dir.txt")
	var res listBucketResult
	if err := xml.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	equalStrings(t, "keys", keys(res.Contents), []string{"dir/b.txt", "dir/sub/c.txt", "e.txt", "sp ace.txt"})
	if res.Marker != "dir.txt" {
		t.Errorf("Marker = %q", res.Marker)
	}
	if res.Contents[0].Owner == nil {
		t.Error("v1 Contents missing Owner")
	}

	// NextMarker is only returned when a delimiter is set
	rec = doRequest(t, s, "GET", "/alpha-bucket?delimiter=/&max-keys=3")
	res = listBucketResult{}
	if err := xml.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if !res.IsTruncated || res.NextMarker != "dir/" {
		t.Errorf("IsTruncated = %v, NextMarker = %q, want true, dir/", res.IsTruncated, res.NextMarker)
	}
}

func TestListObjectsEncodingType(t *testing.T) {
	s := listingServer(t)
	res := listV2(t, s, url.Values{"encoding-type": {"url"}, "prefix": {"sp"}})
	equalStrings(t, "keys", keys(res.Contents), []string{"sp%20ace.txt"})
	if res.EncodingType != "url" {
		t.Errorf("EncodingType = %q", res.EncodingType)
	}
}

func TestListObjectsErrors(t *testing.T) {
	s := listingServer(t)
	for _, tc := range []struct {
		target string
		status int
		code   string
	}{
		{"/no-such-bucket", 404, "NoSuchBucket"},
		{"/alpha-bucket?acl", 501, "NotImplemented"},
		{"/alpha-bucket?max-keys=banana", 400, "InvalidArgument"},
		{"/alpha-bucket?list-type=2&continuation-token=%2Fnot-base64%2F", 400, "InvalidArgument"},
		{"/alpha-bucket?encoding-type=base64", 400, "InvalidArgument"},
		{"/alpha-bucket?list-type=5", 400, "InvalidArgument"},
		{"/alpha-bucket?list-type=2&marker=x", 400, "InvalidArgument"},
		{"/alpha-bucket?start-after=x", 400, "InvalidArgument"},
		{"/alpha-bucket?fetch-owner=true", 400, "InvalidArgument"},
		{"/alpha-bucket/missing.txt?tagging", 404, "NoSuchKey"},
	} {
		t.Run(tc.target, func(t *testing.T) {
			checkError(t, doRequest(t, s, "GET", tc.target), tc.status, tc.code)
		})
	}
}

func TestGetObjectTagging(t *testing.T) {
	s := listingServer(t)
	rec := doRequest(t, s, "GET", "/alpha-bucket/a.txt?tagging")
	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var tag tagging
	if err := xml.Unmarshal(rec.Body.Bytes(), &tag); err != nil {
		t.Fatalf("response is not valid Tagging XML: %v", err)
	}
}
