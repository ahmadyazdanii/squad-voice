package client

import (
	"testing"

	"squadvoice/internal/proto"
)

func TestUniqueNameFoldsLookalikes(t *testing.T) {
	taken := map[string]bool{}
	first := uniqueName("علی", taken)
	taken[nameKey(first)] = true
	for in, want := range map[string]string{
		"علی":       "علی (2)", // the same
		"علي":       "علي (2)", // Arabic yeh
		"ALI":       "ALI",     // another name entirely
		"Ali\u034F": "Ali",     // cleaned on use
	} {
		if got := uniqueName(in, taken); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
	taken[nameKey("Alex")] = true
	if got := uniqueName("Аlех", taken); got == "Аlех" { // Cyrillic А, е, х
		t.Errorf("a Cyrillic look-alike took the name of Alex: %q", got)
	}
	taken[nameKey("user3")] = true
	if got := uniqueName("user٣", taken); got != "user٣ (2)" {
		t.Errorf("Arabic-Indic digit: %q", got)
	}
	// Names from a signed list that an older version made are shown cleaned.
	if got := proto.SanitizeName("Bob\u034F"); got != "Bob" {
		t.Fatal(got)
	}
}
