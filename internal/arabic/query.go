package arabic

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// QueryOptions configures SQLite FTS5 query generation.
type QueryOptions struct {
	UseStem    bool
	NormColumn string // Defaults to "text_norm"
	StemColumn string // Optional secondary column (e.g. "text_stemmed"); empty if single-column FTS table
}

type tokenKind int

const (
	tokWord tokenKind = iota
	tokPhrase
	tokProximity
	tokAnd
	tokOr
	tokNot
	tokLParen
	tokRParen
)

type queryToken struct {
	kind tokenKind
	val  string
	dist int
}

// BuildFTSQuery parses user search input supporting Arabic normalization, light
// stemming, exact phrases ("..."), boolean operators (AND/OR/NOT/-term,
// parentheses), and proximity search ("term1 term2"~N or NEAR(t1 t2, N)),
// returning a safe FTS5 MATCH expression.
func BuildFTSQuery(raw string, opts QueryOptions) (string, error) {
	if opts.NormColumn == "" {
		opts.NormColumn = "text_norm"
	}

	tokens := lexQuery(raw)
	// Clean up empty expressions or dangling operators cleanly.
	var expr []string
	var needOp bool
	var openParens int

	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		switch t.kind {
		case tokLParen:
			if needOp {
				expr = append(expr, "AND")
			}
			expr = append(expr, "(")
			openParens++
			needOp = false
		case tokRParen:
			if openParens > 0 && len(expr) > 0 && expr[len(expr)-1] != "(" && !isBinaryOp(expr[len(expr)-1]) {
				expr = append(expr, ")")
				openParens--
				needOp = true
			}
		case tokAnd, tokOr:
			if needOp && len(expr) > 0 && !isBinaryOp(expr[len(expr)-1]) && expr[len(expr)-1] != "(" {
				if t.kind == tokAnd {
					expr = append(expr, "AND")
				} else {
					expr = append(expr, "OR")
				}
				needOp = false
			}
		case tokNot:
			// FTS5 binary NOT requires a left-hand operand; if leading, skip dangling NOT.
			if needOp && len(expr) > 0 && !isBinaryOp(expr[len(expr)-1]) && expr[len(expr)-1] != "(" {
				expr = append(expr, "NOT")
				needOp = false
			}
		case tokPhrase:
			phraseNorm := strings.Join(tokenizeWords(Normalize(t.val)), " ")
			if phraseNorm == "" {
				continue
			}
			if needOp {
				expr = append(expr, "AND")
			}
			expr = append(expr, fmt.Sprintf("%s:%s", opts.NormColumn, quoteFTS(phraseNorm)))
			needOp = true
		case tokProximity:
			words := tokenizeWords(Normalize(t.val))
			if len(words) == 0 {
				continue
			}
			if needOp {
				expr = append(expr, "AND")
			}
			if len(words) == 1 {
				expr = append(expr, formatTermExpr(words[0], opts))
			} else {
				dist := t.dist
				if dist < 0 {
					dist = 10
				}
				quoted := make([]string, len(words))
				for j, w := range words {
					quoted[j] = quoteFTS(w)
				}
				expr = append(expr, fmt.Sprintf("%s:NEAR(%s, %d)", opts.NormColumn, strings.Join(quoted, " "), dist))
			}
			needOp = true
		case tokWord:
			words := tokenizeWords(Normalize(t.val))
			if len(words) == 0 {
				continue
			}
			if needOp {
				expr = append(expr, "AND")
			}
			if len(words) == 1 {
				expr = append(expr, formatTermExpr(words[0], opts))
			} else {
				parts := make([]string, 0, len(words))
				for _, w := range words {
					parts = append(parts, formatTermExpr(w, opts))
				}
				expr = append(expr, "("+strings.Join(parts, " AND ")+")")
			}
			needOp = true
		}
	}

	// Trim trailing binary operators or empty parentheses.
	for len(expr) > 0 && (isBinaryOp(expr[len(expr)-1]) || expr[len(expr)-1] == "(") {
		if expr[len(expr)-1] == "(" {
			openParens--
		}
		expr = expr[:len(expr)-1]
	}
	for openParens > 0 {
		expr = append(expr, ")")
		openParens--
	}

	if len(expr) == 0 {
		return "", fmt.Errorf("empty or unsearchable Arabic query %q", raw)
	}
	return strings.Join(expr, " "), nil
}

func formatTermExpr(normWord string, opts QueryOptions) string {
	if !opts.UseStem {
		return fmt.Sprintf("%s:%s", opts.NormColumn, quoteFTS(normWord))
	}
	stem := StemWord(normWord)
	if opts.StemColumn != "" {
		if stem != "" && stem != normWord {
			return fmt.Sprintf("(%s:%s OR %s:%s)", opts.NormColumn, quoteFTS(normWord), opts.StemColumn, quoteFTS(stem))
		}
		return fmt.Sprintf("(%s:%s OR %s:%s)", opts.NormColumn, quoteFTS(normWord), opts.StemColumn, quoteFTS(normWord))
	}
	if stem != "" && stem != normWord {
		return fmt.Sprintf("(%s:%s OR %s:%s)", opts.NormColumn, quoteFTS(normWord), opts.NormColumn, quoteFTS(stem))
	}
	return fmt.Sprintf("%s:%s", opts.NormColumn, quoteFTS(normWord))
}

func quoteFTS(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

func isBinaryOp(s string) bool {
	return s == "AND" || s == "OR" || s == "NOT"
}

func lexQuery(raw string) []queryToken {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}

	var out []queryToken
	runes := []rune(s)
	n := len(runes)
	i := 0

	for i < n {
		r := runes[i]
		if unicode.IsSpace(r) {
			i++
			continue
		}

		// Parentheses
		if r == '(' {
			out = append(out, queryToken{kind: tokLParen})
			i++
			continue
		}
		if r == ')' {
			out = append(out, queryToken{kind: tokRParen})
			i++
			continue
		}

		// Quoted phrase or proximity ("..."~N)
		if r == '"' {
			i++
			start := i
			for i < n && runes[i] != '"' {
				i++
			}
			phrase := string(runes[start:i])
			if i < n && runes[i] == '"' {
				i++
			}
			if i < n && runes[i] == '~' {
				i++
				dStart := i
				for i < n && runes[i] >= '0' && runes[i] <= '9' {
					i++
				}
				dist := 10
				if i > dStart {
					if parsed, err := strconv.Atoi(string(runes[dStart:i])); err == nil {
						dist = parsed
					}
				}
				out = append(out, queryToken{kind: tokProximity, val: phrase, dist: dist})
			} else {
				out = append(out, queryToken{kind: tokPhrase, val: phrase})
			}
			continue
		}

		// NEAR(a b, N) or NEAR(a b)
		if i+5 <= n && strings.EqualFold(string(runes[i:i+5]), "NEAR(") {
			i += 5
			start := i
			depth := 1
			for i < n && depth > 0 {
				if runes[i] == '(' {
					depth++
				} else if runes[i] == ')' {
					depth--
					if depth == 0 {
						break
					}
				}
				i++
			}
			inner := string(runes[start:i])
			if i < n && runes[i] == ')' {
				i++
			}
			terms := inner
			dist := 10
			if comma := strings.LastIndexByte(inner, ','); comma != -1 {
				candDist := strings.TrimSpace(inner[comma+1:])
				if parsed, err := strconv.Atoi(candDist); err == nil {
					dist = parsed
					terms = inner[:comma]
				}
			}
			out = append(out, queryToken{kind: tokProximity, val: terms, dist: dist})
			continue
		}

		// Shorthand -term -> NOT term
		if r == '-' && i+1 < n && !unicode.IsSpace(runes[i+1]) {
			out = append(out, queryToken{kind: tokNot})
			i++
			continue
		}

		// Bare word / operator
		start := i
		for i < n && !unicode.IsSpace(runes[i]) && runes[i] != '(' && runes[i] != ')' && runes[i] != '"' {
			i++
		}
		word := string(runes[start:i])
		switch strings.ToUpper(word) {
		case "AND", "&&":
			out = append(out, queryToken{kind: tokAnd})
		case "OR", "||":
			out = append(out, queryToken{kind: tokOr})
		case "NOT":
			out = append(out, queryToken{kind: tokNot})
		default:
			out = append(out, queryToken{kind: tokWord, val: word})
		}
	}
	return out
}
