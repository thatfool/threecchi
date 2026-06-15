package server

import (
	"encoding/xml"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// tagging is the body of GetObjectTagging. We store no tags, so the TagSet is
// always empty
type tagging struct {
	XMLName xml.Name `xml:"http://s3.amazonaws.com/doc/2006-03-01/ Tagging"`
	TagSet  struct{} `xml:"TagSet"`
}

// getObjectTagging returns an empty tag set for any existing object.
func (s *server) getObjectTagging(w http.ResponseWriter, r *http.Request, bucket, key string) {
	if !s.guardQuery(w, r, map[string]bool{"tagging": true}) {
		return
	}
	if !s.bucketExists(w, r, bucket) {
		return
	}
	path := filepath.Join(s.data, bucket, filepath.FromSlash(strings.TrimSuffix(key, "/")))
	if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() {
		s.error(w, r, http.StatusNotFound, "NoSuchKey", "the specified key does not exist")
		return
	}
	s.xml(w, tagging{})
}
