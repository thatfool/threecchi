package server

import (
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// S3 object tagging limits.
const (
	maxObjectTags = 10
	maxTagKeyLen  = 128
	maxTagValLen  = 256
)

// tag is one entry of a TagSet.
type tag struct {
	Key   string `xml:"Key"`
	Value string `xml:"Value"`
}

// tagging is the body of Get/PutObjectTagging.
type tagging struct {
	XMLName xml.Name `xml:"http://s3.amazonaws.com/doc/2006-03-01/ Tagging"`
	TagSet  struct {
		Tags []tag `xml:"Tag"`
	} `xml:"TagSet"`
}

// validTagText reports whether s is within len and uses S3's allowed tag
// charset: letters, digits, space, and + - = . _ : / @.
func validTagText(s string, max int) bool {
	if len(s) > max {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case strings.ContainsRune(" +-=._:/@", c):
		default:
			return false
		}
	}
	return true
}

// validateTags checks count, per-tag limits, charset, and key uniqueness,
// returning an S3 error code and message on failure.
func validateTags(tags []tag) (code, msg string) {
	if len(tags) > maxObjectTags {
		return "BadRequest", "an object cannot have more than 10 tags"
	}
	seen := make(map[string]bool, len(tags))
	for _, t := range tags {
		if t.Key == "" || !validTagText(t.Key, maxTagKeyLen) {
			return "InvalidTag", "the tag key is invalid"
		}
		if !validTagText(t.Value, maxTagValLen) {
			return "InvalidTag", "the tag value is invalid"
		}
		if seen[t.Key] {
			return "InvalidTag", "duplicate tag keys are not allowed"
		}
		seen[t.Key] = true
	}
	return "", ""
}

// encodeTags serializes a validated TagSet to the JSON map stored on the
// object row. An empty set encodes to "" so it occupies no space.
func encodeTags(tags []tag) string {
	if len(tags) == 0 {
		return ""
	}
	m := make(map[string]string, len(tags))
	for _, t := range tags {
		m[t.Key] = t.Value
	}
	b, err := json.Marshal(m)
	if err != nil {
		return ""
	}
	return string(b)
}

// decodeTags turns the stored JSON map back into a TagSet sorted by key for
// deterministic responses.
func decodeTags(encoded string) []tag {
	if encoded == "" {
		return nil
	}
	var m map[string]string
	if json.Unmarshal([]byte(encoded), &m) != nil {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	tags := make([]tag, 0, len(m))
	for _, k := range keys {
		tags = append(tags, tag{Key: k, Value: m[k]})
	}
	return tags
}

// parseTaggingHeader decodes an x-amz-tagging header ("k1=v1&k2=v2",
// URL-encoded) into the stored JSON map, validating it. ok is false when the
// response has already been written.
func (s *server) parseTaggingHeader(w http.ResponseWriter, r *http.Request) (encoded string, ok bool) {
	raw := r.Header.Get("X-Amz-Tagging")
	if raw == "" {
		return "", true
	}
	q, err := url.ParseQuery(raw)
	if err != nil {
		s.error(w, r, http.StatusBadRequest, "InvalidArgument", "the tag header is malformed")
		return "", false
	}
	var tags []tag
	for k, vals := range q {
		// ParseQuery collapses repeats; a repeated key is a duplicate
		if len(vals) > 1 {
			s.error(w, r, http.StatusBadRequest, "InvalidTag", "duplicate tag keys are not allowed")
			return "", false
		}
		tags = append(tags, tag{Key: k, Value: vals[0]})
	}
	if code, msg := validateTags(tags); code != "" {
		s.error(w, r, http.StatusBadRequest, code, msg)
		return "", false
	}
	return encodeTags(tags), true
}

// statObject resolves an existing regular object, writing NoSuchKey/NoSuchBucket
// on failure. Returned fi keys the cache row's size/mtime.
func (s *server) statObject(w http.ResponseWriter, r *http.Request, bucket, key string) (path string, fi os.FileInfo, ok bool) {
	if !s.bucketExists(w, r, bucket) {
		return "", nil, false
	}
	path = filepath.Join(s.data, bucket, filepath.FromSlash(strings.TrimSuffix(key, "/")))
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() {
		s.error(w, r, http.StatusNotFound, "NoSuchKey", "the specified key does not exist")
		return "", nil, false
	}
	return path, fi, true
}

// getObjectTagging returns the stored tag set for an existing object.
func (s *server) getObjectTagging(w http.ResponseWriter, r *http.Request, bucket, key string) {
	if !s.guardQuery(w, r, map[string]bool{"tagging": true}) {
		return
	}
	_, fi, ok := s.statObject(w, r, bucket, key)
	if !ok {
		return
	}
	meta, _ := s.st.Lookup(bucket, key, fi.Size(), fi.ModTime().UnixNano())
	var body tagging
	body.TagSet.Tags = decodeTags(meta.Tags)
	s.xml(w, body)
}

// putObjectTagging replaces an object's tag set from the Tagging XML body.
func (s *server) putObjectTagging(w http.ResponseWriter, r *http.Request, bucket, key string) {
	if !s.guardQuery(w, r, map[string]bool{"tagging": true}) {
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		s.error(w, r, http.StatusBadRequest, "IncompleteBody", "did not receive the full request body")
		return
	}
	var doc tagging
	if xml.Unmarshal(body, &doc) != nil {
		s.error(w, r, http.StatusBadRequest, "MalformedXML", "the Tagging request is not valid")
		return
	}
	if code, msg := validateTags(doc.TagSet.Tags); code != "" {
		s.error(w, r, http.StatusBadRequest, code, msg)
		return
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, fi, ok := s.statObject(w, r, bucket, key)
	if !ok {
		return
	}
	meta, _ := s.st.Lookup(bucket, key, fi.Size(), fi.ModTime().UnixNano())
	meta.Tags = encodeTags(doc.TagSet.Tags)
	s.st.Upsert(bucket, key, fi.Size(), fi.ModTime().UnixNano(), meta)
	w.WriteHeader(http.StatusOK)
}

// deleteObjectTagging clears an object's tag set.
func (s *server) deleteObjectTagging(w http.ResponseWriter, r *http.Request, bucket, key string) {
	if !s.guardQuery(w, r, map[string]bool{"tagging": true}) {
		return
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, fi, ok := s.statObject(w, r, bucket, key)
	if !ok {
		return
	}
	meta, _ := s.st.Lookup(bucket, key, fi.Size(), fi.ModTime().UnixNano())
	meta.Tags = ""
	s.st.Upsert(bucket, key, fi.Size(), fi.ModTime().UnixNano(), meta)
	w.WriteHeader(http.StatusNoContent)
}
