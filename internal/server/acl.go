package server

import (
	"context"
	"encoding/xml"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// Per-object canned ACLs. threecchi models object access as a single bit:
// private (the default) or public-read, which lets an unsigned GET/HEAD fetch
// the object. The other canned ACLs are rejected.

const aclPublicRead = "public-read"

// cannedACL normalizes a canned ACL value to what we store: "" for private (the
// default) or "public-read". Any other value is unsupported.
func cannedACL(v string) (acl string, ok bool) {
	switch v {
	case "", "private":
		return "", true
	case aclPublicRead:
		return aclPublicRead, true
	default:
		return "", false
	}
}

// parseCannedACL reads the x-amz-acl request header, writing an error and
// returning ok=false for an unsupported value.
func (s *server) parseCannedACL(w http.ResponseWriter, r *http.Request) (acl string, ok bool) {
	acl, ok = cannedACL(r.Header.Get("X-Amz-Acl"))
	if !ok {
		s.error(w, r, http.StatusBadRequest, "InvalidArgument",
			"unsupported x-amz-acl; threecchi supports only private and public-read")
	}
	return acl, ok
}

// anonRequestKey marks a request that arrived unsigned and was let through for
// a possible public-read read; the handler must confirm the object is public.
type anonRequestKey struct{}

func markAnonRequest(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), anonRequestKey{}, true))
}

func anonRequest(r *http.Request) bool {
	v, _ := r.Context().Value(anonRequestKey{}).(bool)
	return v
}

// hasObjectSubresource reports whether an object request selects an operation
// other than a plain read. An anonymous (public-read) request may not use these:
// public-read exposes object content only, never tags, ACLs, or uploads.
func hasObjectSubresource(r *http.Request) bool {
	q := r.URL.Query()
	return q.Has("uploads") || q.Get("uploadId") != "" || q.Has("tagging") || q.Has("acl")
}

// objectACL returns a stored object's canned ACL and whether it exists. A cache
// miss reports private, so public-read fails closed on a cache rebuild.
func (s *server) objectACL(bucket, key string) (acl string, exists bool) {
	path := filepath.Join(s.data, bucket, filepath.FromSlash(key))
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return "", false
	}
	if m, ok := s.st.Lookup(bucket, key, fi.Size(), fi.ModTime().UnixNano()); ok {
		return m.ACL, true
	}
	return "", true
}

type aclGrantee struct {
	XMLName     xml.Name `xml:"Grantee"`
	Type        string   `xml:"http://www.w3.org/2001/XMLSchema-instance type,attr"`
	ID          string   `xml:"ID,omitempty"`
	DisplayName string   `xml:"DisplayName,omitempty"`
	URI         string   `xml:"URI,omitempty"`
}

type aclGrant struct {
	Grantee    aclGrantee
	Permission string `xml:"Permission"`
}

type accessControlPolicy struct {
	XMLName xml.Name   `xml:"http://s3.amazonaws.com/doc/2006-03-01/ AccessControlPolicy"`
	Owner   xmlOwner   `xml:"Owner"`
	Grants  []aclGrant `xml:"AccessControlList>Grant"`
}

// allUsersURI is S3's group URI for anonymous access, the grantee of a
// public-read READ grant.
const allUsersURI = "http://acs.amazonaws.com/groups/global/AllUsers"

// getObjectACL serves GetObjectAcl: the owner's FULL_CONTROL grant, plus an
// AllUsers READ grant when the object is public-read.
func (s *server) getObjectACL(w http.ResponseWriter, r *http.Request, bucket, key string) {
	if !s.guardQuery(w, r, map[string]bool{"acl": true}) {
		return
	}
	if !s.bucketExists(w, r, bucket) {
		return
	}
	if !safeKey(strings.TrimSuffix(key, "/")) {
		s.error(w, r, http.StatusBadRequest, "InvalidArgument", "threecchi does not support this object key")
		return
	}
	acl, exists := s.objectACL(bucket, key)
	if !exists {
		s.error(w, r, http.StatusNotFound, "NoSuchKey", "the specified key does not exist")
		return
	}
	policy := accessControlPolicy{
		Owner: fakeOwner,
		Grants: []aclGrant{{
			Grantee:    aclGrantee{Type: "CanonicalUser", ID: fakeOwner.ID, DisplayName: fakeOwner.DisplayName},
			Permission: "FULL_CONTROL",
		}},
	}
	if acl == aclPublicRead {
		policy.Grants = append(policy.Grants, aclGrant{
			Grantee:    aclGrantee{Type: "Group", URI: allUsersURI},
			Permission: "READ",
		})
	}
	s.xml(w, policy)
}
