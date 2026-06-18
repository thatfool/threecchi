package store

import (
	"reflect"
	"testing"
)

// TestUploadInfoRoundTrip: every column an upload carries survives a write/read.
func TestUploadInfoRoundTrip(t *testing.T) {
	st, _ := newTestStore(t)

	if err := st.CreateUpload("UP1", "test-bucket", "dir/obj", "text/plain",
		`{"x-amz-meta-a":"1"}`, "AES256", `{"env":"prod"}`, "public-read"); err != nil {
		t.Fatal(err)
	}

	u, ok := st.UploadInfo("UP1")
	if !ok {
		t.Fatal("UploadInfo missed a freshly created upload")
	}
	if u.Bucket != "test-bucket" || u.Key != "dir/obj" || u.ContentType != "text/plain" ||
		u.UserMeta != `{"x-amz-meta-a":"1"}` || u.SSE != "AES256" || u.Tags != `{"env":"prod"}` ||
		u.ACL != "public-read" {
		t.Errorf("UploadInfo round-trip = %+v", u)
	}
	if u.Initiated.IsZero() {
		t.Error("Initiated timestamp not recorded")
	}
}

// TestListUploadRows: listing is scoped to one bucket and ordered by key.
func TestListUploadRows(t *testing.T) {
	st, _ := newTestStore(t)

	for _, u := range []struct{ id, bucket, key string }{
		{"B", "test-bucket", "beta"},
		{"A", "test-bucket", "alpha"},
		{"OTHER", "other-bucket", "x"},
	} {
		if err := st.CreateUpload(u.id, u.bucket, u.key, "", "", "", "", ""); err != nil {
			t.Fatal(err)
		}
	}

	got := st.ListUploadRows("test-bucket")
	if len(got) != 2 {
		t.Fatalf("ListUploadRows returned %d rows, want 2 (other bucket leaked?)", len(got))
	}
	if got[0].Key != "alpha" || got[1].Key != "beta" {
		t.Errorf("ListUploadRows order = [%q, %q], want sorted by key", got[0].Key, got[1].Key)
	}

	if rows := st.ListUploadRows("empty-bucket"); rows != nil {
		t.Errorf("ListUploadRows for unknown bucket = %v, want nil", rows)
	}
}

// TestListPartRows: parts come back ordered by number regardless of insert
// order, and PartsMap keys them for lookup.
func TestListPartRows(t *testing.T) {
	st, _ := newTestStore(t)
	if err := st.CreateUpload("UP", "test-bucket", "k", "", "", "", "", ""); err != nil {
		t.Fatal(err)
	}

	st.PutPart("UP", 3, `"e3"`, 30)
	st.PutPart("UP", 1, `"e1"`, 10)
	st.PutPart("UP", 2, `"e2"`, 20)
	// re-uploading a part replaces it rather than duplicating
	st.PutPart("UP", 2, `"e2b"`, 25)

	rows := st.ListPartRows("UP")
	want := []PartRow{
		{Number: 1, ETag: `"e1"`, Size: 10},
		{Number: 2, ETag: `"e2b"`, Size: 25},
		{Number: 3, ETag: `"e3"`, Size: 30},
	}
	if !reflect.DeepEqual(rows, want) {
		t.Errorf("ListPartRows = %+v, want %+v", rows, want)
	}

	m := st.PartsMap("UP")
	if len(m) != 3 || m[2].ETag != `"e2b"` || m[2].Size != 25 {
		t.Errorf("PartsMap = %+v", m)
	}
}

// TestDeleteUpload removes the upload and all its parts.
func TestDeleteUpload(t *testing.T) {
	st, _ := newTestStore(t)
	if err := st.CreateUpload("UP", "test-bucket", "k", "", "", "", "", ""); err != nil {
		t.Fatal(err)
	}
	st.PutPart("UP", 1, `"e1"`, 10)

	st.DeleteUpload("UP")

	if _, ok := st.UploadInfo("UP"); ok {
		t.Error("upload row survived DeleteUpload")
	}
	if rows := st.ListPartRows("UP"); rows != nil {
		t.Errorf("parts survived DeleteUpload: %+v", rows)
	}
}
