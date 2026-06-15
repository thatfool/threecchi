package main

import (
	"encoding/json"
	"log"
	"regexp"
	"time"
)

// apiKey is a credential with read/write scope patterns. Patterns are
// regular expressions matched against the "bucket/key" resource path;
// enforcement arrives with SigV4 in phase 6b. The secret is stored
// verbatim because SigV4 verification must recompute its HMAC.
type apiKey struct {
	id      string
	secret  string
	read    []string
	write   []string
	created time.Time
}

// allows reports whether the key may perform a read or write on the given
// "bucket/key" resource. Each scope pattern is a regex anchored over the
// whole resource, so "photos/.*" grants the photos bucket but not "x/photos".
func (k apiKey) allows(write bool, resource string) bool {
	pats := k.read
	if write {
		pats = k.write
	}
	for _, p := range pats {
		if re, err := regexp.Compile("^(?:" + p + ")$"); err == nil && re.MatchString(resource) {
			return true
		}
	}
	return false
}

// putAPIKey inserts a new key. The unique id makes it fail on a duplicate
// rather than overwrite, so keyAdd's pre-check is enforced even under a race.
func (st *store) putAPIKey(k apiKey) error {
	read, _ := json.Marshal(k.read)
	write, _ := json.Marshal(k.write)
	_, err := st.state.Exec(`
		INSERT INTO api_keys (access_key_id, secret_key, read_patterns, write_patterns, created)
		VALUES (?, ?, ?, ?, ?)`,
		k.id, k.secret, string(read), string(write), k.created.UnixNano())
	return err
}

func (st *store) getAPIKey(id string) (apiKey, bool) {
	var k apiKey
	var read, write string
	var created int64
	err := st.state.QueryRow(
		`SELECT access_key_id, secret_key, read_patterns, write_patterns, created FROM api_keys WHERE access_key_id=?`,
		id,
	).Scan(&k.id, &k.secret, &read, &write, &created)
	if err != nil {
		return apiKey{}, false
	}
	json.Unmarshal([]byte(read), &k.read)
	json.Unmarshal([]byte(write), &k.write)
	k.created = time.Unix(0, created)
	return k, true
}

// listAPIKeys omits the secret: it is only needed for verification, never
// for display.
func (st *store) listAPIKeys() []apiKey {
	rows, err := st.state.Query(
		`SELECT access_key_id, read_patterns, write_patterns, created FROM api_keys ORDER BY created`)
	if err != nil {
		log.Printf("store: listAPIKeys: %v", err)
		return nil
	}
	defer rows.Close()
	var out []apiKey
	for rows.Next() {
		var k apiKey
		var read, write string
		var created int64
		if err := rows.Scan(&k.id, &read, &write, &created); err != nil {
			return out
		}
		json.Unmarshal([]byte(read), &k.read)
		json.Unmarshal([]byte(write), &k.write)
		k.created = time.Unix(0, created)
		out = append(out, k)
	}
	return out
}

// deleteAPIKey reports whether a row was actually removed.
func (st *store) deleteAPIKey(id string) (bool, error) {
	res, err := st.state.Exec(`DELETE FROM api_keys WHERE access_key_id=?`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (st *store) getConfig(key string) (string, bool) {
	var v string
	if err := st.state.QueryRow(`SELECT value FROM config WHERE key=?`, key).Scan(&v); err != nil {
		return "", false
	}
	return v, true
}

func (st *store) setConfig(key, value string) error {
	_, err := st.state.Exec(`
		INSERT INTO config (key, value) VALUES (?, ?)
		ON CONFLICT (key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

// region returns the stored region, falling back to the default. It is
// what we report (HeadBucket, GetBucketLocation); SigV4 verification in
// phase 6b uses the client's own credential-scope region instead.
func (st *store) region() string {
	if v, ok := st.getConfig("region"); ok && v != "" {
		return v
	}
	return defaultRegion
}

// hostname returns the stored base hostname for virtual hosted style URLs,
// or "" when unset (path style only).
func (st *store) hostname() string {
	v, _ := st.getConfig("hostname")
	return v
}
