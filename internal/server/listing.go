package server

import (
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	s3TimeFormat = "2006-01-02T15:04:05.000Z"
	maxKeysCap   = 1000
)

var fakeOwner = xmlOwner{ID: "threecchi", DisplayName: "threecchi"}

type xmlOwner struct {
	ID          string `xml:"ID"`
	DisplayName string `xml:"DisplayName"`
}

type xmlBucket struct {
	Name         string `xml:"Name"`
	CreationDate string `xml:"CreationDate"`
}

type listAllMyBucketsResult struct {
	XMLName xml.Name    `xml:"http://s3.amazonaws.com/doc/2006-03-01/ ListAllMyBucketsResult"`
	Owner   xmlOwner    `xml:"Owner"`
	Buckets []xmlBucket `xml:"Buckets>Bucket"`
}

type xmlObject struct {
	Key          string    `xml:"Key"`
	LastModified string    `xml:"LastModified"`
	ETag         string    `xml:"ETag,omitempty"`
	Size         int64     `xml:"Size"`
	StorageClass string    `xml:"StorageClass"`
	Owner        *xmlOwner `xml:"Owner,omitempty"`
}

type xmlCommonPrefix struct {
	Prefix string `xml:"Prefix"`
}

type listBucketResult struct {
	XMLName        xml.Name          `xml:"http://s3.amazonaws.com/doc/2006-03-01/ ListBucketResult"`
	Name           string            `xml:"Name"`
	Prefix         string            `xml:"Prefix"`
	Marker         string            `xml:"Marker"`
	NextMarker     string            `xml:"NextMarker,omitempty"`
	MaxKeys        int               `xml:"MaxKeys"`
	Delimiter      string            `xml:"Delimiter,omitempty"`
	EncodingType   string            `xml:"EncodingType,omitempty"`
	IsTruncated    bool              `xml:"IsTruncated"`
	Contents       []xmlObject       `xml:"Contents"`
	CommonPrefixes []xmlCommonPrefix `xml:"CommonPrefixes"`
}

type listBucketResultV2 struct {
	XMLName               xml.Name          `xml:"http://s3.amazonaws.com/doc/2006-03-01/ ListBucketResult"`
	Name                  string            `xml:"Name"`
	Prefix                string            `xml:"Prefix"`
	StartAfter            string            `xml:"StartAfter,omitempty"`
	ContinuationToken     string            `xml:"ContinuationToken,omitempty"`
	NextContinuationToken string            `xml:"NextContinuationToken,omitempty"`
	KeyCount              int               `xml:"KeyCount"`
	MaxKeys               int               `xml:"MaxKeys"`
	Delimiter             string            `xml:"Delimiter,omitempty"`
	EncodingType          string            `xml:"EncodingType,omitempty"`
	IsTruncated           bool              `xml:"IsTruncated"`
	Contents              []xmlObject       `xml:"Contents"`
	CommonPrefixes        []xmlCommonPrefix `xml:"CommonPrefixes"`
}

type objectEntry struct {
	key  string
	size int64
	mod  time.Time
}

type listItem struct {
	sortKey  string
	isPrefix bool
	obj      objectEntry
}

func (s *server) listBuckets(w http.ResponseWriter, r *http.Request) {
	if !s.guardQuery(w, r, nil) {
		return
	}
	entries, err := os.ReadDir(s.data)
	if err != nil {
		s.error(w, r, http.StatusInternalServerError, "InternalError", "could not read data directory")
		return
	}
	res := listAllMyBucketsResult{Owner: fakeOwner}
	for _, e := range entries {
		if !e.IsDir() || !validBucketName(e.Name()) {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		res.Buckets = append(res.Buckets, xmlBucket{
			Name:         e.Name(),
			CreationDate: fi.ModTime().UTC().Format(s3TimeFormat),
		})
	}
	s.xml(w, res)
}

var listQueryParams = map[string]bool{
	"list-type": true, "prefix": true, "delimiter": true, "max-keys": true,
	"marker": true, "continuation-token": true, "start-after": true,
	"encoding-type": true, "fetch-owner": true,
}

func (s *server) listObjects(w http.ResponseWriter, r *http.Request, bucket string) {
	if !s.guardQuery(w, r, listQueryParams) {
		return
	}
	if !s.bucketExists(w, r, bucket) {
		return
	}

	q := r.URL.Query()
	listType := q.Get("list-type")
	if listType != "" && listType != "2" {
		s.error(w, r, http.StatusBadRequest, "InvalidArgument", "invalid list-type")
		return
	}
	v2 := listType == "2"
	// stricter than S3, which silently ignores params of the other version
	if v2 && q.Has("marker") {
		s.error(w, r, http.StatusBadRequest, "InvalidArgument", "marker is not valid with list-type=2")
		return
	}
	if !v2 {
		for _, p := range []string{"continuation-token", "start-after", "fetch-owner"} {
			if q.Has(p) {
				s.error(w, r, http.StatusBadRequest, "InvalidArgument", p+" requires list-type=2")
				return
			}
		}
	}
	prefix := q.Get("prefix")
	delim := q.Get("delimiter")

	encoding := q.Get("encoding-type")
	if encoding != "" && encoding != "url" {
		s.error(w, r, http.StatusBadRequest, "InvalidArgument", "invalid encoding-type")
		return
	}
	maxKeys := maxKeysCap
	if mk := q.Get("max-keys"); mk != "" {
		n, err := strconv.Atoi(mk)
		if err != nil || n < 0 {
			s.error(w, r, http.StatusBadRequest, "InvalidArgument", "invalid max-keys")
			return
		}
		maxKeys = min(n, maxKeysCap)
	}

	// after is the exclusive lower bound in key order.
	var after, token string
	if v2 {
		after = q.Get("start-after")
		if token = q.Get("continuation-token"); token != "" {
			dec, err := base64.URLEncoding.DecodeString(token)
			if err != nil {
				s.error(w, r, http.StatusBadRequest, "InvalidArgument", "invalid continuation-token")
				return
			}
			after = string(dec)
		}
	} else {
		after = q.Get("marker")
	}

	entries, err := walkBucket(filepath.Join(s.data, bucket), prefix)
	if err != nil {
		s.error(w, r, http.StatusInternalServerError, "InternalError", "could not list bucket")
		return
	}

	var items []listItem
	var lastPrefix string
	for _, o := range entries {
		if delim != "" {
			if i := strings.Index(o.key[len(prefix):], delim); i >= 0 {
				p := o.key[:len(prefix)+i+len(delim)]
				if p == lastPrefix {
					continue
				}
				lastPrefix = p
				if p > after {
					items = append(items, listItem{sortKey: p, isPrefix: true})
				}
				continue
			}
		}
		if o.key > after {
			items = append(items, listItem{sortKey: o.key, obj: o})
		}
	}

	truncated := len(items) > maxKeys && maxKeys > 0
	if len(items) > maxKeys {
		items = items[:maxKeys]
	}

	enc := func(v string) string {
		if encoding == "url" {
			return s3URLEncode(v)
		}
		return v
	}
	var contents []xmlObject
	var prefixes []xmlCommonPrefix
	for _, it := range items {
		if it.isPrefix {
			prefixes = append(prefixes, xmlCommonPrefix{Prefix: enc(it.sortKey)})
			continue
		}
		obj := xmlObject{
			Key:          enc(it.obj.key),
			LastModified: it.obj.mod.UTC().Format(s3TimeFormat),
			Size:         it.obj.size,
			StorageClass: "STANDARD",
		}
		// ETags appear in listings only when already cached; listing
		// never triggers hashing
		if strings.HasSuffix(it.obj.key, "/") {
			obj.ETag = emptyMD5
		} else if m, ok := s.st.Lookup(bucket, it.obj.key, it.obj.size, it.obj.mod.UnixNano()); ok && m.Etag != "" {
			obj.ETag = m.Etag
		}
		if !v2 || q.Get("fetch-owner") == "true" {
			obj.Owner = &fakeOwner
		}
		contents = append(contents, obj)
	}

	if v2 {
		res := listBucketResultV2{
			Name:              bucket,
			Prefix:            enc(prefix),
			StartAfter:        enc(q.Get("start-after")),
			ContinuationToken: token,
			KeyCount:          len(items),
			MaxKeys:           maxKeys,
			Delimiter:         enc(delim),
			EncodingType:      encoding,
			IsTruncated:       truncated,
			Contents:          contents,
			CommonPrefixes:    prefixes,
		}
		if truncated {
			res.NextContinuationToken = base64.URLEncoding.EncodeToString([]byte(items[len(items)-1].sortKey))
		}
		s.xml(w, res)
		return
	}
	res := listBucketResult{
		Name:           bucket,
		Prefix:         enc(prefix),
		Marker:         enc(q.Get("marker")),
		MaxKeys:        maxKeys,
		Delimiter:      enc(delim),
		EncodingType:   encoding,
		IsTruncated:    truncated,
		Contents:       contents,
		CommonPrefixes: prefixes,
	}
	if truncated && delim != "" {
		res.NextMarker = enc(items[len(items)-1].sortKey)
	}
	s.xml(w, res)
}

// walkBucket returns regular files under root whose key matches prefix,
// sorted in key order (which differs from filesystem walk order).
func walkBucket(root, prefix string) ([]objectEntry, error) {
	var out []objectEntry
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == root {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		key := filepath.ToSlash(rel)
		if d.IsDir() {
			dirKey := key + "/"
			if !strings.HasPrefix(dirKey, prefix) && !strings.HasPrefix(prefix, dirKey) {
				return fs.SkipDir
			}
			// empty directories are directory markers (3e); non-empty
			// ones are represented by their children
			if strings.HasPrefix(dirKey, prefix) {
				if entries, rerr := os.ReadDir(path); rerr == nil && len(entries) == 0 {
					if fi, ierr := d.Info(); ierr == nil {
						out = append(out, objectEntry{key: dirKey, mod: fi.ModTime()})
					}
				}
			}
			return nil
		}
		if !d.Type().IsRegular() || !strings.HasPrefix(key, prefix) {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil // file vanished mid-walk
		}
		out = append(out, objectEntry{key: key, size: fi.Size(), mod: fi.ModTime()})
		return nil
	})
	slices.SortFunc(out, func(a, b objectEntry) int { return strings.Compare(a.key, b.key) })
	return out, err
}

// s3URLEncode percent-encodes like SigV4 canonical URIs: everything except
// unreserved characters and the path separator.
func s3URLEncode(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case 'A' <= c && c <= 'Z', 'a' <= c && c <= 'z', '0' <= c && c <= '9',
			c == '-', c == '_', c == '.', c == '~', c == '/':
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
