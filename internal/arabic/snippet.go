package arabic

import "strings"

// BuildStemmedSnippet constructs a highlighted excerpt from textNorm when SQLite
// FTS5 snippet() returns an unhighlighted excerpt (for example, when a query
// matched via the text_stemmed column rather than exact tokens in text_norm).
// Returns "" if no normalized or stemmed query match is found in textNorm.
func BuildStemmedSnippet(textNorm, rawQuery string, maxTokens int) string {
	if maxTokens <= 0 {
		maxTokens = 24
	}
	targetSet := buildQueryTargetSet(rawQuery)
	if len(targetSet) == 0 {
		return ""
	}

	fields := strings.Fields(textNorm)
	if len(fields) == 0 {
		return ""
	}

	matched := make([]bool, len(fields))
	anyMatch := false
	for i, field := range fields {
		if fieldMatchesTarget(field, targetSet) {
			matched[i] = true
			anyMatch = true
		}
	}
	if !anyMatch {
		return ""
	}

	start, end := selectSnippetWindow(matched, maxTokens)

	var b strings.Builder
	if start > 0 {
		b.WriteString("…")
	}
	for i := start; i < end; i++ {
		if i > start {
			b.WriteByte(' ')
		}
		if matched[i] {
			b.WriteString("«")
			b.WriteString(fields[i])
			b.WriteString("»")
		} else {
			b.WriteString(fields[i])
		}
	}
	if end < len(fields) {
		b.WriteString("…")
	}
	return b.String()
}

func buildQueryTargetSet(rawQuery string) map[string]bool {
	tokens := lexQuery(rawQuery)
	if len(tokens) == 0 {
		return nil
	}
	targets := make(map[string]bool)
	for _, tok := range tokens {
		switch tok.kind {
		case tokWord, tokPhrase, tokProximity:
			for _, w := range tokenizeWords(Normalize(tok.val)) {
				targets[w] = true
				if st := StemWord(w); st != "" {
					targets[st] = true
				}
				for _, v := range StemVariants(w) {
					if v != "" {
						targets[v] = true
					}
				}
			}
		}
	}
	return targets
}

func fieldMatchesTarget(field string, targets map[string]bool) bool {
	for _, sub := range tokenizeWords(Normalize(field)) {
		if targets[sub] {
			return true
		}
		for _, v := range StemVariants(sub) {
			if targets[v] {
				return true
			}
		}
	}
	return false
}

func selectSnippetWindow(matched []bool, maxTokens int) (int, int) {
	n := len(matched)
	if n <= maxTokens {
		return 0, n
	}

	curCount := 0
	for i := 0; i < maxTokens; i++ {
		if matched[i] {
			curCount++
		}
	}
	bestCount := curCount
	bestStart := 0

	for s := 1; s <= n-maxTokens; s++ {
		if matched[s-1] {
			curCount--
		}
		if matched[s+maxTokens-1] {
			curCount++
		}
		if curCount > bestCount {
			bestCount = curCount
			bestStart = s
		}
	}

	// Find first and last match inside [bestStart, bestStart+maxTokens) and
	// add up to 4 tokens of leading context when the cluster fits comfortably.
	firstMatch, lastMatch := -1, -1
	for i := bestStart; i < bestStart+maxTokens; i++ {
		if matched[i] {
			if firstMatch == -1 {
				firstMatch = i
			}
			lastMatch = i
		}
	}
	if firstMatch != -1 {
		minStart := lastMatch - maxTokens + 1
		if minStart < 0 {
			minStart = 0
		}
		maxStart := firstMatch
		if maxStart > n-maxTokens {
			maxStart = n - maxTokens
		}
		desired := firstMatch - 4
		if desired < minStart {
			desired = minStart
		}
		if desired > maxStart {
			desired = maxStart
		}
		bestStart = desired
	}

	return bestStart, bestStart + maxTokens
}
