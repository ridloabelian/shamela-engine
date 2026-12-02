package arabic

import "strings"

var (
	compoundPrefixes = [][]rune{
		[]rune("وال"),
		[]rune("بال"),
		[]rune("كال"),
		[]rune("فال"),
		[]rune("لل"),
		[]rune("ال"),
	}
	singlePrefixes = []rune{'و', 'ف', 'ب', 'ك', 'ل', 'ت'}
	suffixes       = [][]rune{
		[]rune("تان"),
		[]rune("تين"),
		[]rune("ون"),
		[]rune("ين"),
		[]rune("ات"),
		[]rune("ها"),
		[]rune("هم"),
		[]rune("هن"),
		[]rune("كم"),
		[]rune("كن"),
		[]rune("نا"),
		[]rune("ت"),
		[]rune("ه"),
	}
)

const minStemRunes = 3

// StemWord applies normalization and light Arabic prefix/suffix stripping
// (ال، و، ف، ب، ك، ل، ت and ين، ون، ات، ت، ه) while preserving at least 3 runes.
func StemWord(w string) string {
	norm := Normalize(w)
	if norm == "" {
		return ""
	}
	runes := []rune(norm)
	hasArabic := false
	for i, r := range runes {
		if isArabicLetter(r) {
			hasArabic = true
		}
		switch r {
		case 'ؤ':
			runes[i] = 'و'
		case 'ئ':
			runes[i] = 'ي'
		}
	}
	if !hasArabic {
		return string(runes)
	}

	// Strip optional leading conjunction (و/ف) before compound article (e.g., وبالوضوء -> الوضوء).
	if len(runes) >= 6 && (runes[0] == 'و' || runes[0] == 'ف') {
		rest := runes[1:]
		if hasRunePrefix(rest, []rune("بال")) || hasRunePrefix(rest, []rune("كال")) || hasRunePrefix(rest, []rune("لل")) {
			runes = rest
		}
	}

	// Strip compound prefixes first, then single-letter prefixes.
	strippedCompound := false
	for _, p := range compoundPrefixes {
		if len(runes)-len(p) >= minStemRunes && hasRunePrefix(runes, p) {
			runes = runes[len(p):]
			strippedCompound = true
			break
		}
	}
	if !strippedCompound {
		for _, p := range singlePrefixes {
			if len(runes)-1 >= minStemRunes && runes[0] == p {
				runes = runes[1:]
				break
			}
		}
	}

	// Strip suffixes (preserving protected words like الله/لله and minimum stem length).
	cur := string(runes)
	if cur != "الله" && cur != "لله" {
		for _, s := range suffixes {
			if len(runes)-len(s) >= minStemRunes && hasRuneSuffix(runes, s) {
				runes = runes[:len(runes)-len(s)]
				break
			}
		}
	}

	return string(runes)
}

// StemVariants returns 1 or 2 normalized stems for w. When StemWord strips a
// single-letter prefix (و/ف/ب/ك/ل/ت), it also preserves the suffix-only form so
// genuine root initials (e.g., ك in كرسيه or ب in بصيرة) remain discoverable.
func StemVariants(w string) []string {
	primary := StemWord(w)
	if primary == "" {
		return nil
	}
	norm := Normalize(w)
	runes := []rune(norm)
	hasArabic := false
	for i, r := range runes {
		if isArabicLetter(r) {
			hasArabic = true
		}
		switch r {
		case 'ؤ':
			runes[i] = 'و'
		case 'ئ':
			runes[i] = 'ي'
		}
	}
	if !hasArabic {
		return []string{primary}
	}

	// Suffix-only strip (keeping initial root letter intact if no compound ال prefix).
	sufOnly := append([]rune(nil), runes...)
	cur := string(sufOnly)
	if cur != "الله" && cur != "لله" {
		for _, s := range suffixes {
			if len(sufOnly)-len(s) >= minStemRunes && hasRuneSuffix(sufOnly, s) {
				sufOnly = sufOnly[:len(sufOnly)-len(s)]
				break
			}
		}
	}
	alt := string(sufOnly)
	if alt != "" && alt != primary {
		return []string{primary, alt}
	}
	return []string{primary}
}

// StemText normalizes and stems every token in s, returning space-separated stems.
func StemText(s string) string {
	norm := Normalize(s)
	if norm == "" {
		return ""
	}
	words := tokenizeWords(norm)
	if len(words) == 0 {
		return ""
	}
	stems := make([]string, 0, len(words))
	for _, w := range words {
		stems = append(stems, StemVariants(w)...)
	}
	return strings.Join(stems, " ")
}

func hasRunePrefix(s, prefix []rune) bool {
	if len(s) < len(prefix) {
		return false
	}
	for i := range prefix {
		if s[i] != prefix[i] {
			return false
		}
	}
	return true
}

func hasRuneSuffix(s, suffix []rune) bool {
	if len(s) < len(suffix) {
		return false
	}
	off := len(s) - len(suffix)
	for i := range suffix {
		if s[off+i] != suffix[i] {
			return false
		}
	}
	return true
}
