package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

// capture runs f with os.Stdout redirected and returns what it wrote.
func capture(t *testing.T, f func()) string {
	t.Helper()
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	defer func() { os.Stdout = orig }()
	f()
	w.Close()
	out, _ := io.ReadAll(r)
	return string(out)
}

func TestStringList(t *testing.T) {
	var s stringList
	if err := s.Set("a"); err != nil {
		t.Fatal(err)
	}
	s.Set("b")
	if got := s.String(); got != "a, b" {
		t.Errorf("String() = %q, want %q", got, "a, b")
	}
}

func TestScopeStr(t *testing.T) {
	if got := scopeStr(nil); got != "(none)" {
		t.Errorf("scopeStr(nil) = %q, want (none)", got)
	}
	if got := scopeStr([]string{"a", "b"}); got != "a, b" {
		t.Errorf("scopeStr = %q, want %q", got, "a, b")
	}
}

func TestKnownConfigKey(t *testing.T) {
	if !knownConfigKey("region") || !knownConfigKey("hostname") {
		t.Error("region/hostname should be known config keys")
	}
	if knownConfigKey("nope") {
		t.Error("unknown key reported as known")
	}
}

// TestKeyCommands drives add -> list -> rm through the command dispatcher and
// asserts the round trip, including that scopes survive.
func TestKeyCommands(t *testing.T) {
	dir := t.TempDir()

	out := capture(t, func() {
		keyCmd([]string{"add", "-data", dir, "-id", "AKID", "-secret", "shh", "-read", "photos/.*", "-write", "photos/private/.*"})
	})
	if !strings.Contains(out, "AKID") || !strings.Contains(out, "shh") {
		t.Fatalf("key add output = %q", out)
	}

	out = capture(t, func() { keyCmd([]string{"list", "-data", dir}) })
	if !strings.Contains(out, "AKID") || !strings.Contains(out, "photos/.*") || !strings.Contains(out, "photos/private/.*") {
		t.Fatalf("key list output = %q", out)
	}

	out = capture(t, func() { keyCmd([]string{"rm", "-data", dir, "AKID"}) })
	if !strings.Contains(out, "removed AKID") {
		t.Fatalf("key rm output = %q", out)
	}

	out = capture(t, func() { keyCmd([]string{"list", "-data", dir}) })
	if !strings.Contains(out, "no api keys") {
		t.Fatalf("key list after rm = %q", out)
	}
}

// TestKeyAddGeneratesCredentials: omitting -id/-secret mints them, and a
// scopeless key lists with "(none)".
func TestKeyAddGeneratesCredentials(t *testing.T) {
	dir := t.TempDir()
	out := capture(t, func() { keyAdd([]string{"-data", dir}) })
	if !strings.Contains(out, "access key id:") || !strings.Contains(out, "secret key:") {
		t.Fatalf("key add output = %q", out)
	}
	out = capture(t, func() { keyList([]string{"-data", dir}) })
	if !strings.Contains(out, "(none)") {
		t.Fatalf("scopeless key list = %q", out)
	}
}

func TestConfigCommands(t *testing.T) {
	dir := t.TempDir()

	// default region before any set
	out := capture(t, func() { configCmd([]string{"get", "-data", dir, "region"}) })
	if strings.TrimSpace(out) != "us-east-1" {
		t.Errorf("default region get = %q", out)
	}

	// unset non-region key reports (unset)
	out = capture(t, func() { configGet([]string{"-data", dir, "hostname"}) })
	if strings.TrimSpace(out) != "(unset)" {
		t.Errorf("unset hostname get = %q, want (unset)", out)
	}

	out = capture(t, func() { configCmd([]string{"set", "-data", dir, "hostname", "s3.example.com"}) })
	if !strings.Contains(out, "hostname = s3.example.com") {
		t.Fatalf("config set output = %q", out)
	}

	out = capture(t, func() { configCmd([]string{"get", "-data", dir, "hostname"}) })
	if strings.TrimSpace(out) != "s3.example.com" {
		t.Errorf("hostname get = %q", out)
	}

	// an unset, non-region key reports (unset)
	out = capture(t, func() { configGet([]string{"-data", dir, "region"}) })
	if strings.TrimSpace(out) != "us-east-1" {
		t.Errorf("region get = %q", out)
	}

	out = capture(t, func() { configCmd([]string{"list", "-data", dir}) })
	if !strings.Contains(out, "region = us-east-1") || !strings.Contains(out, "hostname = s3.example.com") {
		t.Fatalf("config list output = %q", out)
	}
}

func TestCliStoreOpens(t *testing.T) {
	dir := t.TempDir()
	st := cliStore(dir)
	defer st.Close()
	if _, err := os.Stat(dir + "/.threecchi"); err != nil {
		t.Errorf("cliStore did not create store dir: %v", err)
	}
}
