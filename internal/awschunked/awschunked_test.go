package awschunked

import (
	"io"
	"strings"
	"testing"
)

func TestChunkedReader(t *testing.T) {
	for _, tc := range []struct {
		name, enc, want, trailer string
	}{
		{"two chunks with trailer",
			"5\r\nhello\r\n6\r\n world\r\n0\r\nx-amz-checksum-crc32:hQYrAg==\r\n\r\n",
			"hello world", "hQYrAg=="},
		{"no trailer",
			"3\r\nabc\r\n0\r\n\r\n", "abc", ""},
		{"chunk-signature extension ignored",
			"3;chunk-signature=deadbeef\r\nabc\r\n0\r\n\r\n", "abc", ""},
		{"empty payload",
			"0\r\n\r\n", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cr := NewChunkedReader(strings.NewReader(tc.enc))
			got, err := io.ReadAll(cr)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if string(got) != tc.want {
				t.Errorf("decoded %q, want %q", got, tc.want)
			}
			if tr := cr.Trailers().Get("X-Amz-Checksum-Crc32"); tr != tc.trailer {
				t.Errorf("trailer = %q, want %q", tr, tc.trailer)
			}
		})
	}
}

func TestChunkedReaderTruncated(t *testing.T) {
	// declares 10 bytes but supplies 3
	cr := NewChunkedReader(strings.NewReader("a\r\nabc"))
	if _, err := io.ReadAll(cr); err != io.ErrUnexpectedEOF {
		t.Errorf("err = %v, want ErrUnexpectedEOF", err)
	}
}
