package server

import (
	"encoding/xml"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"codeberg.org/snokatt/threecchi/internal/store"
)

type copyObjectResult struct {
	XMLName      xml.Name `xml:"http://s3.amazonaws.com/doc/2006-03-01/ CopyObjectResult"`
	LastModified string   `xml:"LastModified"`
	ETag         string   `xml:"ETag"`
}

func (s *server) copyObject(w http.ResponseWriter, r *http.Request, bucket, key string) {
	if !s.guardQuery(w, r, nil) {
		return
	}
	if !s.bucketExists(w, r, bucket) {
		return
	}
	if strings.HasSuffix(key, "/") {
		s.notImplemented(w, r) // directory markers come in phase 3e
		return
	}
	if !safeKey(key) {
		s.error(w, r, http.StatusBadRequest, "InvalidArgument", "threecchi does not support this object key")
		return
	}

	srcBucket, srcKey, ok := parseCopySource(r.Header.Get("X-Amz-Copy-Source"))
	if !ok {
		s.error(w, r, http.StatusBadRequest, "InvalidArgument", "invalid x-amz-copy-source")
		return
	}
	if strings.Contains(srcKey, "?") {
		s.error(w, r, http.StatusNotImplemented, "NotImplemented", "copy-source versionId is not implemented")
		return
	}
	if !validBucketName(srcBucket) || !safeKey(strings.TrimSuffix(srcKey, "/")) {
		s.error(w, r, http.StatusBadRequest, "InvalidArgument", "invalid x-amz-copy-source")
		return
	}

	directive := r.Header.Get("X-Amz-Metadata-Directive")
	switch directive {
	case "", "COPY", "REPLACE":
	default:
		s.error(w, r, http.StatusBadRequest, "InvalidArgument", "invalid x-amz-metadata-directive")
		return
	}
	reqUserMeta, ok := extractUserMeta(r)
	if !ok {
		s.error(w, r, http.StatusBadRequest, "MetadataTooLarge", "user metadata exceeds the size limit")
		return
	}
	tagDirective := r.Header.Get("X-Amz-Tagging-Directive")
	switch tagDirective {
	case "", "COPY", "REPLACE":
	default:
		s.error(w, r, http.StatusBadRequest, "InvalidArgument", "invalid x-amz-tagging-directive")
		return
	}
	reqTags, ok := s.parseTaggingHeader(w, r)
	if !ok {
		return
	}
	sse, ok := s.checkSSE(w, r)
	if !ok {
		return
	}
	// a copy never inherits the source ACL; it takes x-amz-acl or defaults private
	acl, ok := s.parseCannedACL(w, r)
	if !ok {
		return
	}

	ifNoneMatch := r.Header.Get("If-None-Match")
	ifMatch := r.Header.Get("If-Match")

	if fi, err := os.Stat(filepath.Join(s.data, srcBucket)); err != nil || !fi.IsDir() {
		s.error(w, r, http.StatusNotFound, "NoSuchBucket", "the source bucket does not exist")
		return
	}
	srcPath := filepath.Join(s.data, srcBucket, filepath.FromSlash(srcKey))
	srcFi, err := os.Stat(srcPath)
	if err != nil || !srcFi.Mode().IsRegular() || strings.HasSuffix(srcKey, "/") {
		s.error(w, r, http.StatusNotFound, "NoSuchKey", "the source key does not exist")
		return
	}

	// header-only, no filesystem state, so it can run before the snapshot
	if srcBucket == bucket && srcKey == key && r.Header.Get("X-Amz-Metadata-Directive") != "REPLACE" {
		s.error(w, r, http.StatusBadRequest, "InvalidRequest",
			"copying an object to itself requires x-amz-metadata-directive: REPLACE")
		return
	}

	// Snapshot the source under writeMu so the copy-source conditional and the
	// bytes we copy are the same version: every overwrite renames under this
	// same lock, so none can slip between the check and the open. The open fd
	// is a stable snapshot, so the read itself runs unlocked.
	var src *os.File
	var condWrote, vanished bool
	s.writeMu.Lock()
	fi, serr := os.Stat(srcPath)
	switch {
	case serr != nil || !fi.Mode().IsRegular():
		vanished = true
	case s.checkCopySourceConditions(w, r, srcBucket, srcKey, fi.ModTime()):
		// bytes come from src (the fd); srcFi is the matching size/mtime that the
		// COPY metadata lookup below keys on, re-read here under the lock
		srcFi = fi
		src, err = os.Open(srcPath)
	default:
		condWrote = true
	}
	s.writeMu.Unlock()
	switch {
	case condWrote:
		return // checkCopySourceConditions already wrote the 412
	case vanished:
		s.error(w, r, http.StatusNotFound, "NoSuchKey", "the source key does not exist")
		return
	case err != nil:
		s.error(w, r, http.StatusInternalServerError, "InternalError", "could not read source object")
		return
	}
	defer src.Close()

	tmp, etag, ok := s.spoolTemp(w, r, src, "InternalError")
	if !ok {
		return
	}
	defer os.Remove(tmp)

	meta := store.ObjectMeta{Etag: etag, SSE: sse, ACL: acl}
	srcMeta, srcFresh := s.st.Lookup(srcBucket, srcKey, srcFi.Size(), srcFi.ModTime().UnixNano())
	if directive == "REPLACE" {
		meta.ContentType = r.Header.Get("Content-Type")
		meta.UserMeta = reqUserMeta
	} else if srcFresh {
		// COPY: inherit the source's stored metadata when fresh
		meta.ContentType = srcMeta.ContentType
		meta.UserMeta = srcMeta.UserMeta
	}
	// tags follow their own directive, independent of the metadata directive
	if tagDirective == "REPLACE" {
		meta.Tags = reqTags
	} else if srcFresh {
		meta.Tags = srcMeta.Tags
	}
	if !s.commitObject(w, r, bucket, key, tmp, ifNoneMatch, ifMatch, meta) {
		return
	}
	mod := time.Now()
	if fi, err := os.Stat(filepath.Join(s.data, bucket, filepath.FromSlash(key))); err == nil {
		mod = fi.ModTime()
	}
	echoSSE(w, sse)
	s.xml(w, copyObjectResult{LastModified: mod.UTC().Format(s3TimeFormat), ETag: etag})
}

// parseCopySource decodes "/bucket/key" or "bucket/key" (URL-encoded).
func parseCopySource(src string) (bucket, key string, ok bool) {
	if src == "" {
		return "", "", false
	}
	decoded, err := url.PathUnescape(src)
	if err != nil {
		return "", "", false
	}
	bucket, key, found := strings.Cut(strings.TrimPrefix(decoded, "/"), "/")
	if !found || bucket == "" || key == "" {
		return "", "", false
	}
	return bucket, key, true
}

// checkCopySourceConditions evaluates the x-amz-copy-source-if-* headers
// against the source object. The source is known to exist here.
func (s *server) checkCopySourceConditions(w http.ResponseWriter, r *http.Request, srcBucket, srcKey string, mod time.Time) bool {
	mod = mod.Truncate(time.Second)

	ifMatch := r.Header.Get("X-Amz-Copy-Source-If-Match")
	ifNoneMatch := r.Header.Get("X-Amz-Copy-Source-If-None-Match")
	if ifMatch != "" || ifNoneMatch != "" {
		_, srcETag := s.objectETag(srcBucket, srcKey, hasETagValue(ifMatch) || hasETagValue(ifNoneMatch))
		if ifMatch != "" && !etagInList(ifMatch, srcETag) {
			s.error(w, r, http.StatusPreconditionFailed, "PreconditionFailed", "copy-source precondition failed")
			return false
		}
		if ifNoneMatch != "" && etagInList(ifNoneMatch, srcETag) {
			s.error(w, r, http.StatusPreconditionFailed, "PreconditionFailed", "copy-source precondition failed")
			return false
		}
	}
	if v := r.Header.Get("X-Amz-Copy-Source-If-Modified-Since"); v != "" {
		if t, err := http.ParseTime(v); err == nil && !mod.After(t) {
			s.error(w, r, http.StatusPreconditionFailed, "PreconditionFailed", "copy-source precondition failed")
			return false
		}
	}
	if v := r.Header.Get("X-Amz-Copy-Source-If-Unmodified-Since"); v != "" {
		if t, err := http.ParseTime(v); err == nil && mod.After(t) {
			s.error(w, r, http.StatusPreconditionFailed, "PreconditionFailed", "copy-source precondition failed")
			return false
		}
	}
	return true
}
