package server

import (
	"encoding/xml"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

const maxBatchDelete = 1000

type deleteRequest struct {
	XMLName xml.Name `xml:"Delete"`
	Objects []struct {
		Key       string `xml:"Key"`
		VersionID string `xml:"VersionId"`
	} `xml:"Object"`
	Quiet bool `xml:"Quiet"`
}

type deletedEntry struct {
	XMLName xml.Name `xml:"Deleted"`
	Key     string   `xml:"Key"`
}

type deleteErrorEntry struct {
	XMLName xml.Name `xml:"Error"`
	Key     string   `xml:"Key"`
	Code    string   `xml:"Code"`
	Message string   `xml:"Message"`
}

type deleteResult struct {
	XMLName xml.Name           `xml:"http://s3.amazonaws.com/doc/2006-03-01/ DeleteResult"`
	Deleted []deletedEntry     `xml:"Deleted"`
	Errors  []deleteErrorEntry `xml:"Error"`
}

func (s *server) bucketPost(w http.ResponseWriter, r *http.Request, bucket string) {
	if isBrowserUpload(r) {
		s.postObject(w, r, bucket)
		return
	}
	if !s.guardQuery(w, r, map[string]bool{"delete": true}) {
		return
	}
	if r.URL.Query().Has("delete") {
		s.deleteObjects(w, r, bucket)
		return
	}
	s.notImplemented(w, r)
}

func (s *server) deleteObjects(w http.ResponseWriter, r *http.Request, bucket string) {
	if !s.bucketExists(w, r, bucket) {
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		s.error(w, r, http.StatusBadRequest, "IncompleteBody", "did not receive the full request body")
		return
	}
	var req deleteRequest
	if xml.Unmarshal(body, &req) != nil || len(req.Objects) == 0 || len(req.Objects) > maxBatchDelete {
		s.error(w, r, http.StatusBadRequest, "MalformedXML", "the Delete request is not valid")
		return
	}

	var res deleteResult
	bucketDir := filepath.Join(s.data, bucket)

	s.writeMu.Lock()
	for _, o := range req.Objects {
		switch {
		case o.VersionID != "":
			res.Errors = append(res.Errors, deleteErrorEntry{
				Key: o.Key, Code: "NotImplemented", Message: "versioning is not implemented",
			})
			continue
		case o.Key == "" || !safeKey(strings.TrimSuffix(o.Key, "/")):
			res.Errors = append(res.Errors, deleteErrorEntry{
				Key: o.Key, Code: "InvalidArgument", Message: "threecchi does not support this object key",
			})
			continue
		}
		path := filepath.Join(bucketDir, filepath.FromSlash(o.Key))
		if strings.HasSuffix(o.Key, "/") {
			if fi, err := os.Stat(path); err == nil && fi.IsDir() && os.Remove(path) == nil {
				pruneEmptyParents(path, bucketDir)
			}
			s.st.Invalidate(bucket, o.Key)
			if !req.Quiet {
				res.Deleted = append(res.Deleted, deletedEntry{Key: o.Key})
			}
			continue
		}
		if fi, err := os.Stat(path); err == nil && fi.Mode().IsRegular() {
			if err := os.Remove(path); err != nil {
				res.Errors = append(res.Errors, deleteErrorEntry{
					Key: o.Key, Code: "InternalError", Message: "could not delete object",
				})
				continue
			}
			pruneEmptyParents(path, bucketDir)
			s.st.Invalidate(bucket, o.Key)
		}
		// missing keys still count as deleted, matching S3
		if !req.Quiet {
			res.Deleted = append(res.Deleted, deletedEntry{Key: o.Key})
		}
	}
	s.writeMu.Unlock()

	s.xml(w, res)
}
