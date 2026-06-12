package main

import (
	"encoding/xml"
	"net/http/httptest"
	"testing"
)

func TestEveryRequestGetsS3Error(t *testing.T) {
	h := newHandler()
	for _, method := range []string{"GET", "PUT", "POST", "DELETE", "HEAD"} {
		t.Run(method, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(method, "/some-bucket/some/key", nil))

			if rec.Code != 501 {
				t.Errorf("status = %d, want 501", rec.Code)
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/xml" {
				t.Errorf("Content-Type = %q, want application/xml", ct)
			}
			reqID := rec.Header().Get("X-Amz-Request-Id")
			if reqID == "" {
				t.Error("missing X-Amz-Request-Id header")
			}

			var e apiError
			if err := xml.Unmarshal(rec.Body.Bytes(), &e); err != nil {
				t.Fatalf("response is not valid XML: %v", err)
			}
			if e.Code != "NotImplemented" {
				t.Errorf("Code = %q, want NotImplemented", e.Code)
			}
			if e.Resource != "/some-bucket/some/key" {
				t.Errorf("Resource = %q, want /some-bucket/some/key", e.Resource)
			}
			if e.RequestID != reqID {
				t.Errorf("RequestId %q does not match header %q", e.RequestID, reqID)
			}
		})
	}
}
