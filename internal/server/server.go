package server

import (
	"crypto/md5"
	"crypto/rand"
	"encoding/xml"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"codeberg.org/snokatt/threecchi/internal/sigv4"
	"codeberg.org/snokatt/threecchi/internal/store"
	"codeberg.org/snokatt/threecchi/internal/version"
)

type server struct {
	data string
	st   *store.Store
	// minPartSize is the minimum size of a non-final multipart part,
	// enforced at CompleteMultipartUpload like real S3. 0 disables it.
	minPartSize int64
	// region is what we report (HeadBucket, GetBucketLocation), loaded
	// from stored config; SigV4 uses the client's scope region instead.
	region string
	// enforcedRegion, when non-empty, makes SigV4 reject a client whose
	// credential-scope region differs (as real S3 does). Empty means the
	// operator never configured a region, so any region is accepted.
	enforcedRegion string
	// hostname enables virtual hosted style routing when set: a request
	// whose Host is <bucket>.<hostname> takes its bucket from the subdomain.
	// Empty means path style only.
	hostname string
	// anonymous disables SigV4 auth and scope enforcement; a development
	// flag that accepts every request unsigned.
	anonymous bool
	// fakeSSE accepts and echoes x-amz-server-side-encryption without ever
	// encrypting (a test-fidelity flag). When false, SSE requests are refused
	// rather than silently stored as plaintext.
	fakeSSE bool
	// writeMu serializes write commits so conditional checks and
	// renames/removes happen atomically.
	writeMu sync.Mutex
}

// DefaultMinPartSize is S3's 5 MiB minimum for non-final multipart parts.
const DefaultMinPartSize = 5 << 20

func newServer(data string, st *store.Store) *server {
	enforced, _ := st.EnforcedRegion()
	return &server{data: data, st: st, minPartSize: DefaultMinPartSize, region: st.Region(), enforcedRegion: enforced, hostname: st.Hostname()}
}

// Options configure a server built by New.
type Options struct {
	MinPartSize int64
	Anonymous   bool
	FakeSSE     bool
}

// New builds the HTTP handler serving data, backed by st. It returns the
// handler (already wrapped to preserve S3's ETag header casing) and the
// region the server reports, for logging.
func New(data string, st *store.Store, opts Options) (http.Handler, string) {
	s := newServer(data, st)
	s.minPartSize = opts.MinPartSize
	s.anonymous = opts.Anonymous
	s.fakeSSE = opts.FakeSSE
	return fixETagCase(s), s.region
}

type apiError struct {
	XMLName   xml.Name `xml:"Error"`
	Code      string   `xml:"Code"`
	Message   string   `xml:"Message"`
	Resource  string   `xml:"Resource"`
	RequestID string   `xml:"RequestId"`
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Server", version.ServerHeader)
	w.Header().Set("X-Amz-Request-Id", rand.Text())

	// CORS runs before auth: a browser preflight is unauthenticated, and
	// the headers must be present on error responses too.
	if s.applyCORS(w, r) {
		return
	}

	r, ok := s.authenticate(w, r)
	if !ok {
		return
	}

	bucket, key := s.resolveBucket(r)
	// public-read exposes plain object GET/HEAD only; any other unsigned
	// request (listing, bucket ops, object subresources) is refused.
	if anonRequest(r) && (key == "" || hasObjectSubresource(r)) {
		s.error(w, r, http.StatusForbidden, "AccessDenied", "anonymous access is not allowed")
		return
	}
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
			s.bucketGet(w, r, bucket)
		case http.MethodHead:
			s.headBucket(w, r, bucket)
		case http.MethodPut:
			s.createBucket(w, r, bucket)
		case http.MethodDelete:
			s.deleteBucket(w, r, bucket)
		case http.MethodPost:
			s.bucketPost(w, r, bucket)
		default:
			s.notImplemented(w, r)
		}
	default:
		s.object(w, r, bucket, key)
	}
}

// corsExposeHeaders lists the response headers a browser script may read.
// ETag is the critical one: multipart and conditional clients depend on it,
// and browsers hide unlisted headers from script.
const corsExposeHeaders = "ETag, Content-Length, Content-Type, " +
	"x-amz-request-id, x-amz-id-2, x-amz-version-id, x-amz-delete-marker"

// applyCORS adds permissive CORS headers when the request carries an Origin,
// reflecting the origin so any browser client is allowed. It answers a
// preflight (OPTIONS) itself, returning true to stop further handling; other
// methods fall through with the headers set. Requests without an Origin (every
// non-browser client) are untouched.
func (s *server) applyCORS(w http.ResponseWriter, r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return false
	}
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", origin)
	h.Add("Vary", "Origin")
	h.Set("Access-Control-Expose-Headers", corsExposeHeaders)
	if r.Method == http.MethodOptions {
		h.Set("Access-Control-Allow-Methods", "GET, HEAD, PUT, POST, DELETE")
		if reqHeaders := r.Header.Get("Access-Control-Request-Headers"); reqHeaders != "" {
			h.Set("Access-Control-Allow-Headers", reqHeaders)
		} else {
			h.Set("Access-Control-Allow-Headers", "*")
		}
		h.Set("Access-Control-Max-Age", "3000")
		w.WriteHeader(http.StatusOK)
		return true
	}
	return false
}

// resolveBucket splits a request into bucket and key. With a hostname
// configured and a Host of <bucket>.<hostname>, the bucket comes from the
// subdomain and the whole path is the key (virtual hosted style); otherwise
// the bucket is the first path segment (path style). Host comparison is
// case-insensitive and the bucket is lowercased to match validBucketName.
func (s *server) resolveBucket(r *http.Request) (bucket, key string) {
	if s.hostname != "" {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if sub, ok := strings.CutSuffix(strings.ToLower(host), "."+strings.ToLower(s.hostname)); ok && sub != "" {
			return sub, strings.TrimPrefix(r.URL.Path, "/")
		}
	}
	bucket, key, _ = strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	return bucket, key
}

func (s *server) object(w http.ResponseWriter, r *http.Request, bucket, key string) {
	q := r.URL.Query()
	// multipart operations are selected by query string
	if q.Has("uploads") && r.Method == http.MethodPost {
		s.createMultipartUpload(w, r, bucket, key)
		return
	}
	if id := q.Get("uploadId"); id != "" {
		s.multipartByID(w, r, bucket, key, id)
		return
	}

	// object ACL (GetObjectAcl); PutObjectAcl is not implemented yet
	if q.Has("acl") {
		if r.Method == http.MethodGet {
			s.getObjectACL(w, r, bucket, key)
		} else {
			s.notImplemented(w, r)
		}
		return
	}

	// object tags
	if q.Has("tagging") {
		switch r.Method {
		case http.MethodGet:
			s.getObjectTagging(w, r, bucket, key)
		case http.MethodPut:
			s.putObjectTagging(w, r, bucket, key)
		case http.MethodDelete:
			s.deleteObjectTagging(w, r, bucket, key)
		default:
			s.notImplemented(w, r)
		}
		return
	}

	switch r.Method {
	case http.MethodGet, http.MethodHead:
		s.getObject(w, r, bucket, key)
	case http.MethodPut:
		if r.Header.Get("X-Amz-Copy-Source") != "" {
			s.copyObject(w, r, bucket, key)
		} else {
			s.putObject(w, r, bucket, key)
		}
	case http.MethodDelete:
		s.deleteObject(w, r, bucket, key)
	default:
		s.notImplemented(w, r)
	}
}

// responseOverrideParams map the S3 response-header override query parameters
// to the response header each one sets. Presigned GETs use them to control how
// the object comes back, e.g. forcing a download filename.
var responseOverrideParams = map[string]string{
	"response-content-type":        "Content-Type",
	"response-content-language":    "Content-Language",
	"response-expires":             "Expires",
	"response-cache-control":       "Cache-Control",
	"response-content-disposition": "Content-Disposition",
	"response-content-encoding":    "Content-Encoding",
}

// getObjectQueryParams is the guardQuery allowlist for GET/HEAD object: only
// the response-header overrides above.
var getObjectQueryParams = func() map[string]bool {
	m := make(map[string]bool, len(responseOverrideParams))
	for k := range responseOverrideParams {
		m[k] = true
	}
	return m
}()

// applyResponseOverrides sets response headers from any response-* query
// parameters, overriding the stored/derived values. Call it after the defaults
// are set and before ServeContent, so the override wins.
func applyResponseOverrides(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	for param, header := range responseOverrideParams {
		if v := q.Get(param); v != "" {
			w.Header().Set(header, v)
		}
	}
}

func (s *server) getObject(w http.ResponseWriter, r *http.Request, bucket, key string) {
	if !s.guardQuery(w, r, getObjectQueryParams) {
		return
	}
	if !s.bucketExists(w, r, bucket) {
		return
	}
	if !safeKey(strings.TrimSuffix(key, "/")) {
		s.error(w, r, http.StatusBadRequest, "InvalidArgument", "threecchi does not support this object key")
		return
	}
	if strings.HasSuffix(key, "/") {
		s.getDirectoryMarker(w, r, bucket, key)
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

	// fresh metadata row, if any, supplies the stored content type and
	// user metadata; a stale/absent row falls back to guessing
	meta, ok := s.st.Lookup(bucket, key, fi.Size(), fi.ModTime().UnixNano())
	if !ok || meta.Etag == "" {
		h := md5.New()
		if _, err := io.Copy(h, f); err == nil {
			if _, err := f.Seek(0, io.SeekStart); err == nil {
				meta.Etag = fmt.Sprintf(`"%x"`, h.Sum(nil))
				s.st.Upsert(bucket, key, fi.Size(), fi.ModTime().UnixNano(), meta)
			}
		}
	}

	// an unsigned request is served only when the object is public-read
	if anonRequest(r) && meta.ACL != aclPublicRead {
		s.error(w, r, http.StatusForbidden, "AccessDenied", "anonymous access is not allowed")
		return
	}

	ct := meta.ContentType
	if ct == "" {
		if ct = mime.TypeByExtension(filepath.Ext(key)); ct == "" {
			ct = "application/octet-stream"
		}
	}
	w.Header().Set("Content-Type", ct)
	writeUserMeta(w, meta.UserMeta)
	if meta.Etag != "" {
		w.Header().Set("ETag", meta.Etag)
	}
	echoSSE(w, meta.SSE)
	applyResponseOverrides(w, r)
	// ServeContent provides Range, If-(Un)Modified-Since, 304/412/416,
	// and with the ETag set also If-Match/If-None-Match/If-Range reads
	http.ServeContent(w, r, "", fi.ModTime(), f)
}

// getDirectoryMarker serves "key/" for any existing directory: an empty
// body with the conventional directory content type.
func (s *server) getDirectoryMarker(w http.ResponseWriter, r *http.Request, bucket, key string) {
	// directory markers carry no ACL, so they are never public-read
	if anonRequest(r) {
		s.error(w, r, http.StatusForbidden, "AccessDenied", "anonymous access is not allowed")
		return
	}
	path := filepath.Join(s.data, bucket, filepath.FromSlash(strings.TrimSuffix(key, "/")))
	fi, err := os.Stat(path)
	if err != nil || !fi.IsDir() {
		s.error(w, r, http.StatusNotFound, "NoSuchKey", "the specified key does not exist")
		return
	}
	w.Header().Set("Content-Type", "application/x-directory")
	w.Header().Set("ETag", emptyMD5)
	applyResponseOverrides(w, r)
	// ServeContent applies the read preconditions (If-Match, If-None-Match,
	// If-(Un)Modified-Since) against the ETag and modtime, and sets
	// Content-Length for the empty body, so they are never silently ignored.
	http.ServeContent(w, r, "", fi.ModTime(), strings.NewReader(""))
}

// emptyMD5 is the ETag of a zero-byte body, used for directory markers.
const emptyMD5 = `"d41d8cd98f00b204e9800998ecf8427e"`

// bucketExists validates the name and checks the directory, writing the
// appropriate error response if either fails.
func (s *server) bucketExists(w http.ResponseWriter, r *http.Request, bucket string) bool {
	if !validBucketName(bucket) {
		s.error(w, r, http.StatusBadRequest, "InvalidBucketName", "the specified bucket is not valid")
		return false
	}
	if fi, err := os.Stat(filepath.Join(s.data, bucket)); err != nil || !fi.IsDir() {
		s.error(w, r, http.StatusNotFound, "NoSuchBucket", "the specified bucket does not exist")
		return false
	}
	return true
}

func (s *server) bucketGet(w http.ResponseWriter, r *http.Request, bucket string) {
	q := r.URL.Query()
	switch {
	case q.Has("uploads"):
		s.listMultipartUploads(w, r, bucket)
	case q.Has("location"):
		s.getBucketLocation(w, r, bucket)
	case q.Has("versioning"):
		s.getBucketVersioning(w, r, bucket)
	default:
		s.listObjects(w, r, bucket)
	}
}

func (s *server) headBucket(w http.ResponseWriter, r *http.Request, bucket string) {
	if !s.guardQuery(w, r, nil) {
		return
	}
	if !s.bucketExists(w, r, bucket) {
		return
	}
	w.Header().Set("X-Amz-Bucket-Region", s.region)
	w.WriteHeader(http.StatusOK)
}

type locationConstraint struct {
	XMLName xml.Name `xml:"http://s3.amazonaws.com/doc/2006-03-01/ LocationConstraint"`
	Value   string   `xml:",chardata"`
}

type versioningConfiguration struct {
	XMLName xml.Name `xml:"http://s3.amazonaws.com/doc/2006-03-01/ VersioningConfiguration"`
}

func (s *server) getBucketLocation(w http.ResponseWriter, r *http.Request, bucket string) {
	if !s.guardQuery(w, r, map[string]bool{"location": true}) {
		return
	}
	if !s.bucketExists(w, r, bucket) {
		return
	}
	// S3 quirk: us-east-1 is reported as an empty LocationConstraint
	var lc locationConstraint
	if s.region != store.DefaultRegion {
		lc.Value = s.region
	}
	s.xml(w, lc)
}

func (s *server) getBucketVersioning(w http.ResponseWriter, r *http.Request, bucket string) {
	if !s.guardQuery(w, r, map[string]bool{"versioning": true}) {
		return
	}
	if !s.bucketExists(w, r, bucket) {
		return
	}
	// no Status element: versioning has never been enabled
	s.xml(w, versioningConfiguration{})
}

// guardQuery rejects requests carrying query parameters we do not implement,
// so unsupported subresources fail loudly instead of being misinterpreted.
// x-id is a no-op operation marker sent by aws-sdk-go-v2; the presigned
// signing params are authentication, already consumed by authenticate.
func (s *server) guardQuery(w http.ResponseWriter, r *http.Request, allowed map[string]bool) bool {
	for k := range r.URL.Query() {
		if k == "x-id" || sigv4.PresignParams[k] {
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

// checkSSE enforces the server-side-encryption policy on a write. The
// x-amz-server-side-encryption header (SSE-S3, SSE-KMS) is honored; SSE-C
// customer-key headers are not recognised and pass through like any other.
// Without -fake-sse any SSE request is refused, so threecchi never silently
// stores as plaintext something a client asked to have encrypted. With it, the
// requested algorithm is returned to be recorded and echoed back — nothing is
// actually encrypted. ok is false when the request was rejected (response
// already written).
func (s *server) checkSSE(w http.ResponseWriter, r *http.Request) (algo string, ok bool) {
	algo = r.Header.Get("X-Amz-Server-Side-Encryption")
	if algo == "" {
		return "", true
	}
	if !s.fakeSSE {
		s.error(w, r, http.StatusNotImplemented, "NotImplemented",
			"server-side encryption is not supported; start threecchi with -fake-sse to accept it without encrypting")
		return "", false
	}
	return algo, true
}

// echoSSE reports a recorded SSE algorithm back to the client (header only;
// nothing is encrypted). The value is empty outside -fake-sse mode, so this is
// a no-op there.
func echoSSE(w http.ResponseWriter, algo string) {
	if algo != "" {
		w.Header().Set("X-Amz-Server-Side-Encryption", algo)
	}
}

// fixETagCase wraps a handler so the ETag response header keeps S3's exact
// "ETag" spelling. Handlers set it with Header().Set, which canonicalizes the
// key to "Etag" (and must, so http.ServeContent can read it back for
// preconditions); etagFixer restores the casing at flush, after ServeContent
// is done with it. Belt and suspenders for the rare case-sensitive client
// (historically the Java SDK choked on "Etag").
func fixETagCase(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(&etagFixer{ResponseWriter: w}, r)
	})
}

type etagFixer struct {
	http.ResponseWriter
	flushed bool
}

func (e *etagFixer) Unwrap() http.ResponseWriter { return e.ResponseWriter }

func (e *etagFixer) fix() {
	if e.flushed {
		return
	}
	e.flushed = true
	h := e.ResponseWriter.Header()
	if v, ok := h["Etag"]; ok {
		delete(h, "Etag")
		h["ETag"] = v
	}
}

func (e *etagFixer) WriteHeader(code int)        { e.fix(); e.ResponseWriter.WriteHeader(code) }
func (e *etagFixer) Write(b []byte) (int, error) { e.fix(); return e.ResponseWriter.Write(b) }

func validBucketName(name string) bool {
	if len(name) < 3 || len(name) > 63 {
		return false
	}
	// Two adjacent periods and IPv4-formatted names both break virtual-hosted
	// addressing (<bucket>.<hostname>), so we reject them like S3.
	if strings.Contains(name, "..") || net.ParseIP(name) != nil {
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
