package server

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
)

func (s *server) createBucket(w http.ResponseWriter, r *http.Request, bucket string) {
	if !s.guardQuery(w, r, nil) {
		return
	}
	// a copy-source here is almost certainly a copy with an empty
	// destination key — fail loudly instead of creating a bucket
	if r.Header.Get("X-Amz-Copy-Source") != "" {
		s.error(w, r, http.StatusBadRequest, "InvalidArgument", "x-amz-copy-source requires a destination key")
		return
	}
	if !validBucketName(bucket) {
		s.error(w, r, http.StatusBadRequest, "InvalidBucketName", "the specified bucket is not valid")
		return
	}
	// a non-empty body must parse as CreateBucketConfiguration, but the
	// LocationConstraint value is ignored: single volume, region is reporting-only
	body, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		s.error(w, r, http.StatusBadRequest, "IncompleteBody", "did not receive the full request body")
		return
	}
	if len(bytes.TrimSpace(body)) > 0 {
		var cfg struct {
			XMLName xml.Name `xml:"CreateBucketConfiguration"`
		}
		if xml.Unmarshal(body, &cfg) != nil {
			s.error(w, r, http.StatusBadRequest, "MalformedXML", "the request body is not a valid CreateBucketConfiguration")
			return
		}
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	path := filepath.Join(s.data, bucket)
	err = os.Mkdir(path, 0o755)
	switch {
	case err == nil:
		w.Header().Set("Location", "/"+bucket)
		w.WriteHeader(http.StatusOK)
	case os.IsExist(err):
		if fi, serr := os.Stat(path); serr == nil && fi.IsDir() {
			s.error(w, r, http.StatusConflict, "BucketAlreadyOwnedByYou", "the bucket already exists")
		} else {
			s.error(w, r, http.StatusConflict, "KeyConflict", "a file with this name exists in the data directory")
		}
	default:
		s.error(w, r, http.StatusInternalServerError, "InternalError", "could not create bucket")
	}
}

func (s *server) deleteBucket(w http.ResponseWriter, r *http.Request, bucket string) {
	if !s.guardQuery(w, r, nil) {
		return
	}
	if !s.bucketExists(w, r, bucket) {
		return
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	err := os.Remove(filepath.Join(s.data, bucket))
	switch {
	case err == nil:
		s.st.InvalidateBucket(bucket)
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, syscall.ENOTEMPTY):
		s.error(w, r, http.StatusConflict, "BucketNotEmpty", "the bucket is not empty")
	case os.IsNotExist(err):
		s.error(w, r, http.StatusNotFound, "NoSuchBucket", "the specified bucket does not exist")
	default:
		s.error(w, r, http.StatusInternalServerError, "InternalError", "could not delete bucket")
	}
}
