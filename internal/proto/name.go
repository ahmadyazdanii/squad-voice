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

func invisible(r rune) bool {
	switch {
	case r == 0x061C, r == 0x180E, r == 0x115F, r == 0x1160, r == 0x3164, r == 0xFFA0,
		r == 0x2800, r == 0xFFFC, r == 0xFFFD:
		return true
	case r >= 0xFE00 && r <= 0xFE0F, r >= 0xE0100 && r <= 0xE01EF:
		return true // variation selectors
	}
	return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Co, unicode.Cs, unicode.Zl, unicode.Zp)
}

// SanitizeName makes a user-supplied name safe to display: valid UTF-8, no
// control, bidi, or invisible characters, whitespace collapsed, at most
// MaxNameBytes bytes (cut on a rune boundary). An empty result becomes
// DefaultName.
func SanitizeName(s string) string {
	return TruncateName(CleanText(s), MaxNameBytes)
}

// CleanText makes untrusted text safe to display like SanitizeName does, but
// applies no length limit and may return "".
func CleanText(s string) string {
	s = strings.ToValidUTF8(s, "")
	var b strings.Builder
	b.Grow(len(s))
	space := false
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.Is(unicode.Zs, r) {
			space = b.Len() > 0
			continue
		}
		if invisible(r) {
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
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
