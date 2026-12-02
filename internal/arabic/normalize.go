// Package arabic provides Arabic text normalization, light morphological stemming,
// and safe SQLite FTS5 query compilation for classical Islamic texts.
package arabic

import (
	"regexp"
	"strings"
	"unicode"
)

var htmlTagRe = regexp.MustCompile(`</?[a-zA-Z][^>]{0,256}>`)

// StripHTML removes HTML/XML markup tags (such as Shamela `<span data-type="title">`
// markers) while leaving Arabic text, Quranic brackets, and punctuation intact.
func StripHTML(s string) string {
	if !strings.ContainsRune(s, '<') {
		return s
	}
	return htmlTagRe.ReplaceAllString(s, " ")
}

// Normalize applies symmetric Arabic normalization aligned with Maktabati/shamela-bm25:
//   - strips harakat, tanwin, shadda, sukun, tatweel, Quranic signs, and zero-width marks
//   - normalizes أ إ آ ٱ -> ا
//   - normalizes ة -> ه and ى -> ي
//   - collapses whitespace and trims leading/trailing spaces
func Normalize(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))

	lastSpace := true
	for _, r := range s {
		if isDiacriticOrNoise(r) {
			continue
		}
		if unicode.IsSpace(r) {
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		lastSpace = false
		switch r {
		case 'أ', 'إ', 'آ', 'ٱ':
			b.WriteRune('ا')
		case 'ة':
			b.WriteRune('ه')
		case 'ى':
			b.WriteRune('ي')
		default:
			b.WriteRune(r)
		}
	}

	out := b.String()
	return strings.TrimRight(out, " ")
}

func isDiacriticOrNoise(r rune) bool {
	switch {
	case r == '\u0640': // Tatweel / Kashida
		return true
	case r == '\u0670': // Dagger alif
		return true
	case r >= '\u0610' && r <= '\u061A': // Honorifics / annotations
		return true
	case r >= '\u064B' && r <= '\u065F': // Fathatan..Hamza below/above
		return true
	case r >= '\u06D6' && r <= '\u06DC': // Quranic pause/tajwid signs
		return true
	case r >= '\u06DF' && r <= '\u06E4': // Small high marks
		return true
	case r == '\u06E7' || r == '\u06E8':
		return true
	case r >= '\u06EA' && r <= '\u06ED':
		return true
	case r >= '\u200B' && r <= '\u200F': // Zero-width & directional marks
		return true
	case r == '\uFEFF':
		return true
	default:
		return false
	}
}

// isArabicLetter reports whether r is a base Arabic script letter.
func isArabicLetter(r rune) bool {
	return (r >= '\u0621' && r <= '\u063A') || (r >= '\u0641' && r <= '\u064A') ||
		(r >= '\u0671' && r <= '\u06D3') || r == '\u06D5'
}

// tokenizeWords splits normalized text into word tokens, stripping boundary
// punctuation while preserving intra-token letters and digits.
func tokenizeWords(s string) []string {
	var tokens []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			tokens = append(tokens, cur.String())
			cur.Reset()
		}
	}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur.WriteRune(unicode.ToLower(r))
		} else {
			flush()
		}
	}
	flush()
	return tokens
}
