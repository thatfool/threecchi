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
