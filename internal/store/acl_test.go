package store

import "testing"

// TestAPIKeyAllows exercises the regex scope matching that is the whole of
// threecchi's access control. Patterns are anchored over the full resource.
func TestAPIKeyAllows(t *testing.T) {
	k := APIKey{
		Read:  []string{"photos/.*", "public"},
		Write: []string{"photos/uploads/.*"},
	}

	cases := []struct {
		name     string
		write    bool
		resource string
		want     bool
	}{
		{"read grants matching object", false, "photos/cat.jpg", true},
		{"read grants exact bucket pattern", false, "public", true},
		{"read denies unlisted resource", false, "private/secret", false},
		{"read scope does not grant write", true, "photos/cat.jpg", false},
		{"write grants matching object", true, "photos/uploads/new.jpg", true},
		{"write denies outside its prefix", true, "photos/cat.jpg", false},

		// anchoring: the pattern must match the entire resource, not a substring
		{"prefix is not enough", false, "evil-photos/x", false},
		{"suffix is not enough", false, "x/photos/y", false},
		{"partial match rejected", false, "publication", false},
	}
	for _, c := range cases {
		if got := k.Allows(c.write, c.resource); got != c.want {
			t.Errorf("%s: Allows(write=%v, %q) = %v, want %v", c.name, c.write, c.resource, got, c.want)
		}
	}
}

// TestAPIKeyAllowsEmptyScopes: a key with no patterns grants nothing.
func TestAPIKeyAllowsEmptyScopes(t *testing.T) {
	var k APIKey
	if k.Allows(false, "anything") || k.Allows(true, "anything") {
		t.Error("a key with no scopes granted access")
	}
}

// TestAPIKeyAllowsListAllBuckets: a read scope matching the empty string is how
// "list all buckets" is granted (see README); it must not leak to other resources.
func TestAPIKeyAllowsListAllBuckets(t *testing.T) {
	k := APIKey{Read: []string{""}}
	if !k.Allows(false, "") {
		t.Error(`empty-string scope did not grant the empty resource`)
	}
	if k.Allows(false, "some-bucket") {
		t.Error("empty-string scope leaked to a non-empty resource")
	}
}

// TestAPIKeyAllowsInvalidPattern: a malformed regex is ignored rather than
// panicking or granting access.
func TestAPIKeyAllowsInvalidPattern(t *testing.T) {
	k := APIKey{Read: []string{"([broken"}}
	if k.Allows(false, "[broken") {
		t.Error("a malformed regex pattern granted access")
	}
}
