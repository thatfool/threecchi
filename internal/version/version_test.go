package version

import (
	"strings"
	"testing"
)

func TestVersionString(t *testing.T) {
	got := String()
	if !strings.Contains(got, Version) || !strings.Contains(got, codename) {
		t.Errorf("String() = %q, want both %q and %q", got, Version, codename)
	}
}
