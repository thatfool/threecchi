package store

import (
	"encoding/json"
	"log"
	"regexp"
	"time"
)

// APIKey is a credential with read/write scope patterns. Patterns are
// regular expressions matched against the "bucket/key" resource path.
// The secret is stored verbatim because SigV4 verification must recompute
// its HMAC.
type APIKey struct {
	ID      string
	Secret  string
	Read    []string
	Write   []string
	Created time.Time
}

// Allows reports whether the key may perform a read or write on the given
// "bucket/key" resource. Each scope pattern is a regex anchored over the
// whole resource, so "photos/.*" grants the photos bucket but not "x/photos".
func (k APIKey) Allows(write bool, resource string) bool {
	pats := k.Read
	if write {
		pats = k.Write
	}
	for _, p := range pats {
		if re, err := regexp.Compile("^(?:" + p + ")$"); err == nil && re.MatchString(resource) {
			return true
		}
	}
	return false
}

// PutAPIKey inserts a new key. The unique id makes it fail on a duplicate
// rather than overwrite, so keyAdd's pre-check is enforced even under a race.
func (st *Store) PutAPIKey(k APIKey) error {
	read, _ := json.Marshal(k.Read)
	write, _ := json.Marshal(k.Write)
	_, err := st.state.Exec(`
		INSERT INTO api_keys (access_key_id, secret_key, read_patterns, write_patterns, created)
		VALUES (?, ?, ?, ?, ?)`,
		k.ID, k.Secret, string(read), string(write), k.Created.UnixNano())
	return err
}

func (st *Store) GetAPIKey(id string) (APIKey, bool) {
	var k APIKey
	var read, write string
	var created int64
	err := st.state.QueryRow(
		`SELECT access_key_id, secret_key, read_patterns, write_patterns, created FROM api_keys WHERE access_key_id=?`,
		id,
	).Scan(&k.ID, &k.Secret, &read, &write, &created)
	if err != nil {
		return APIKey{}, false
	}
	json.Unmarshal([]byte(read), &k.Read)
	json.Unmarshal([]byte(write), &k.Write)
	k.Created = time.Unix(0, created)
	return k, true
}

// ListAPIKeys omits the secret: it is only needed for verification, never
// for display.
func (st *Store) ListAPIKeys() []APIKey {
	rows, err := st.state.Query(
		`SELECT access_key_id, read_patterns, write_patterns, created FROM api_keys ORDER BY created`)
	if err != nil {
		log.Printf("store: ListAPIKeys: %v", err)
		return nil
	}
	defer rows.Close()
	var out []APIKey
	for rows.Next() {
		var k APIKey
		var read, write string
		var created int64
		if err := rows.Scan(&k.ID, &read, &write, &created); err != nil {
			return out
		}
		json.Unmarshal([]byte(read), &k.Read)
		json.Unmarshal([]byte(write), &k.Write)
		k.Created = time.Unix(0, created)
		out = append(out, k)
	}
	return out
}

// DeleteAPIKey reports whether a row was actually removed.
func (st *Store) DeleteAPIKey(id string) (bool, error) {
	res, err := st.state.Exec(`DELETE FROM api_keys WHERE access_key_id=?`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (st *Store) GetConfig(key string) (string, bool) {
	var v string
	if err := st.state.QueryRow(`SELECT value FROM config WHERE key=?`, key).Scan(&v); err != nil {
		return "", false
	}
	return v, true
}

func (st *Store) SetConfig(key, value string) error {
	_, err := st.state.Exec(`
		INSERT INTO config (key, value) VALUES (?, ?)
		ON CONFLICT (key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

// Region returns the stored region, falling back to the default. It is
// what we report (HeadBucket, GetBucketLocation); SigV4 verification uses
// the client's own credential-scope region instead.
func (st *Store) Region() string {
	if v, ok := st.GetConfig("region"); ok && v != "" {
		return v
	}
	return DefaultRegion
}

// EnforcedRegion returns the explicitly configured region and true, or
// ("", false) when none is set. SigV4 rejects a mismatched client region
// only when this is set; an unset server accepts any region (real S3 always
// enforces, but we leave it open until the operator opts in).
func (st *Store) EnforcedRegion() (string, bool) {
	if v, ok := st.GetConfig("region"); ok && v != "" {
		return v, true
	}
	return "", false
}

// Hostname returns the stored base hostname for virtual hosted style URLs,
// or "" when unset (path style only).
func (st *Store) Hostname() string {
	v, _ := st.GetConfig("hostname")
	return v
}
