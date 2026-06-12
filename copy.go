package main

import (
	"encoding/xml"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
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

	switch r.Header.Get("X-Amz-Metadata-Directive") {
	case "", "COPY", "REPLACE": // no stored metadata yet, both are no-ops (phase 4d)
	default:
		s.error(w, r, http.StatusBadRequest, "InvalidArgument", "invalid x-amz-metadata-directive")
		return
	}
	for h := range r.Header {
		if strings.HasPrefix(strings.ToLower(h), "x-amz-meta-") {
			s.error(w, r, http.StatusNotImplemented, "NotImplemented", "user metadata is not implemented yet")
			return
		}
	}

	ifNoneMatch := r.Header.Get("If-None-Match")
	ifMatch := r.Header.Get("If-Match")
	if (ifNoneMatch != "" && ifNoneMatch != "*") || (ifMatch != "" && ifMatch != "*") {
		s.error(w, r, http.StatusNotImplemented, "NotImplemented", "ETag-based conditionals are not implemented yet")
		return
	}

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

	if !s.checkCopySourceConditions(w, r, srcFi.ModTime()) {
		return
	}

	if srcBucket == bucket && srcKey == key && r.Header.Get("X-Amz-Metadata-Directive") != "REPLACE" {
		s.error(w, r, http.StatusBadRequest, "InvalidRequest",
			"copying an object to itself requires x-amz-metadata-directive: REPLACE")
		return
	}

	src, err := os.Open(srcPath)
	if err != nil {
		s.error(w, r, http.StatusInternalServerError, "InternalError", "could not read source object")
		return
	}
	defer src.Close()

	tmp, etag, ok := s.spoolTemp(w, r, src, "InternalError")
	if !ok {
		return
	}
	defer os.Remove(tmp)

	if !s.commitObject(w, r, bucket, key, tmp, ifNoneMatch, ifMatch, etag) {
		return
	}
	mod := time.Now()
	if fi, err := os.Stat(filepath.Join(s.data, bucket, filepath.FromSlash(key))); err == nil {
		mod = fi.ModTime()
	}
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
// against the source object. ETag-valued ones fail loudly until phase 4.
func (s *server) checkCopySourceConditions(w http.ResponseWriter, r *http.Request, mod time.Time) bool {
	mod = mod.Truncate(time.Second)

	if v := r.Header.Get("X-Amz-Copy-Source-If-Match"); v != "" && v != "*" {
		s.error(w, r, http.StatusNotImplemented, "NotImplemented", "ETag-based copy-source conditionals are not implemented yet")
		return false
	}
	if v := r.Header.Get("X-Amz-Copy-Source-If-None-Match"); v != "" {
		if v != "*" {
			s.error(w, r, http.StatusNotImplemented, "NotImplemented", "ETag-based copy-source conditionals are not implemented yet")
			return false
		}
		// the source exists by definition, so * never matches nothing
		s.error(w, r, http.StatusPreconditionFailed, "PreconditionFailed", "copy-source precondition failed")
		return false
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
