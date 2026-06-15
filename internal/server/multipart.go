package main

import (
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// --- XML shapes ---

type initiateMultipartUploadResult struct {
	XMLName  xml.Name `xml:"http://s3.amazonaws.com/doc/2006-03-01/ InitiateMultipartUploadResult"`
	Bucket   string   `xml:"Bucket"`
	Key      string   `xml:"Key"`
	UploadID string   `xml:"UploadId"`
}

type completeMultipartUpload struct {
	XMLName xml.Name `xml:"CompleteMultipartUpload"`
	Parts   []struct {
		PartNumber int    `xml:"PartNumber"`
		ETag       string `xml:"ETag"`
	} `xml:"Part"`
}

type completeMultipartUploadResult struct {
	XMLName  xml.Name `xml:"http://s3.amazonaws.com/doc/2006-03-01/ CompleteMultipartUploadResult"`
	Location string   `xml:"Location"`
	Bucket   string   `xml:"Bucket"`
	Key      string   `xml:"Key"`
	ETag     string   `xml:"ETag"`
}

type copyPartResult struct {
	XMLName      xml.Name `xml:"http://s3.amazonaws.com/doc/2006-03-01/ CopyPartResult"`
	LastModified string   `xml:"LastModified"`
	ETag         string   `xml:"ETag"`
}

type listPartEntry struct {
	PartNumber   int    `xml:"PartNumber"`
	ETag         string `xml:"ETag"`
	Size         int64  `xml:"Size"`
	LastModified string `xml:"LastModified"`
}

type listPartsResult struct {
	XMLName      xml.Name        `xml:"http://s3.amazonaws.com/doc/2006-03-01/ ListPartsResult"`
	Bucket       string          `xml:"Bucket"`
	Key          string          `xml:"Key"`
	UploadID     string          `xml:"UploadId"`
	StorageClass string          `xml:"StorageClass"`
	IsTruncated  bool            `xml:"IsTruncated"`
	Parts        []listPartEntry `xml:"Part"`
}

type uploadEntry struct {
	Key       string `xml:"Key"`
	UploadID  string `xml:"UploadId"`
	Initiated string `xml:"Initiated"`
}

type listMultipartUploadsResult struct {
	XMLName     xml.Name      `xml:"http://s3.amazonaws.com/doc/2006-03-01/ ListMultipartUploadsResult"`
	Bucket      string        `xml:"Bucket"`
	IsTruncated bool          `xml:"IsTruncated"`
	Uploads     []uploadEntry `xml:"Upload"`
}

// --- store rows ---

type uploadRow struct {
	id          string
	bucket      string
	key         string
	initiated   time.Time
	contentType string
	userMeta    string
	sse         string
}

type partRow struct {
	number int
	etag   string
	size   int64
}

func (s *server) uploadDir(uploadID string) string {
	return filepath.Join(s.data, ".threecchi", "uploads", uploadID)
}

// --- routing helper ---

func (s *server) multipartByID(w http.ResponseWriter, r *http.Request, bucket, key, uploadID string) {
	switch r.Method {
	case http.MethodPut:
		s.uploadPart(w, r, bucket, key, uploadID)
	case http.MethodPost:
		s.completeMultipartUpload(w, r, bucket, key, uploadID)
	case http.MethodDelete:
		s.abortMultipartUpload(w, r, bucket, key, uploadID)
	case http.MethodGet:
		s.listParts(w, r, bucket, key, uploadID)
	default:
		s.notImplemented(w, r)
	}
}

// --- handlers ---

func (s *server) createMultipartUpload(w http.ResponseWriter, r *http.Request, bucket, key string) {
	if !s.guardQuery(w, r, map[string]bool{"uploads": true}) {
		return
	}
	if !s.bucketExists(w, r, bucket) {
		return
	}
	if strings.HasSuffix(key, "/") || !safeKey(key) {
		s.error(w, r, http.StatusBadRequest, "InvalidArgument", "threecchi does not support this object key")
		return
	}
	userMeta, ok := extractUserMeta(r)
	if !ok {
		s.error(w, r, http.StatusBadRequest, "MetadataTooLarge", "user metadata exceeds the size limit")
		return
	}
	sse, ok := s.checkSSE(w, r)
	if !ok {
		return
	}
	id := strings.ToLower(rand.Text())
	if err := s.st.createUpload(id, bucket, key, r.Header.Get("Content-Type"), userMeta, sse); err != nil {
		s.error(w, r, http.StatusInternalServerError, "InternalError", "could not initiate upload")
		return
	}
	echoSSE(w, sse)
	s.xml(w, initiateMultipartUploadResult{Bucket: bucket, Key: key, UploadID: id})
}

func (s *server) uploadPart(w http.ResponseWriter, r *http.Request, bucket, key, uploadID string) {
	if !s.guardQuery(w, r, map[string]bool{"uploadId": true, "partNumber": true}) {
		return
	}
	pn, err := strconv.Atoi(r.URL.Query().Get("partNumber"))
	if err != nil || pn < 1 || pn > 10000 {
		s.error(w, r, http.StatusBadRequest, "InvalidArgument", "partNumber must be between 1 and 10000")
		return
	}
	if r.Header.Get("X-Amz-Copy-Source") != "" {
		s.uploadPartCopy(w, r, bucket, key, uploadID, pn)
		return
	}
	up, ok := s.st.uploadInfo(uploadID)
	if !ok || up.bucket != bucket || up.key != key {
		s.error(w, r, http.StatusNotFound, "NoSuchUpload", "the upload does not exist")
		return
	}

	body, ok := s.payloadReader(w, r)
	if !ok {
		return
	}
	tmp, etag, ok := s.spoolTemp(w, r, body, "IncompleteBody")
	if !ok {
		return
	}
	if err := os.MkdirAll(s.uploadDir(uploadID), 0o755); err != nil {
		os.Remove(tmp)
		s.error(w, r, http.StatusInternalServerError, "InternalError", "could not store part")
		return
	}
	partPath := filepath.Join(s.uploadDir(uploadID), strconv.Itoa(pn))
	if err := os.Rename(tmp, partPath); err != nil {
		os.Remove(tmp)
		s.error(w, r, http.StatusInternalServerError, "InternalError", "could not store part")
		return
	}
	fi, err := os.Stat(partPath)
	if err != nil {
		s.error(w, r, http.StatusInternalServerError, "InternalError", "could not store part")
		return
	}
	s.st.putPart(uploadID, pn, etag, fi.Size())
	w.Header().Set("ETag", etag)
	w.WriteHeader(http.StatusOK)
}

// uploadPartCopy stores a part whose bytes come from an existing object
// (optionally a byte range of it) rather than the request body: the multipart
// counterpart of CopyObject, used by the aws cli for copies above its
// multipart threshold. The part's ETag is the MD5 of the copied bytes, so it
// completes exactly like a normally uploaded part.
func (s *server) uploadPartCopy(w http.ResponseWriter, r *http.Request, bucket, key, uploadID string, pn int) {
	up, ok := s.st.uploadInfo(uploadID)
	if !ok || up.bucket != bucket || up.key != key {
		s.error(w, r, http.StatusNotFound, "NoSuchUpload", "the upload does not exist")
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
	if fi, err := os.Stat(filepath.Join(s.data, srcBucket)); err != nil || !fi.IsDir() {
		s.error(w, r, http.StatusNotFound, "NoSuchBucket", "the source bucket does not exist")
		return
	}
	srcPath := filepath.Join(s.data, srcBucket, filepath.FromSlash(srcKey))

	// Snapshot the source under writeMu so the copy-source conditional and the
	// bytes we copy are the same version, exactly as copyObject does: the open
	// fd is a stable snapshot, so the read itself runs unlocked.
	var src *os.File
	var condWrote, vanished bool
	var err error
	s.writeMu.Lock()
	fi, serr := os.Stat(srcPath)
	switch {
	case serr != nil || !fi.Mode().IsRegular() || strings.HasSuffix(srcKey, "/"):
		vanished = true
	case s.checkCopySourceConditions(w, r, srcBucket, srcKey, fi.ModTime()):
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

	srcFi, err := src.Stat()
	if err != nil {
		s.error(w, r, http.StatusInternalServerError, "InternalError", "could not read source object")
		return
	}
	var reader io.Reader = src
	if rng := r.Header.Get("X-Amz-Copy-Source-Range"); rng != "" {
		off, length, ok := parseCopySourceRange(rng, srcFi.Size())
		if !ok {
			s.error(w, r, http.StatusBadRequest, "InvalidArgument", "invalid x-amz-copy-source-range")
			return
		}
		reader = io.NewSectionReader(src, off, length)
	}

	tmp, etag, ok := s.spoolTemp(w, r, reader, "InternalError")
	if !ok {
		return
	}
	if err := os.MkdirAll(s.uploadDir(uploadID), 0o755); err != nil {
		os.Remove(tmp)
		s.error(w, r, http.StatusInternalServerError, "InternalError", "could not store part")
		return
	}
	partPath := filepath.Join(s.uploadDir(uploadID), strconv.Itoa(pn))
	if err := os.Rename(tmp, partPath); err != nil {
		os.Remove(tmp)
		s.error(w, r, http.StatusInternalServerError, "InternalError", "could not store part")
		return
	}
	fi2, err := os.Stat(partPath)
	if err != nil {
		s.error(w, r, http.StatusInternalServerError, "InternalError", "could not store part")
		return
	}
	s.st.putPart(uploadID, pn, etag, fi2.Size())
	s.xml(w, copyPartResult{
		LastModified: srcFi.ModTime().UTC().Format(s3TimeFormat),
		ETag:         etag,
	})
}

// parseCopySourceRange parses an UploadPartCopy "bytes=first-last" range (both
// bounds required and inclusive, unlike a GET Range) into an offset and length
// validated against the source size.
func parseCopySourceRange(h string, size int64) (offset, length int64, ok bool) {
	spec, found := strings.CutPrefix(h, "bytes=")
	if !found {
		return 0, 0, false
	}
	first, last, found := strings.Cut(spec, "-")
	if !found {
		return 0, 0, false
	}
	fo, err1 := strconv.ParseInt(first, 10, 64)
	lo, err2 := strconv.ParseInt(last, 10, 64)
	if err1 != nil || err2 != nil || fo < 0 || lo < fo || lo >= size {
		return 0, 0, false
	}
	return fo, lo - fo + 1, true
}

func (s *server) completeMultipartUpload(w http.ResponseWriter, r *http.Request, bucket, key, uploadID string) {
	if !s.guardQuery(w, r, map[string]bool{"uploadId": true}) {
		return
	}
	up, ok := s.st.uploadInfo(uploadID)
	if !ok || up.bucket != bucket || up.key != key {
		s.error(w, r, http.StatusNotFound, "NoSuchUpload", "the upload does not exist")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		s.error(w, r, http.StatusBadRequest, "IncompleteBody", "did not receive the full request body")
		return
	}
	var req completeMultipartUpload
	if xml.Unmarshal(body, &req) != nil || len(req.Parts) == 0 {
		s.error(w, r, http.StatusBadRequest, "MalformedXML", "the CompleteMultipartUpload request is not valid")
		return
	}

	stored := s.st.partsMap(uploadID)

	tmp, err := os.CreateTemp(filepath.Join(s.data, ".threecchi", "tmp"), "complete-*")
	if err != nil {
		s.error(w, r, http.StatusInternalServerError, "InternalError", "could not assemble object")
		return
	}
	defer os.Remove(tmp.Name())

	var digests []byte // concatenated raw part MD5s
	prev := 0
	for i, p := range req.Parts {
		if p.PartNumber <= prev {
			tmp.Close()
			s.error(w, r, http.StatusBadRequest, "InvalidPartOrder", "parts must be listed in ascending order")
			return
		}
		prev = p.PartNumber
		sp, ok := stored[p.PartNumber]
		if !ok || trimETag(sp.etag) != trimETag(p.ETag) {
			tmp.Close()
			s.error(w, r, http.StatusBadRequest, "InvalidPart", fmt.Sprintf("part %d is missing or its ETag does not match", p.PartNumber))
			return
		}
		// every part except the last must meet the minimum, like real S3
		if s.minPartSize > 0 && i < len(req.Parts)-1 && sp.size < s.minPartSize {
			tmp.Close()
			s.error(w, r, http.StatusBadRequest, "EntityTooSmall",
				fmt.Sprintf("part %d is smaller than the %d byte minimum", p.PartNumber, s.minPartSize))
			return
		}
		raw, derr := hex.DecodeString(trimETag(sp.etag))
		if derr != nil {
			tmp.Close()
			s.error(w, r, http.StatusInternalServerError, "InternalError", "corrupt part metadata")
			return
		}
		digests = append(digests, raw...)

		pf, oerr := os.Open(filepath.Join(s.uploadDir(uploadID), strconv.Itoa(p.PartNumber)))
		if oerr != nil {
			tmp.Close()
			s.error(w, r, http.StatusInternalServerError, "InternalError", "a part file is missing")
			return
		}
		_, cerr := io.Copy(tmp, pf)
		pf.Close()
		if cerr != nil {
			tmp.Close()
			s.error(w, r, http.StatusInternalServerError, "InternalError", "could not assemble object")
			return
		}
	}
	if err := tmp.Close(); err != nil {
		s.error(w, r, http.StatusInternalServerError, "InternalError", "could not assemble object")
		return
	}

	sum := md5.Sum(digests)
	finalETag := fmt.Sprintf(`"%s-%d"`, hex.EncodeToString(sum[:]), len(req.Parts))
	meta := objectMeta{etag: finalETag, contentType: up.contentType, userMeta: up.userMeta, sse: up.sse}
	// honor conditional writes on completion (e.g. If-None-Match:* locking)
	if !s.commitObject(w, r, bucket, key, tmp.Name(), r.Header.Get("If-None-Match"), r.Header.Get("If-Match"), meta) {
		return
	}
	s.st.deleteUpload(uploadID)
	os.RemoveAll(s.uploadDir(uploadID))

	echoSSE(w, up.sse)
	s.xml(w, completeMultipartUploadResult{
		Location: "/" + bucket + "/" + key,
		Bucket:   bucket,
		Key:      key,
		ETag:     finalETag,
	})
}

func (s *server) abortMultipartUpload(w http.ResponseWriter, r *http.Request, bucket, key, uploadID string) {
	if !s.guardQuery(w, r, map[string]bool{"uploadId": true}) {
		return
	}
	up, ok := s.st.uploadInfo(uploadID)
	if !ok || up.bucket != bucket || up.key != key {
		s.error(w, r, http.StatusNotFound, "NoSuchUpload", "the upload does not exist")
		return
	}
	s.st.deleteUpload(uploadID)
	os.RemoveAll(s.uploadDir(uploadID))
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) listParts(w http.ResponseWriter, r *http.Request, bucket, key, uploadID string) {
	if !s.guardQuery(w, r, map[string]bool{"uploadId": true}) {
		return
	}
	up, ok := s.st.uploadInfo(uploadID)
	if !ok || up.bucket != bucket || up.key != key {
		s.error(w, r, http.StatusNotFound, "NoSuchUpload", "the upload does not exist")
		return
	}
	res := listPartsResult{Bucket: bucket, Key: key, UploadID: uploadID, StorageClass: "STANDARD"}
	for _, p := range s.st.listPartRows(uploadID) {
		mod := time.Now()
		if fi, err := os.Stat(filepath.Join(s.uploadDir(uploadID), strconv.Itoa(p.number))); err == nil {
			mod = fi.ModTime()
		}
		res.Parts = append(res.Parts, listPartEntry{
			PartNumber:   p.number,
			ETag:         p.etag,
			Size:         p.size,
			LastModified: mod.UTC().Format(s3TimeFormat),
		})
	}
	s.xml(w, res)
}

func (s *server) listMultipartUploads(w http.ResponseWriter, r *http.Request, bucket string) {
	if !s.guardQuery(w, r, map[string]bool{"uploads": true}) {
		return
	}
	if !s.bucketExists(w, r, bucket) {
		return
	}
	res := listMultipartUploadsResult{Bucket: bucket}
	for _, u := range s.st.listUploadRows(bucket) {
		res.Uploads = append(res.Uploads, uploadEntry{
			Key:       u.key,
			UploadID:  u.id,
			Initiated: u.initiated.UTC().Format(s3TimeFormat),
		})
	}
	s.xml(w, res)
}

// trimETag strips surrounding quotes for ETag comparison.
func trimETag(e string) string {
	return strings.Trim(strings.TrimSpace(e), `"`)
}
