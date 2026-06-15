package server

import (
	"crypto/md5"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"codeberg.org/snokatt/threecchi/internal/store"
)

// hasETagValue reports whether a precondition header carries an actual ETag
// (as opposed to being absent or the wildcard "*").
func hasETagValue(h string) bool {
	h = strings.TrimSpace(h)
	return h != "" && h != "*"
}

// etagInList reports whether etag matches any entry in an If-Match /
// If-None-Match header value (a comma-separated list, or "*").
func etagInList(header, etag string) bool {
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if part == "*" || part == etag {
			return true
		}
	}
	return false
}

// objectETag resolves the current state of a key for precondition checks.
// The ETag is only hashed when wantETag is true and no fresh row is cached.
func (s *server) objectETag(bucket, key string, wantETag bool) (exists bool, etag string) {
	if strings.HasSuffix(key, "/") {
		path := filepath.Join(s.data, bucket, filepath.FromSlash(strings.TrimSuffix(key, "/")))
		if fi, err := os.Stat(path); err == nil && fi.IsDir() {
			return true, emptyMD5
		}
		return false, ""
	}
	path := filepath.Join(s.data, bucket, filepath.FromSlash(key))
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return false, ""
	}
	if !wantETag {
		return true, ""
	}
	if m, ok := s.st.Lookup(bucket, key, fi.Size(), fi.ModTime().UnixNano()); ok && m.Etag != "" {
		return true, m.Etag
	}
	f, err := os.Open(path)
	if err != nil {
		return true, ""
	}
	defer f.Close()
	h := md5.New()
	if _, err := io.Copy(h, f); err != nil {
		return true, ""
	}
	etag = fmt.Sprintf(`"%x"`, h.Sum(nil))
	s.st.Upsert(bucket, key, fi.Size(), fi.ModTime().UnixNano(), store.ObjectMeta{Etag: etag})
	return true, etag
}

// checkWritePreconditions evaluates If-Match / If-None-Match for a write or
// delete against the key's current state, resolving the ETag lazily. It
// writes the 412 response and returns false when a precondition fails.
//
// Must be called inside writeMu so the check stays atomic with the mutation.
func (s *server) checkWritePreconditions(w http.ResponseWriter, r *http.Request, bucket, key, ifNoneMatch, ifMatch string) bool {
	if ifNoneMatch == "" && ifMatch == "" {
		return true
	}
	wantETag := hasETagValue(ifNoneMatch) || hasETagValue(ifMatch)
	exists, curETag := s.objectETag(bucket, key, wantETag)

	// If-None-Match fails when a listed tag (or "*") matches an existing object
	if ifNoneMatch != "" && exists && etagInList(ifNoneMatch, curETag) {
		s.error(w, r, http.StatusPreconditionFailed, "PreconditionFailed", "the object already exists")
		return false
	}
	// If-Match fails unless a listed tag (or "*") matches an existing object
	if ifMatch != "" && !(exists && etagInList(ifMatch, curETag)) {
		s.error(w, r, http.StatusPreconditionFailed, "PreconditionFailed", "the object precondition failed")
		return false
	}
	return true
}
