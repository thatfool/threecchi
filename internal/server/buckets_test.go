package server

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidBucketName(t *testing.T) {
	cases := map[string]bool{
		"abc":                   true,
		"my-bucket":             true,
		"my.example.bucket":     true,  // dots ok when non-adjacent and not an IP
		"ab":                    false, // too short
		strings.Repeat("a", 64): false, // too long
		"Abc":                   false, // uppercase
		"a_b":                   false, // underscore
		"-abc":                  false, // leading hyphen
		"abc.":                  false, // trailing dot
		".abc":                  false, // leading dot
		"a..b":                  false, // adjacent periods
		"192.168.5.4":           false, // IPv4 format
		"10.0.0.1":              false, // IPv4 format
		"1.2.3":                 true,  // only three octets, not an IP
		"256.1.1.1":             true,  // out of range, not a valid IP
		// reserved prefixes/suffixes we deliberately allow (importable dirs)
		"xn--foo":           true,
		"sthree-bucket":     true,
		"amzn-s3-demo-x":    true,
		"my-bucket-s3alias": true,
		"data--ol-s3":       true,
	}
	for name, want := range cases {
		if got := validBucketName(name); got != want {
			t.Errorf("validBucketName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestCreateDeleteBucket(t *testing.T) {
	s, _ := testServer(t)

	rec := doPut(t, s, "/fresh-bucket", "", nil)
	if rec.Code != 200 {
		t.Fatalf("create status = %d, body = %s", rec.Code, rec.Body)
	}
	if loc := rec.Header().Get("Location"); loc != "/fresh-bucket" {
		t.Errorf("Location = %q", loc)
	}

	rec = doRequest(t, s, "GET", "/")
	var buckets listAllMyBucketsResult
	if err := xml.Unmarshal(rec.Body.Bytes(), &buckets); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, b := range buckets.Buckets {
		found = found || b.Name == "fresh-bucket"
	}
	if !found {
		t.Error("fresh-bucket missing from ListBuckets")
	}

	// object lifecycle works in the new bucket
	if rec := doPut(t, s, "/fresh-bucket/obj.txt", "x", nil); rec.Code != 200 {
		t.Fatalf("put status = %d", rec.Code)
	}
	checkError(t, doRequest(t, s, "DELETE", "/fresh-bucket"), 409, "BucketNotEmpty")
	if rec := doRequest(t, s, "DELETE", "/fresh-bucket/obj.txt"); rec.Code != 204 {
		t.Fatalf("delete object status = %d", rec.Code)
	}

	if rec := doRequest(t, s, "DELETE", "/fresh-bucket"); rec.Code != 204 {
		t.Fatalf("delete bucket status = %d, body = %s", rec.Code, rec.Body)
	}
	checkError(t, doRequest(t, s, "HEAD", "/fresh-bucket"), 404, "NoSuchBucket")
}

func TestCreateBucketErrors(t *testing.T) {
	s, dir := testServer(t)

	checkError(t, doPut(t, s, "/test-bucket", "", nil), 409, "BucketAlreadyOwnedByYou")
	checkError(t, doPut(t, s, "/UPPER", "", nil), 400, "InvalidBucketName")
	checkError(t, doPut(t, s, "/xy", "", nil), 400, "InvalidBucketName")
	// structural rules that break virtual-hosted addressing, like S3
	checkError(t, doPut(t, s, "/a..b", "", nil), 400, "InvalidBucketName")        // adjacent periods
	checkError(t, doPut(t, s, "/192.168.5.4", "", nil), 400, "InvalidBucketName") // IPv4 format
	// but a dotted, non-IP name is still fine
	if rec := doPut(t, s, "/my.example.bucket", "", nil); rec.Code != 200 {
		t.Errorf("dotted non-IP bucket name rejected: %d", rec.Code)
	}

	// valid bucket name colliding with a file in the data root
	if err := os.WriteFile(filepath.Join(dir, "occupied"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	checkError(t, doPut(t, s, "/occupied", "", nil), 409, "KeyConflict")

	// LocationConstraint body is accepted and ignored
	body := `<CreateBucketConfiguration><LocationConstraint>eu-central-1</LocationConstraint></CreateBucketConfiguration>`
	if rec := doPut(t, s, "/regional-bucket", body, nil); rec.Code != 200 {
		t.Errorf("create with LocationConstraint = %d", rec.Code)
	}

	// non-XML body is rejected like real S3 does
	checkError(t, doPut(t, s, "/garbage-bucket", "definitely not xml", nil), 400, "MalformedXML")
	checkError(t, doPut(t, s, "/garbage-bucket", `<WrongRoot/>`, nil), 400, "MalformedXML")

	// copy with an empty destination key must not become a CreateBucket
	rec := doPut(t, s, "/oops-bucket", "", map[string]string{"X-Amz-Copy-Source": "/test-bucket/hello.txt"})
	checkError(t, rec, 400, "InvalidArgument")
}

func TestDeleteBucketErrors(t *testing.T) {
	s, _ := testServer(t)
	checkError(t, doRequest(t, s, "DELETE", "/absent-bucket"), 404, "NoSuchBucket")
	checkError(t, doRequest(t, s, "DELETE", "/test-bucket"), 409, "BucketNotEmpty")
}
