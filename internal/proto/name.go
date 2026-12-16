package proto

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxNameBytes is the maximum encoded length of a display name.
const MaxNameBytes = 32

// DefaultName is used when a name is empty after sanitizing.
const DefaultName = "Player"

// legacyInvisible is what names have been cleaned of until now. Signed rosters
// and passes made by earlier versions may hold names that are canonical by
// that rule only, so it stays for IsCanonicalName.
func legacyInvisible(r rune) bool {
	switch {
	case r == 0x061C, r == 0x180E, r == 0x115F, r == 0x1160, r == 0x3164, r == 0xFFA0,
		r == 0x2800, r == 0xFFFC, r == 0xFFFD:
		return true
	case r >= 0xFE00 && r <= 0xFE0F, r >= 0xE0100 && r <= 0xE01EF:
		return true // variation selectors
	}
	return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Co, unicode.Cs, unicode.Zl, unicode.Zp)
}

// invisible reports a code point that draws nothing, or only changes how its
// neighbours look: every default-ignorable one (U+034F, U+17B4, U+17B5, U+2065,
// U+FFF0..FFF8, all of U+E0000..E0FFF, the variation selectors ...) as well as
// what was always removed. Left in, they make two different-looking or
// identical-looking names that compare unequal.
func invisible(r rune) bool {
	switch {
	case r == 0x034F, r == 0x17B4, r == 0x17B5, r == 0x2065, r >= 0xFFF0 && r <= 0xFFF8,
		r >= 0xE0000 && r <= 0xE0FFF, r >= 0x180B && r <= 0x180F:
		return true
	}
	return legacyInvisible(r) || unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r) ||
		unicode.Is(unicode.Variation_Selector, r)
}

// maxMarks is the longest run of combining marks a name keeps: more is what
// "zalgo" text is made of, and it paints over the lines around it.
const maxMarks = 3

func isMark(r rune) bool { return unicode.In(r, unicode.Mn, unicode.Mc, unicode.Me) }

// SanitizeName makes a user-supplied name safe to display: valid UTF-8, no
// control, bidi, or invisible characters, whitespace collapsed, at most
// MaxNameBytes bytes (cut on a rune boundary). An empty result becomes
// DefaultName.
func SanitizeName(s string) string {
	return TruncateName(CleanText(s), MaxNameBytes)
}

// CleanText makes untrusted text safe to display like SanitizeName does, but
// applies no length limit and may return "".
func CleanText(s string) string { return cleanText(s, invisible, maxMarks) }

// cleanText is CleanText with the rules as parameters; marks < 0 keeps every mark.
func cleanText(s string, hide func(rune) bool, marks int) string {
	s = strings.ToValidUTF8(s, "")
	var b strings.Builder
	b.Grow(len(s))
	space := false
	run := 0 // combining marks in a row; hidden characters do not end the run
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.Is(unicode.Zs, r) {
			space = b.Len() > 0
			continue
		}
		if hide(r) {
			continue
		}
		if marks >= 0 && isMark(r) {
			if run++; run > marks {
				continue
			}
		} else {
			run = 0
		}
		if space {
			b.WriteByte(' ')
			space = false
			run = 0
		}
		b.WriteRune(r)
	}
	return b.String()
}

// SanitizeText is CleanText cut to at most n bytes on a rune boundary; the
// result may be empty.
func SanitizeText(s string, n int) string {
	s = CleanText(s)
	if len(s) > n {
		s = s[:n]
		for len(s) > 0 && !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
		s = strings.TrimRight(s, " ")
	}
	return s
}

// TruncateName cuts s to at most n bytes on a rune boundary and substitutes
// DefaultName for an empty string.
func TruncateName(s string, n int) string {
	if len(s) > n {
		s = s[:n]
		for len(s) > 0 && !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
		s = strings.TrimRight(s, " ")
	}
	if s == "" {
		return DefaultName
	}
	return s
}

// IsCanonicalName reports whether s is a name this program would leave alone:
// non-empty, valid UTF-8, within MaxNameBytes and clean. It also accepts what
// the earlier, laxer cleaning left alone, so that a member list or pass signed
// by a host that ran an older version stays readable; a name read from such a
// document is passed through SanitizeName before it is shown or compared.
func IsCanonicalName(s string) bool {
	if s == "" || len(s) > MaxNameBytes || !utf8.ValidString(s) {
		return false
	}
	return SanitizeName(s) == s || TruncateName(cleanText(s, legacyInvisible, -1), MaxNameBytes) == s
}
