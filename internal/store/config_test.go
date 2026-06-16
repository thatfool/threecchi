package store

import (
	"testing"
	"time"
)

func TestStoreAPIKeys(t *testing.T) {
	st, _ := newTestStore(t)

	k := APIKey{
		ID:      "AKID",
		Secret:  "shh",
		Read:    []string{"bucket/.*"},
		Write:   []string{"bucket/private/.*"},
		Created: time.Now(),
	}
	if err := st.PutAPIKey(k); err != nil {
		t.Fatal(err)
	}

	// a second put with the same id is rejected, not silently overwritten
	if err := st.PutAPIKey(APIKey{ID: "AKID", Secret: "other", Created: time.Now()}); err == nil {
		t.Error("duplicate PutAPIKey succeeded, want unique-constraint error")
	}

	got, ok := st.GetAPIKey("AKID")
	if !ok || got.Secret != "shh" || len(got.Read) != 1 || got.Read[0] != "bucket/.*" ||
		len(got.Write) != 1 || got.Write[0] != "bucket/private/.*" {
		t.Fatalf("GetAPIKey = %+v, %v", got, ok)
	}

	if list := st.ListAPIKeys(); len(list) != 1 || list[0].ID != "AKID" {
		t.Fatalf("ListAPIKeys = %+v", list)
	}

	// a key with no scopes round-trips as empty slices, not null
	if err := st.PutAPIKey(APIKey{ID: "BARE", Secret: "x", Created: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if bare, ok := st.GetAPIKey("BARE"); !ok || len(bare.Read) != 0 || len(bare.Write) != 0 {
		t.Errorf("bare key = %+v, %v", bare, ok)
	}

	ok, err := st.DeleteAPIKey("AKID")
	if err != nil || !ok {
		t.Fatalf("DeleteAPIKey = %v, %v", ok, err)
	}
	if _, ok := st.GetAPIKey("AKID"); ok {
		t.Error("key survived delete")
	}
	if ok, _ := st.DeleteAPIKey("nope"); ok {
		t.Error("delete of missing key reported success")
	}
}

// TestRegionAccessors: Region reports a default until set; EnforcedRegion stays
// unset (so any client region is accepted) until an operator configures one.
func TestRegionAccessors(t *testing.T) {
	st, _ := newTestStore(t)

	if got := st.Region(); got != DefaultRegion {
		t.Errorf("Region unset = %q, want default %q", got, DefaultRegion)
	}
	if r, ok := st.EnforcedRegion(); ok {
		t.Errorf("EnforcedRegion unset = (%q, %v), want (\"\", false)", r, ok)
	}

	if err := st.SetConfig("region", "eu-west-1"); err != nil {
		t.Fatal(err)
	}
	if got := st.Region(); got != "eu-west-1" {
		t.Errorf("Region set = %q, want eu-west-1", got)
	}
	if r, ok := st.EnforcedRegion(); !ok || r != "eu-west-1" {
		t.Errorf("EnforcedRegion set = (%q, %v), want (eu-west-1, true)", r, ok)
	}

	// an explicit empty value is treated as unset, not as enforcing ""
	if err := st.SetConfig("region", ""); err != nil {
		t.Fatal(err)
	}
	if got := st.Region(); got != DefaultRegion {
		t.Errorf("Region after empty = %q, want default", got)
	}
	if r, ok := st.EnforcedRegion(); ok {
		t.Errorf("EnforcedRegion after empty = (%q, %v), want unset", r, ok)
	}
}

// TestHostname: empty until configured, then reports the stored value.
func TestHostname(t *testing.T) {
	st, _ := newTestStore(t)

	if got := st.Hostname(); got != "" {
		t.Errorf("Hostname unset = %q, want empty", got)
	}
	if err := st.SetConfig("hostname", "s3.example.com"); err != nil {
		t.Fatal(err)
	}
	if got := st.Hostname(); got != "s3.example.com" {
		t.Errorf("Hostname set = %q, want s3.example.com", got)
	}
}
