package main

import (
	"strings"
	"testing"
)

func TestVersionString(t *testing.T) {
	got := versionString()
	if !strings.Contains(got, version) || !strings.Contains(got, codename) {
		t.Errorf("versionString() = %q, want both %q and %q", got, version, codename)
	}
}

func TestServerHeader(t *testing.T) {
	s, _ := testServer(t)
	// present on both success and error responses
	for _, target := range []string{"/test-bucket/hello.txt", "/no-such-bucket/k"} {
		rec := doRequest(t, s, "GET", target)
		if sh := rec.Header().Get("Server"); sh != serverHeader {
			t.Errorf("%s Server header = %q, want %q", target, sh, serverHeader)
		}
	}
	if !strings.HasPrefix(serverHeader, "threecchi/") {
		t.Errorf("serverHeader = %q, want threecchi/ prefix", serverHeader)
	}
}
