package server

import (
	"crypto/md5"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"codeberg.org/snokatt/threecchi/internal/awschunked"
	"codeberg.org/snokatt/threecchi/internal/checksum"
	"codeberg.org/snokatt/threecchi/internal/store"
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

	sse, ok := s.checkSSE(w, r)
	if !ok {
		return
	}
	ifNoneMatch := r.Header.Get("If-None-Match")
	ifMatch := r.Header.Get("If-Match")
	body, ok := s.payloadReader(w, r)
	if !ok {
		return
	}
	userMeta, ok := extractUserMeta(r)
	if !ok {
		s.error(w, r, http.StatusBadRequest, "MetadataTooLarge", "user metadata exceeds the size limit")
		return
	}
	tags, ok := s.parseTaggingHeader(w, r)
	if !ok {
		return
	}
	acl, ok := s.parseCannedACL(w, r)
	if !ok {
		return
	}

	if strings.HasSuffix(key, "/") {
		s.putDirectoryMarker(w, r, bucket, key, body, ifNoneMatch, ifMatch)
		return
	}

	tmp, etag, ok := s.spoolTemp(w, r, body, "IncompleteBody")
	if !ok {
		return
	}
	defer os.Remove(tmp) // no-op after successful rename

	meta := store.ObjectMeta{Etag: etag, ContentType: r.Header.Get("Content-Type"), UserMeta: userMeta, SSE: sse, Tags: tags, ACL: acl}
	if !s.commitObject(w, r, bucket, key, tmp, ifNoneMatch, ifMatch, meta) {
		return
	}
	echoSSE(w, sse)
	w.Header().Set("ETag", etag)
	w.WriteHeader(http.StatusOK)
}

// putDirectoryMarker maps "key/" onto a directory. The body must be empty:
// a filesystem directory cannot hold object content.
func (s *server) putDirectoryMarker(w http.ResponseWriter, r *http.Request, bucket, key string, body io.Reader, ifNoneMatch, ifMatch string) {
	var probe [1]byte
	if n, _ := body.Read(probe[:]); n > 0 {
		s.error(w, r, http.StatusBadRequest, "InvalidArgument", "directory markers must have an empty body")
		return
	}
	path := filepath.Join(s.data, bucket, filepath.FromSlash(strings.TrimSuffix(key, "/")))

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if fi, statErr := os.Stat(path); statErr == nil && !fi.IsDir() {
		s.error(w, r, http.StatusConflict, "KeyConflict", "the key maps to an existing object")
		return
	}
	if !s.checkWritePreconditions(w, r, bucket, key, ifNoneMatch, ifMatch) {
		return
	}
	if err := os.MkdirAll(path, 0o755); err != nil {
		s.error(w, r, http.StatusConflict, "KeyConflict", "a parent of the key is an existing object")
		return
	}
	s.st.Invalidate(bucket, key)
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
	cv := checksum.NewValidator(r)
	writers := []io.Writer{tmp, h}
	if cv != nil && cv.Hash() != nil {
		writers = append(writers, cv.Hash())
	}
	_, err = io.Copy(io.MultiWriter(writers...), src)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp.Name())
		if errors.Is(err, awschunked.ErrChunkSignature) {
			s.error(w, r, http.StatusForbidden, "SignatureDoesNotMatch",
				"the request signature we calculated does not match the signature you provided")
		} else {
			s.error(w, r, http.StatusBadRequest, errCode, "could not read the object payload")
		}
		return "", "", false
	}
	md5sum := h.Sum(nil)
	if cv != nil {
		var trailers http.Header
		if ts, ok := src.(interface{ Trailers() http.Header }); ok {
			trailers = ts.Trailers() // available only after the body is fully read
		}
		if code, msg, vok := cv.Validate(r, trailers, md5sum); !vok {
			os.Remove(tmp.Name())
			s.error(w, r, http.StatusBadRequest, code, msg)
			return "", "", false
		}
	}
	return tmp.Name(), fmt.Sprintf(`"%x"`, md5sum), true
}

// commitObject moves tmp into place, evaluating existence conditionals
// atomically with the rename, and records the metadata row. Writes the
// error response on failure.
func (s *server) commitObject(w http.ResponseWriter, r *http.Request, bucket, key, tmp, ifNoneMatch, ifMatch string, meta store.ObjectMeta) bool {
	dst := filepath.Join(s.data, bucket, filepath.FromSlash(key))

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if fi, statErr := os.Stat(dst); statErr == nil && fi.IsDir() {
		s.error(w, r, http.StatusConflict, "KeyConflict", "the key maps to an existing folder")
		return false
	}
	if !s.checkWritePreconditions(w, r, bucket, key, ifNoneMatch, ifMatch) {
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
		s.st.Upsert(bucket, key, fi.Size(), fi.ModTime().UnixNano(), meta)
	} else {
		s.st.Invalidate(bucket, key)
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
	ifNoneMatch := r.Header.Get("If-None-Match")
	ifMatch := r.Header.Get("If-Match")

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if !s.checkWritePreconditions(w, r, bucket, key, ifNoneMatch, ifMatch) {
		return
	}

	bucketDir := filepath.Join(s.data, bucket)
	path := filepath.Join(bucketDir, filepath.FromSlash(key))
	if strings.HasSuffix(key, "/") {
		// marker delete: remove the directory only when empty; children
		// otherwise keep representing the folder
		if fi, err := os.Stat(path); err == nil && fi.IsDir() && os.Remove(path) == nil {
			pruneEmptyParents(path, bucketDir)
		}
		s.st.Invalidate(bucket, key)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if fi, err := os.Stat(path); err == nil && fi.Mode().IsRegular() {
		if err := os.Remove(path); err != nil {
			s.error(w, r, http.StatusInternalServerError, "InternalError", "could not delete object")
			return
		}
		pruneEmptyParents(path, bucketDir)
		s.st.Invalidate(bucket, key)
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
