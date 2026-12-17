package proto

import (
	"strings"
	"testing"
)

func TestCleanTextRemovesEveryDefaultIgnorable(t *testing.T) {
	for _, r := range []rune{0x034F, 0x17B4, 0x17B5, 0x2065, 0xFFF0, 0xFFF4, 0xFFF8, 0xE0000, 0xE0002, 0xE0080, 0xE00FF,
		0xE01F0, 0xE0FFF, 0xE0001, 0xE0041, 0xE0100, 0x180B, 0x180F, 0xFE0F, 0x200D, 0x2064, 0x3164} {
		if got := CleanText("a" + string(r) + "b"); got != "ab" {
			t.Errorf("U+%04X survived: %q", r, got)
		}
		if got := SanitizeName(string(r)); got != DefaultName {
			t.Errorf("U+%04X alone: %q", r, got)
		}
	}
	// Names that look the same but are not the same bytes were the problem.
	if CleanText("Ali\u034F") != CleanText("Ali") {
		t.Error("U+034F still makes a second 'Ali'")
	}
}

func TestCleanTextKeepsAtMostThreeMarksInARow(t *testing.T) {
	zalgo := "e" + strings.Repeat("\u0301\u0302\u0303\u0304\u0305", 8)
	if got := CleanText(zalgo); got != "e\u0301\u0302\u0303" {
		t.Errorf("%q", got)
	}
	// Hidden characters in between do not restart the count.
	sneaky := "e\u0301\u200B\u0302\u034F\u0303\uFE0F\u0304\U000E0001\u0305"
	if got := CleanText(sneaky); got != "e\u0301\u0302\u0303" {
		t.Errorf("%q", got)
	}
	// Each letter has its own allowance.
	if got := CleanText("a\u0301\u0302\u0303b\u0301\u0302\u0303"); got != "a\u0301\u0302\u0303b\u0301\u0302\u0303" {
		t.Errorf("%q", got)
	}
	// Persian with its vowel marks is untouched.
	for _, s := range []string{"مُحَمَّد", "علی", "Ünïcödé"} {
		if got := CleanText(s); got != s {
			t.Errorf("%q -> %q", s, got)
		}
	}
	if got := SanitizeName(zalgo); SanitizeName(got) != got || len(got) > MaxNameBytes {
		t.Errorf("not stable: %q", got)
	}
}

// A signed list from a host that cleaned less must stay readable.
func TestIsCanonicalName(t *testing.T) {
	for _, s := range []string{"Alice", "علی", "Zoë", "a" + "\u0301\u0302\u0303\u0304\u0305", "Ali\u034F", "Ali\u2065"} {
		if !IsCanonicalName(s) {
			t.Errorf("%q refused", s)
		}
	}
	for _, s := range []string{"", " Alice", "Al\x00ice", "Al\u202Eice", "a  b", "\xff", strings.Repeat("a", 33), "Ali\u200B"} {
		if IsCanonicalName(s) {
			t.Errorf("%q accepted", s)
		}
	}
	// What a sanitized name becomes is canonical, whatever came in.
	for _, s := range []string{"Ali\u034F\u0301\u0302\u0303\u0304", "\u2065x", "  a\u00A0b ", "\U000E0041hey"} {
		if n := SanitizeName(s); !IsCanonicalName(n) {
			t.Errorf("%q -> %q not canonical", s, n)
		}
	}
}

func TestNameKey(t *testing.T) {
	same := [][]string{
		{"Ali", "ALI", "ali", "ＡＬＩ", "Ali\u034F", "A\u200Bli"},
		{"علی", "علي", "على"},           // Persian yeh, Arabic yeh, alef maksura
		{"کریم", "كريم", "کريم"},        // keheh/kaf, yeh
		{"محمد", "مُحَمَّد", "مـحـمـد"}, // harakat, tatweel
		{"user3", "user٣", "user۳"},
		{"alex", "аlex", "аlеx"},    // Cyrillic a, e
		{"omar", "οmar"},            // Greek omicron
		{"Pavel", "Раvеl", "PAVEL"}, // Cyrillic capitals fold
		{"a b", "a  b", " a b "},
	}
	for _, g := range same {
		for _, s := range g[1:] {
			if NameKey(s) != NameKey(g[0]) {
				t.Errorf("%q and %q differ: %q vs %q", g[0], s, NameKey(g[0]), NameKey(s))
			}
		}
	}
	diff := [][2]string{{"Ali", "Alo"}, {"علی", "علا"}, {"user1", "user2"}, {"محمد", "احمد"}, {"Ali", "Ali 2"}, {"a1", "al"}}
	for _, p := range diff {
		if NameKey(p[0]) == NameKey(p[1]) {
			t.Errorf("%q and %q folded together", p[0], p[1])
		}
	}
	if NameKey("") != "" {
		t.Error("empty")
	}
}

func FuzzNameKey(f *testing.F) {
	f.Add("Ali")
	f.Add("مُحَمَّد")
	f.Add("e\u0301\u0302\u0303\u0304")
	f.Fuzz(func(t *testing.T, s string) {
		if NameKey(s) != NameKey(CleanText(s)) {
			t.Fatalf("%q: the key depends on what CleanText removes", s)
		}
	})
}
