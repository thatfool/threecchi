package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// putWithACL stores an object through the signing SDK client with a canned ACL.
func putWithACL(t *testing.T, c *s3.Client, key string, acl types.ObjectCannedACL, body string) {
	t.Helper()
	_, err := c.PutObject(t.Context(), &s3.PutObjectInput{
		Bucket: aws.String("test-bucket"), Key: aws.String(key),
		Body: strings.NewReader(body), ACL: acl,
	})
	if err != nil {
		t.Fatalf("PutObject %s acl=%s: %v", key, acl, err)
	}
}

// anonGet issues an unsigned request against the server, the way a browser or
// curl on the LAN would.
func anonGet(s *server, method, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec
}

func TestPublicReadServesUnsigned(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	c := authedSDKClient(t, s, "us-east-1", testSecret)
	putWithACL(t, c, "pub.txt", types.ObjectCannedACLPublicRead, "open sesame")
	putWithACL(t, c, "priv.txt", types.ObjectCannedACLPrivate, "secret")

	rec := anonGet(s, "GET", "/test-bucket/pub.txt")
	if rec.Code != http.StatusOK || rec.Body.String() != "open sesame" {
		t.Fatalf("anon GET public: status %d body %q", rec.Code, rec.Body)
	}
	if rec := anonGet(s, "HEAD", "/test-bucket/pub.txt"); rec.Code != http.StatusOK {
		t.Errorf("anon HEAD public: status %d", rec.Code)
	}
	if rec := anonGet(s, "GET", "/test-bucket/priv.txt"); rec.Code != http.StatusForbidden {
		t.Errorf("anon GET private: status %d, want 403", rec.Code)
	}
	if rec := anonGet(s, "GET", "/test-bucket/missing.txt"); rec.Code != http.StatusNotFound {
		t.Errorf("anon GET missing: status %d, want 404", rec.Code)
	}
}

// TestPublicReadScopedToObjectReads: public-read exposes object content only,
// never listing, bucket operations, or object subresources.
func TestPublicReadScopedToObjectReads(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	c := authedSDKClient(t, s, "us-east-1", testSecret)
	putWithACL(t, c, "pub.txt", types.ObjectCannedACLPublicRead, "x")

	for _, target := range []string{
		"/test-bucket",             // ListObjects
		"/",                        // ListBuckets
		"/test-bucket/pub.txt?acl", // GetObjectAcl
		"/test-bucket/pub.txt?tagging",
	} {
		if rec := anonGet(s, "GET", target); rec.Code != http.StatusForbidden {
			t.Errorf("anon GET %s: status %d, want 403", target, rec.Code)
		}
	}
}

// TestPublicReadFailsClosed: a cache wipe drops the ACL, so the object reverts
// to private rather than staying exposed.
func TestPublicReadFailsClosed(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	c := authedSDKClient(t, s, "us-east-1", testSecret)
	putWithACL(t, c, "pub.txt", types.ObjectCannedACLPublicRead, "x")

	s.st.InvalidateBucket("test-bucket") // simulate a cache rebuild

	if rec := anonGet(s, "GET", "/test-bucket/pub.txt"); rec.Code != http.StatusForbidden {
		t.Errorf("anon GET after cache wipe: status %d, want 403 (fail closed)", rec.Code)
	}
}

func TestUnsupportedCannedACLRejected(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	c := authedSDKClient(t, s, "us-east-1", testSecret)
	_, err := c.PutObject(t.Context(), &s3.PutObjectInput{
		Bucket: aws.String("test-bucket"), Key: aws.String("k"),
		Body: strings.NewReader("x"), ACL: types.ObjectCannedACLPublicReadWrite,
	})
	if err == nil || !strings.Contains(err.Error(), "InvalidArgument") {
		t.Fatalf("public-read-write should be rejected with InvalidArgument, got %v", err)
	}
}

func TestGetObjectACL(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	c := authedSDKClient(t, s, "us-east-1", testSecret)
	putWithACL(t, c, "pub.txt", types.ObjectCannedACLPublicRead, "x")
	putWithACL(t, c, "priv.txt", types.ObjectCannedACLPrivate, "x")

	pub, err := c.GetObjectAcl(t.Context(), &s3.GetObjectAclInput{
		Bucket: aws.String("test-bucket"), Key: aws.String("pub.txt")})
	if err != nil {
		t.Fatal(err)
	}
	if !hasAllUsersRead(pub.Grants) {
		t.Errorf("public object ACL missing AllUsers READ grant: %+v", pub.Grants)
	}

	priv, err := c.GetObjectAcl(t.Context(), &s3.GetObjectAclInput{
		Bucket: aws.String("test-bucket"), Key: aws.String("priv.txt")})
	if err != nil {
		t.Fatal(err)
	}
	if hasAllUsersRead(priv.Grants) {
		t.Errorf("private object ACL exposes an AllUsers grant: %+v", priv.Grants)
	}
}

func hasAllUsersRead(grants []types.Grant) bool {
	for _, g := range grants {
		if g.Permission == types.PermissionRead && g.Grantee != nil &&
			g.Grantee.URI != nil && *g.Grantee.URI == allUsersURI {
			return true
		}
	}
	return false
}

// TestCopyDoesNotInheritACL: a copy is private unless its own x-amz-acl asks
// otherwise, even when the source is public.
func TestCopyDoesNotInheritACL(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	c := authedSDKClient(t, s, "us-east-1", testSecret)
	putWithACL(t, c, "src.txt", types.ObjectCannedACLPublicRead, "data")

	copyObj := func(dst string, acl types.ObjectCannedACL) {
		t.Helper()
		if _, err := c.CopyObject(t.Context(), &s3.CopyObjectInput{
			Bucket: aws.String("test-bucket"), Key: aws.String(dst),
			CopySource: aws.String("test-bucket/src.txt"), ACL: acl,
		}); err != nil {
			t.Fatalf("CopyObject %s: %v", dst, err)
		}
	}
	copyObj("inherit.txt", "") // no ACL on the copy
	copyObj("explicit.txt", types.ObjectCannedACLPublicRead)

	if rec := anonGet(s, "GET", "/test-bucket/inherit.txt"); rec.Code != http.StatusForbidden {
		t.Errorf("copy without ACL should be private: status %d, want 403", rec.Code)
	}
	if rec := anonGet(s, "GET", "/test-bucket/explicit.txt"); rec.Code != http.StatusOK {
		t.Errorf("copy with public-read should be public: status %d, want 200", rec.Code)
	}
}

// TestPostUploadPublicReadACL: a browser POST upload can mark its object public.
func TestPostUploadPublicReadACL(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	fields := map[string]string{"key": "p.txt", "acl": "public-read"}
	conds := append(keyConds(), map[string]string{"acl": "public-read"})
	if rec := serve(s, signedPost(t, fields, conds, []byte("yo"))); rec.Code != http.StatusNoContent {
		t.Fatalf("POST upload: status %d body %s", rec.Code, rec.Body)
	}
	if rec := anonGet(s, "GET", "/test-bucket/p.txt"); rec.Code != http.StatusOK || rec.Body.String() != "yo" {
		t.Fatalf("anon GET of public POST upload: status %d body %q", rec.Code, rec.Body)
	}
}

// TestSignedReadUnaffected: ordinary signed access to a private object still
// works; the anonymous path is purely additive.
func TestSignedReadUnaffected(t *testing.T) {
	s, _ := authedServer(t, nil, nil)
	c := authedSDKClient(t, s, "us-east-1", testSecret)
	putWithACL(t, c, "priv.txt", types.ObjectCannedACLPrivate, "secret")

	out, err := c.GetObject(t.Context(), &s3.GetObjectInput{
		Bucket: aws.String("test-bucket"), Key: aws.String("priv.txt")})
	if err != nil {
		t.Fatalf("signed GET of private object: %v", err)
	}
	out.Body.Close()
}
