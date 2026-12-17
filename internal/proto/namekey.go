package proto

import (
	"strings"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// NameKey maps a display name to the form in which names are compared for "is
// this the same name": two names with the same key are shown as one and must be
// told apart. It is for comparison only, never for display or for the wire.
//
// It folds what makes different code points look the same to a reader of
// Persian, Arabic, Latin, Cyrillic and Greek text: compatibility forms (NFKC,
// so full-width letters), case, Arabic yeh and alef maksura to Persian yeh,
// Arabic kaf to Persian kaf, vowel marks and tatweel on Arabic-script letters,
// Arabic-Indic and Persian digits to ASCII, and the Cyrillic and Greek letters
// that are drawn like a Latin one.
func NameKey(name string) string {
	s := CleanText(name)
	s = norm.NFKC.String(s)
	s = cases.Fold().String(s)
	s = norm.NFKC.String(s)
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == 0x064A, r == 0x0649: // yeh, alef maksura
			b.WriteRune(0x06CC)
		case r == 0x0643: // Arabic kaf
			b.WriteRune(0x06A9)
		case r == 0x0640: // tatweel
		case r >= 0x0660 && r <= 0x0669:
			b.WriteByte(byte('0' + r - 0x0660))
		case r >= 0x06F0 && r <= 0x06F9:
			b.WriteByte(byte('0' + r - 0x06F0))
		case arabicBlock(r) && unicode.In(r, unicode.Mn, unicode.Me):
			// harakat and other marks of Arabic-script letters (their script is
			// "Inherited", so the block is what identifies them)
		default:
			if l, ok := lookalike[r]; ok {
				b.WriteRune(l)
			} else {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

// arabicBlock reports the Arabic, Arabic Supplement and Arabic Extended-A blocks.
func arabicBlock(r rune) bool {
	return r >= 0x0600 && r <= 0x06FF || r >= 0x0750 && r <= 0x077F || r >= 0x08A0 && r <= 0x08FF
}

// lookalike maps lower-case Cyrillic and Greek letters to the Latin letter they
// are normally drawn like. It is deliberately small: the common ones.
var lookalike = map[rune]rune{
	// Cyrillic
	'а': 'a', 'в': 'b', 'е': 'e', 'ё': 'e', 'к': 'k', 'м': 'm', 'н': 'h', 'о': 'o', 'р': 'p', 'с': 'c',
	'т': 't', 'у': 'y', 'х': 'x', 'і': 'i', 'ї': 'i', 'ј': 'j', 'ѕ': 's', 'ԁ': 'd', 'һ': 'h', 'ӏ': 'l',
	// Greek
	'α': 'a', 'ε': 'e', 'ι': 'i', 'κ': 'k', 'ν': 'v', 'ο': 'o', 'ρ': 'p', 'τ': 't', 'υ': 'u', 'χ': 'x',
	'η': 'n', 'γ': 'y', 'β': 'b',
}
