package index

import (
	"fmt"
	"sort"
	"strings"
)

// PhoneticRuleOptions configures structured lookup over Eldamo phonetic-rule entries.
type PhoneticRuleOptions struct {
	From      string   // Source sound/cluster pattern (e.g. "sr", "nm", "V̄CC")
	To        string   // Resulting sound/cluster pattern (e.g. "ss", "nw", "V̆CC")
	Languages []string // Optional resolved language codes (e.g. ["q", "aq"] or ["s", "os"])
	Context   string   // Optional positional context: "initial", "medial", "final", or "cluster"
	Query     string   // Optional free-text keyword/phrase filter over rule title and notes
	Limit     int      // Max results (default 20, max 50)
}

// PhoneticRuleMatch pairs a matched phonetic-rule FlatWord with a concise notes excerpt.
type PhoneticRuleMatch struct {
	Word    *FlatWord
	Excerpt string
}

const (
	defaultPhoneticRuleLimit = 20
	maxPhoneticRuleLimit     = 50
	phoneticRuleExcerptSize  = 180
)

func cleanSoundPattern(s string) string {
	s = strings.TrimSpace(s)
	s = strings.Trim(s, "[]/")
	return FoldDiacritics(s)
}

// splitRuleTitle splits an Eldamo phonetic-rule title like "[sr] became [ss]"
// into its left-hand (from) and right-hand (to) sides when a transition verb
// or arrow is present.
func splitRuleTitle(title string) (lhs, rhs string, ok bool) {
	lower := FoldDiacritics(title)
	for _, sep := range []string{" became ", " becomes ", " > ", " -> ", " → ", " shifted to ", " developed into "} {
		if l, r, found := strings.Cut(lower, sep); found {
			return l, r, true
		}
	}
	return lower, "", false
}

func matchesRuleContext(w *FlatWord, ctx string) bool {
	text := FoldDiacritics(w.Word + " " + notesText(w))
	switch ctx {
	case "initial":
		return strings.Contains(text, "initial") || strings.Contains(text, "word-initial")
	case "medial":
		return strings.Contains(text, "medial") || strings.Contains(text, "intervocalic") || strings.Contains(text, "between vowels")
	case "final":
		return strings.Contains(text, "final") || strings.Contains(text, "apocope") || strings.HasPrefix(strings.TrimSpace(w.From), "-")
	case "cluster":
		return strings.Contains(text, "cluster") || strings.Contains(text, "before consonant") || strings.Contains(w.From, "CC")
	default:
		return true
	}
}

// SearchPhoneticRules performs structured filtering and ranking across Eldamo's
// phonetic-rule entries (speech == "phonetic-rule").
func (idx *Index) SearchPhoneticRules(opts PhoneticRuleOptions) ([]PhoneticRuleMatch, int, error) {
	ctx := strings.ToLower(strings.TrimSpace(opts.Context))
	switch ctx {
	case "", "initial", "medial", "final", "cluster":
	default:
		return nil, 0, fmt.Errorf("invalid context %q (expected 'initial', 'medial', 'final', or 'cluster')", opts.Context)
	}

	langSet := make(map[string]bool, len(opts.Languages))
	for _, l := range opts.Languages {
		if l != "" {
			langSet[strings.ToLower(l)] = true
		}
	}

	fromRaw := strings.TrimSpace(opts.From)
	fromClean := cleanSoundPattern(fromRaw)
	toRaw := strings.TrimSpace(opts.To)
	toClean := cleanSoundPattern(toRaw)
	queryRaw := strings.TrimSpace(opts.Query)
	queryFolded := FoldDiacritics(queryRaw)
	queryTokens := tokenize(queryRaw)

	type scoredRule struct {
		word  *FlatWord
		score int
	}
	var scored []scoredRule

	for _, w := range idx.orderedWords {
		if !strings.EqualFold(w.Speech, "phonetic-rule") {
			continue
		}
		if len(langSet) > 0 && !langSet[strings.ToLower(w.Language)] {
			continue
		}
		if ctx != "" && !matchesRuleContext(w, ctx) {
			continue
		}

		lhs, rhs, hasSplit := splitRuleTitle(w.Word)
		foldedFrom := FoldDiacritics(w.From)
		foldedRule := FoldDiacritics(w.Rule)
		foldedWord := FoldDiacritics(w.Word)
		foldedNotes := FoldDiacritics(notesText(w))

		sc := languageEraScore(w.Language)

		if fromClean != "" {
			inFromAttr := w.From != "" && (strings.Contains(w.From, fromRaw) || strings.Contains(foldedFrom, fromClean))
			inTitleLHS := strings.Contains(lhs, "["+fromClean+"]") || strings.Contains(lhs, fromClean)
			inFullTitle := !hasSplit && strings.Contains(foldedWord, fromClean)
			if !inFromAttr && !inTitleLHS && !inFullTitle {
				continue
			}
			if inFromAttr {
				sc += 120
			}
			if inTitleLHS {
				sc += 100
			}
		}

		if toClean != "" {
			inRuleAttr := w.Rule != "" && (strings.Contains(w.Rule, toRaw) || strings.Contains(foldedRule, toClean))
			inTitleRHS := hasSplit && (strings.Contains(rhs, "["+toClean+"]") || strings.Contains(rhs, toClean))
			inFullTitle := !hasSplit && strings.Contains(foldedWord, toClean)
			if !inRuleAttr && !inTitleRHS && !inFullTitle {
				continue
			}
			if inRuleAttr {
				sc += 120
			}
			if inTitleRHS {
				sc += 100
			}
		}

		if queryFolded != "" {
			haystack := foldedWord + " " + foldedFrom + " " + foldedRule + " " + foldedNotes
			if len(queryTokens) > 0 {
				if !containsAllTokens(haystack, queryTokens) {
					continue
				}
			} else if !strings.Contains(haystack, queryFolded) {
				continue
			}
			if strings.Contains(foldedWord, queryFolded) {
				sc += 150
			} else {
				sc += 50
			}
		}

		scored = append(scored, scoredRule{word: w, score: sc})
	}

	sort.Slice(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		if len(scored[i].word.Word) != len(scored[j].word.Word) {
			return len(scored[i].word.Word) < len(scored[j].word.Word)
		}
		return scored[i].word.ID < scored[j].word.ID
	})

	total := len(scored)
	limit := opts.Limit
	if limit <= 0 {
		limit = defaultPhoneticRuleLimit
	}
	if limit > maxPhoneticRuleLimit {
		limit = maxPhoneticRuleLimit
	}
	if len(scored) > limit {
		scored = scored[:limit]
	}

	out := make([]PhoneticRuleMatch, len(scored))
	for i, s := range scored {
		nt := notesText(s.word)
		var excerpt string
		if nt != "" {
			if queryRaw != "" {
				excerpt = findNotesSnippet(nt, queryRaw, queryTokens, phoneticRuleExcerptSize)
			} else {
				excerpt = extractSnippet(nt, 0, min(len(nt), 1), phoneticRuleExcerptSize)
			}
		}
		out[i] = PhoneticRuleMatch{
			Word:    s.word,
			Excerpt: excerpt,
		}
	}
	return out, total, nil
}
