package store

import "testing"

// TestClosedStoreDegradesGracefully drives every method's db-error branch by
// closing the store first. Mutators must swallow the error (log, not panic)
// and readers must report absence rather than crash.
func TestClosedStoreDegradesGracefully(t *testing.T) {
	st, _ := newTestStore(t)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	// mutators: must not panic on a dead db
	st.Upsert("b", "k", 1, 1, ObjectMeta{Etag: `"x"`})
	st.Invalidate("b", "k")
	st.InvalidateBucket("b")
	st.PutPart("u", 1, `"e"`, 1)
	st.DeleteUpload("u")

	// readers: must report absence/empty
	if _, ok := st.Lookup("b", "k", 1, 1); ok {
		t.Error("Lookup on closed db reported a hit")
	}
	if _, ok := st.GetAPIKey("x"); ok {
		t.Error("GetAPIKey on closed db reported a hit")
	}
	if _, ok := st.GetConfig("region"); ok {
		t.Error("GetConfig on closed db reported a hit")
	}
	if _, ok := st.UploadInfo("u"); ok {
		t.Error("UploadInfo on closed db reported a hit")
	}
	if got := st.ListAPIKeys(); got != nil {
		t.Errorf("ListAPIKeys on closed db = %v, want nil", got)
	}
	if got := st.ListPartRows("u"); got != nil {
		t.Errorf("ListPartRows on closed db = %v, want nil", got)
	}
	if got := st.PartsMap("u"); len(got) != 0 {
		t.Errorf("PartsMap on closed db = %v, want empty", got)
	}
	if got := st.ListUploadRows("b"); got != nil {
		t.Errorf("ListUploadRows on closed db = %v, want nil", got)
	}
	if _, err := st.DeleteAPIKey("x"); err == nil {
		t.Error("DeleteAPIKey on closed db should return an error")
	}
	if err := st.SetConfig("region", "x"); err == nil {
		t.Error("SetConfig on closed db should return an error")
	}
	if err := st.PutAPIKey(APIKey{ID: "x"}); err == nil {
		t.Error("PutAPIKey on closed db should return an error")
	}
}
