package server

import (
	"net/http/httptest"
	"testing"
)

// TestPresignedAuthErrors drives verifyPresigned's validation branches: each
// crafted query is missing or malforms a required presign parameter.
func TestPresignedAuthErrors(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	const scope = "20130524/us-east-1/s3/aws4_request"
	for name, query := range map[string]string{
		"bad algorithm":  "X-Amz-Algorithm=NOPE",
		"missing params": "X-Amz-Algorithm=AWS4-HMAC-SHA256",
		"bad cred scope": "X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Signature=s&X-Amz-Date=20130524T000000Z&X-Amz-SignedHeaders=host&X-Amz-Credential=AKID/x",
		"bad expires":    "X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Signature=s&X-Amz-Date=20130524T000000Z&X-Amz-SignedHeaders=host&X-Amz-Credential=AKID/" + scope + "&X-Amz-Expires=0",
		"unknown key":    "X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Signature=s&X-Amz-Date=20130524T000000Z&X-Amz-SignedHeaders=host&X-Amz-Credential=NOPE/" + scope + "&X-Amz-Expires=900",
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, httptest.NewRequest("GET", "/test-bucket/hello.txt?"+query, nil))
			if rec.Code == 200 {
				t.Errorf("%s: expected an auth error, got 200", name)
			}
		})
	}
}

// TestHeaderAuthMissingDate: a structurally valid Authorization header without
// X-Amz-Date is rejected.
func TestHeaderAuthMissingDate(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	req := httptest.NewRequest("GET", "/test-bucket/hello.txt", nil)
	req.Header.Set("Authorization",
		"AWS4-HMAC-SHA256 Credential="+testAccessKey+"/20130524/us-east-1/s3/aws4_request,SignedHeaders=host,Signature=deadbeef")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	checkError(t, rec, 403, "AccessDenied")
}

// TestTaggingErrors: GetObjectTagging guards bucket existence and query shape.
func TestTaggingErrors(t *testing.T) {
	s, _ := testServer(t)
	checkError(t, doRequest(t, s, "GET", "/no-such-bucket/k?tagging"), 404, "NoSuchBucket")
	checkError(t, doRequest(t, s, "GET", "/test-bucket/hello.txt?tagging&bogus"), 501, "NotImplemented")
}

// TestMultipartInitiateErrors covers CreateMultipartUpload's guard branches,
// which the happy-path multipart tests don't reach.
func TestMultipartInitiateErrors(t *testing.T) {
	s, _ := testServer(t)
	checkError(t, doRequestH(t, s, "POST", "/no-such-bucket/k?uploads", nil), 404, "NoSuchBucket")
	checkError(t, doRequestH(t, s, "POST", "/test-bucket/dir/?uploads", nil), 400, "InvalidArgument")
}

// TestDeleteBucketNotEmpty: a bucket holding objects cannot be deleted.
func TestDeleteBucketNotEmpty(t *testing.T) {
	s, _ := testServer(t)
	checkError(t, doRequest(t, s, "DELETE", "/test-bucket"), 409, "BucketNotEmpty")
}

// TestQueryGuardRejections: each endpoint rejects an unknown query parameter
// via guardQuery rather than silently ignoring it.
func TestQueryGuardRejections(t *testing.T) {
	s, _ := testServer(t)
	for _, target := range []string{
		"/test-bucket/hello.txt?bogus",  // getObject
		"/test-bucket?bogus",            // bucketGet
		"/test-bucket?location&bogus",   // getBucketLocation
		"/test-bucket?versioning&bogus", // getBucketVersioning
	} {
		checkError(t, doRequest(t, s, "GET", target), 501, "NotImplemented")
	}
	// PUT/DELETE object reject unknown params too
	checkError(t, doPut(t, s, "/test-bucket/k?bogus", "x", nil), 501, "NotImplemented")
	checkError(t, doRequest(t, s, "DELETE", "/test-bucket/hello.txt?bogus"), 501, "NotImplemented")

	// an unsupported method on a bucket path is NotImplemented
	checkError(t, doRequest(t, s, "PATCH", "/test-bucket"), 501, "NotImplemented")
}
