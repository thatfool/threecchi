package server

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
)

// maxUserMetaBytes mirrors S3's 2 KB cap on user-defined metadata (sum of
// header name and value lengths).
const maxUserMetaBytes = 2048

// extractUserMeta collects x-amz-meta-* headers into a JSON object keyed by
// the lowercased metadata name. ok is false when the total exceeds the cap.
func extractUserMeta(r *http.Request) (encoded string, ok bool) {
	m := map[string]string{}
	total := 0
	for h, vals := range r.Header {
		name, found := strings.CutPrefix(strings.ToLower(h), "x-amz-meta-")
		if !found {
			continue
		}
		v := strings.Join(vals, ",")
		m[name] = v
		total += len(name) + len(v)
	}
	if total > maxUserMetaBytes {
		return "", false
	}
	if len(m) == 0 {
		return "", true
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "", true
	}
	return string(b), true
}

// writeUserMeta emits x-amz-meta-* headers from the stored JSON encoding.
func writeUserMeta(w http.ResponseWriter, encoded string) {
	if encoded == "" {
		return
	}
	var m map[string]string
	if json.Unmarshal([]byte(encoded), &m) != nil {
		return
	}
	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}
	sort.Strings(names) // deterministic header order
	for _, k := range names {
		// assign the map key directly rather than via Set: Set would
		// canonicalize it to "X-Amz-Meta-Color", but S3 returns user-metadata
		// keys lowercased and case-sensitive clients (botocore, aws-sdk-java)
		// rely on that. k is already lowercased by extractUserMeta.
		w.Header()["x-amz-meta-"+k] = []string{m[k]}
	}
}
