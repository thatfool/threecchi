package main

import (
	"crypto/md5"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

func (s *server) putObject(w http.ResponseWriter, r *http.Request, bucket, key string) {
	if !s.guardQuery(w, r, nil) {
		return
	}
	if !s.bucketExists(w, r, bucket) {
		return
	}
	if !safeKey(strings.TrimSuffix(key, "/")) {
		s.error(w, r, http.StatusBadRequest, "InvalidArgument", "threecchi does not support this object key")
		return
	}

	ifNoneMatch := r.Header.Get("If-None-Match")
	ifMatch := r.Header.Get("If-Match")
	if ifNoneMatch != "" && ifNoneMatch != "*" {
		s.error(w, r, http.StatusNotImplemented, "NotImplemented", "If-None-Match supports only *")
		return
	}
	if ifMatch != "" && ifMatch != "*" {
		s.error(w, r, http.StatusNotImplemented, "NotImplemented", "ETag-based If-Match is not implemented yet")
		return
	}
	if strings.Contains(r.Header.Get("Content-Encoding"), "aws-chunked") ||
		strings.HasPrefix(r.Header.Get("X-Amz-Content-Sha256"), "STREAMING-") {
		s.error(w, r, http.StatusNotImplemented, "NotImplemented", "aws-chunked payloads are not implemented yet")
		return
	}
	for h := range r.Header {
		if strings.HasPrefix(strings.ToLower(h), "x-amz-meta-") {
			s.error(w, r, http.StatusNotImplemented, "NotImplemented", "user metadata is not implemented yet")
			return
		}
	}

	if strings.HasSuffix(key, "/") {
		s.putDirectoryMarker(w, r, bucket, key, ifNoneMatch, ifMatch)
		return
	}

	tmp, etag, ok := s.spoolTemp(w, r, r.Body, "IncompleteBody")
	if !ok {
		return
	}
	defer os.Remove(tmp) // no-op after successful rename

	if !s.commitObject(w, r, bucket, key, tmp, ifNoneMatch, ifMatch, etag) {
		return
	}
	w.Header().Set("ETag", etag)
	w.WriteHeader(http.StatusOK)
}

// putDirectoryMarker maps "key/" onto a directory. The body must be empty:
// a filesystem directory cannot hold object content.
func (s *server) putDirectoryMarker(w http.ResponseWriter, r *http.Request, bucket, key, ifNoneMatch, ifMatch string) {
	var probe [1]byte
	if n, _ := r.Body.Read(probe[:]); n > 0 {
		s.error(w, r, http.StatusBadRequest, "InvalidArgument", "directory markers must have an empty body")
		return
	}
	path := filepath.Join(s.data, bucket, filepath.FromSlash(strings.TrimSuffix(key, "/")))

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	fi, statErr := os.Stat(path)
	if statErr == nil && !fi.IsDir() {
		s.error(w, r, http.StatusConflict, "KeyConflict", "the key maps to an existing object")
		return
	}
	exists := statErr == nil
	if ifNoneMatch == "*" && exists {
		s.error(w, r, http.StatusPreconditionFailed, "PreconditionFailed", "the object already exists")
		return
	}
	if ifMatch == "*" && !exists {
		s.error(w, r, http.StatusPreconditionFailed, "PreconditionFailed", "the object does not exist")
		return
	}
	if err := os.MkdirAll(path, 0o755); err != nil {
		s.error(w, r, http.StatusConflict, "KeyConflict", "a parent of the key is an existing object")
		return
	}
	s.st.invalidate(bucket, key)
	w.WriteHeader(http.StatusOK)
}

// spoolTemp streams src to a temp file on the data filesystem so the commit
// can be an atomic rename, hashing the payload on the way through.
// errCode is used for read failures.
func (s *server) spoolTemp(w http.ResponseWriter, r *http.Request, src io.Reader, errCode string) (tmpName, etag string, ok bool) {
	tmpDir := filepath.Join(s.data, ".threecchi", "tmp")
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		s.error(w, r, http.StatusInternalServerError, "InternalError", "could not prepare upload")
		return "", "", false
	}
	tmp, err := os.CreateTemp(tmpDir, "put-*")
	if err != nil {
		s.error(w, r, http.StatusInternalServerError, "InternalError", "could not prepare upload")
		return "", "", false
	}
	h := md5.New()
	_, err = io.Copy(io.MultiWriter(tmp, h), src)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp.Name())
		s.error(w, r, http.StatusBadRequest, errCode, "could not read the object payload")
		return "", "", false
	}
	return tmp.Name(), fmt.Sprintf(`"%x"`, h.Sum(nil)), true
}

// commitObject moves tmp into place, evaluating existence conditionals
// atomically with the rename, and records the metadata row. Writes the
// error response on failure.
func (s *server) commitObject(w http.ResponseWriter, r *http.Request, bucket, key, tmp, ifNoneMatch, ifMatch, etag string) bool {
	dst := filepath.Join(s.data, bucket, filepath.FromSlash(key))

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	fi, statErr := os.Stat(dst)
	exists := statErr == nil && fi.Mode().IsRegular()
	if ifNoneMatch == "*" && exists {
		s.error(w, r, http.StatusPreconditionFailed, "PreconditionFailed", "the object already exists")
		return false
	}
	if ifMatch == "*" && !exists {
		s.error(w, r, http.StatusPreconditionFailed, "PreconditionFailed", "the object does not exist")
		return false
	}
	if statErr == nil && fi.IsDir() {
		s.error(w, r, http.StatusConflict, "KeyConflict", "the key maps to an existing folder")
		return false
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		s.error(w, r, http.StatusConflict, "KeyConflict", "a parent of the key is an existing object")
		return false
	}
	if err := os.Rename(tmp, dst); err != nil {
		if _, serr := os.Stat(filepath.Join(s.data, bucket)); serr != nil {
			s.error(w, r, http.StatusNotFound, "NoSuchBucket", "the specified bucket does not exist")
			return false
		}
		s.error(w, r, http.StatusInternalServerError, "InternalError", "could not store object")
		return false
	}
	if fi, err := os.Stat(dst); err == nil {
		s.st.upsert(bucket, key, fi.Size(), fi.ModTime().UnixNano(), objectMeta{etag: etag})
	} else {
		s.st.invalidate(bucket, key)
	}
	return true
}

func (s *server) deleteObject(w http.ResponseWriter, r *http.Request, bucket, key string) {
	if !s.guardQuery(w, r, nil) {
		return
	}
	if !s.bucketExists(w, r, bucket) {
		return
	}
	if !safeKey(strings.TrimSuffix(key, "/")) {
		s.error(w, r, http.StatusBadRequest, "InvalidArgument", "threecchi does not support this object key")
		return
	}
	if r.Header.Get("If-Match") != "" || r.Header.Get("If-None-Match") != "" {
		s.error(w, r, http.StatusNotImplemented, "NotImplemented", "conditional delete is not implemented")
		return
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	bucketDir := filepath.Join(s.data, bucket)
	path := filepath.Join(bucketDir, filepath.FromSlash(key))
	if strings.HasSuffix(key, "/") {
		// marker delete: remove the directory only when empty; children
		// otherwise keep representing the folder
		if fi, err := os.Stat(path); err == nil && fi.IsDir() && os.Remove(path) == nil {
			pruneEmptyParents(path, bucketDir)
		}
		s.st.invalidate(bucket, key)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if fi, err := os.Stat(path); err == nil && fi.Mode().IsRegular() {
		if err := os.Remove(path); err != nil {
			s.error(w, r, http.StatusInternalServerError, "InternalError", "could not delete object")
			return
		}
		pruneEmptyParents(path, bucketDir)
		s.st.invalidate(bucket, key)
	}
	// deleting a missing key is a success, matching S3
	w.WriteHeader(http.StatusNoContent)
}

// pruneEmptyParents removes now-empty folders between path and the bucket
// root; Remove fails on non-empty dirs, which ends the walk.
func pruneEmptyParents(path, bucketDir string) {
	for d := filepath.Dir(path); d != bucketDir; d = filepath.Dir(d) {
		if os.Remove(d) != nil {
			return
		}
	}
}
