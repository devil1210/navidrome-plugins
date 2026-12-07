package state

import (
	"strings"
	"unicode"
)

var accentFold = map[rune]rune{
	'á': 'a', 'à': 'a', 'â': 'a', 'ä': 'a', 'ã': 'a', 'å': 'a',
	'é': 'e', 'è': 'e', 'ê': 'e', 'ë': 'e',
	'í': 'i', 'ì': 'i', 'î': 'i', 'ï': 'i',
	'ó': 'o', 'ò': 'o', 'ô': 'o', 'ö': 'o', 'õ': 'o', 'ø': 'o',
	'ú': 'u', 'ù': 'u', 'û': 'u', 'ü': 'u',
	'ñ': 'n', 'ç': 'c', 'ý': 'y', 'ÿ': 'y',
}

// NormalizeIgnoreStr mirrors StateTracker._normalize_ignore_str in Python:
// folds common diacritics, converts "_" and punctuation to spaces, lowercases, and collapses whitespace.
func NormalizeIgnoreStr(text string) string {
	if text == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range strings.ToLower(text) {
		if unicode.In(r, unicode.Mn) {
			continue
		}
		if folded, ok := accentFold[r]; ok {
			r = folded
		}
		if r == '_' || (!unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsSpace(r)) {
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}
