package main

import (
	"crypto/rand"
	"encoding/xml"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

type server struct {
	data string
}

func newServer(data string) *server {
	return &server{data: data}
}

type apiError struct {
	XMLName   xml.Name `xml:"Error"`
	Code      string   `xml:"Code"`
	Message   string   `xml:"Message"`
	Resource  string   `xml:"Resource"`
	RequestID string   `xml:"RequestId"`
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Amz-Request-Id", rand.Text())

	bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	switch {
	case bucket == "":
		if r.Method == http.MethodGet {
			s.listBuckets(w, r)
		} else {
			s.notImplemented(w, r)
		}
	case key == "":
		switch r.Method {
		case http.MethodGet:
			s.listObjects(w, r, bucket)
		case http.MethodHead:
			s.headBucket(w, r, bucket)
		default:
			s.notImplemented(w, r)
		}
	default:
		s.object(w, r, bucket, key)
	}
}

func (s *server) object(w http.ResponseWriter, r *http.Request, bucket, key string) {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		s.getObject(w, r, bucket, key)
	default:
		s.notImplemented(w, r)
	}
}

func (s *server) getObject(w http.ResponseWriter, r *http.Request, bucket, key string) {
	if !validBucketName(bucket) {
		s.error(w, r, http.StatusBadRequest, "InvalidBucketName", "the specified bucket is not valid")
		return
	}
	if !s.guardQuery(w, r, nil) {
		return
	}
	if !safeKey(strings.TrimSuffix(key, "/")) {
		s.error(w, r, http.StatusBadRequest, "InvalidArgument", "threecchi does not support this object key")
		return
	}
	if fi, err := os.Stat(filepath.Join(s.data, bucket)); err != nil || !fi.IsDir() {
		s.error(w, r, http.StatusNotFound, "NoSuchBucket", "the specified bucket does not exist")
		return
	}
	if strings.HasSuffix(key, "/") {
		s.error(w, r, http.StatusNotFound, "NoSuchKey", "the specified key does not exist")
		return
	}

	path := filepath.Join(s.data, bucket, filepath.FromSlash(key))
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() {
		s.error(w, r, http.StatusNotFound, "NoSuchKey", "the specified key does not exist")
		return
	}
	f, err := os.Open(path)
	if err != nil {
		s.error(w, r, http.StatusInternalServerError, "InternalError", "could not read object")
		return
	}
	defer f.Close()

	ct := mime.TypeByExtension(filepath.Ext(key))
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	// ServeContent provides Range, If-(Un)Modified-Since, 304/412/416.
	// ETag conditionals activate in phase 4c when the ETag header is set.
	http.ServeContent(w, r, "", fi.ModTime(), f)
}

const bucketRegion = "us-east-1"

func (s *server) headBucket(w http.ResponseWriter, r *http.Request, bucket string) {
	if !validBucketName(bucket) {
		s.error(w, r, http.StatusBadRequest, "InvalidBucketName", "the specified bucket is not valid")
		return
	}
	if !s.guardQuery(w, r, nil) {
		return
	}
	if fi, err := os.Stat(filepath.Join(s.data, bucket)); err != nil || !fi.IsDir() {
		s.error(w, r, http.StatusNotFound, "NoSuchBucket", "the specified bucket does not exist")
		return
	}
	w.Header().Set("X-Amz-Bucket-Region", bucketRegion)
	w.WriteHeader(http.StatusOK)
}

// guardQuery rejects requests carrying query parameters we do not implement,
// so unsupported subresources fail loudly instead of being misinterpreted.
// x-id is a no-op operation marker sent by aws-sdk-go-v2.
func (s *server) guardQuery(w http.ResponseWriter, r *http.Request, allowed map[string]bool) bool {
	for k := range r.URL.Query() {
		if k == "x-id" {
			continue
		}
		if !allowed[k] {
			s.error(w, r, http.StatusNotImplemented, "NotImplemented", "query parameter not implemented: "+k)
			return false
		}
	}
	return true
}

func (s *server) xml(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(xml.Header))
	xml.NewEncoder(w).Encode(v)
}

func (s *server) error(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	w.Write([]byte(xml.Header))
	xml.NewEncoder(w).Encode(apiError{
		Code:      code,
		Message:   message,
		Resource:  r.URL.Path,
		RequestID: w.Header().Get("X-Amz-Request-Id"),
	})
}

func (s *server) notImplemented(w http.ResponseWriter, r *http.Request) {
	s.error(w, r, http.StatusNotImplemented, "NotImplemented", "threecchi does not implement this operation yet")
}

func validBucketName(name string) bool {
	if len(name) < 3 || len(name) > 63 {
		return false
	}
	for i := 0; i < len(name); i++ {
		switch c := name[i]; {
		case 'a' <= c && c <= 'z', '0' <= c && c <= '9':
		case (c == '-' || c == '.') && i != 0 && i != len(name)-1:
		default:
			return false
		}
	}
	return true
}

// safeKey rejects keys that cannot map to a path inside the bucket directory.
func safeKey(key string) bool {
	if strings.IndexByte(key, 0) >= 0 {
		return false
	}
	for seg := range strings.SplitSeq(key, "/") {
		switch seg {
		case "", ".", "..":
			return false
		}
	}
	return true
}
