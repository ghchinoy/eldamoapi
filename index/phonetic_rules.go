package index

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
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

// splitTopLevelAlts splits an Eldamo phonetic pattern on '|' characters outside
// of '{...}' phoneme classes (e.g., "{zð}r|{zð}l" -> ["{zð}r", "{zð}l"], while
// preserving "-SS{ll|nn|ss}" as a single alternative).
func splitTopLevelAlts(pattern string) []string {
	var out []string
	depth := 0
	start := 0
	for i, r := range pattern {
		switch r {
		case '{':
			depth++
		case '}':
			if depth > 0 {
				depth--
			}
		case '|':
			if depth == 0 {
				if part := strings.TrimSpace(pattern[start:i]); part != "" {
					out = append(out, part)
				}
				start = i + 1
			}
		}
	}
	if tail := strings.TrimSpace(pattern[start:]); tail != "" {
		out = append(out, tail)
	}
	return out
}

// splitClassItems extracts the individual phoneme options from inside a '{...}'
// class, keeping combining marks and modifier letters (e.g., 'ʰ', '̥') attached
// to their base rune. If '|' appears inside the braces, splits on '|'.
func splitClassItems(inner string) []string {
	if strings.ContainsRune(inner, '|') {
		var items []string
		for _, p := range strings.Split(inner, "|") {
			if t := strings.TrimSpace(p); t != "" {
				items = append(items, t)
			}
		}
		return items
	}
	var items []string
	for _, r := range inner {
		if (unicode.Is(unicode.Mn, r) || r == 'ʰ' || r == 'ʷ' || r == 'ʲ' || r == '̥' || r == '̄' || r == '̆') && len(items) > 0 {
			items[len(items)-1] += string(r)
		} else {
			items = append(items, string(r))
		}
	}
	return items
}

// expandPhoneticAlt expands '{...}' phoneme classes in a single alternative
// (stripping subscript index digits like '₁'/'₂') up to a safe cap so
// "{bdglrzmŋ}₁ɣ" yields ["bɣ", "dɣ", ..., "zɣ", "mɣ", "ŋɣ"] instead of
// falsely matching the literal substring "zm" inside the character class.
func expandPhoneticAlt(alt string) []string {
	const maxExpansions = 64
	cleaned := strings.NewReplacer("₁", "", "₂", "", "₃", "").Replace(alt)
	results := []string{""}

	runes := []rune(cleaned)
	for i := 0; i < len(runes); {
		if runes[i] == '{' {
			closeIdx := -1
			for j := i + 1; j < len(runes); j++ {
				if runes[j] == '}' {
					closeIdx = j
					break
				}
			}
			if closeIdx > i+1 {
				items := splitClassItems(string(runes[i+1 : closeIdx]))
				if len(items) > 0 {
					next := make([]string, 0, min(len(results)*len(items), maxExpansions))
					for _, prefix := range results {
						for _, item := range items {
							next = append(next, prefix+item)
							if len(next) >= maxExpansions {
								break
							}
						}
						if len(next) >= maxExpansions {
							break
						}
					}
					results = next
					i = closeIdx + 1
					continue
				}
			}
		}
		ch := string(runes[i])
		for k := range results {
			results[k] += ch
		}
		i++
	}
	return results
}

// matchesPhoneticAttr matches a caller's sound pattern against an Eldamo
// structured `from` or `rule` attribute while expanding `{...}` phoneme classes
// so substrings purely inside a class (like "zm" in "{bdglrzmŋ}₁ɣ") do not
// trigger false positives, while concrete class members (like "zr" in "{zð}r")
// match accurately. Returns (matched, exactAlt).
func matchesPhoneticAttr(rawAttr, patternRaw, patternClean string) (bool, bool) {
	if rawAttr == "" || patternClean == "" {
		return false, false
	}
	// If the caller explicitly wrote a brace class expression, match raw directly.
	if strings.ContainsAny(patternRaw, "{}") {
		if rawAttr == patternRaw || FoldDiacritics(rawAttr) == patternClean {
			return true, true
		}
		return strings.Contains(rawAttr, patternRaw) || strings.Contains(FoldDiacritics(rawAttr), patternClean), false
	}
	matched := false
	for _, alt := range splitTopLevelAlts(rawAttr) {
		for _, expanded := range expandPhoneticAlt(alt) {
			foldedExp := FoldDiacritics(expanded)
			if expanded == patternRaw || foldedExp == patternClean {
				return true, true
			}
			if strings.Contains(expanded, patternRaw) || strings.Contains(foldedExp, patternClean) {
				matched = true
			}
		}
	}
	return matched, false
}

// containsStandaloneSoundToken checks whether sound (len >= 2) appears as a
// standalone token in the lead portion of folded prose notes (e.g. "sl, sr
// eventually assimilated" or "sm, sn > zm, zn"), capturing multi-stage sound
// developments without matching arbitrary substrings inside English words.
func containsStandaloneSoundToken(foldedNotes, sound string) bool {
	if len([]rune(sound)) < 2 || foldedNotes == "" {
		return false
	}
	// Limit scan to the opening summary of the rule notes where Eldamo states
	// intermediate stages (e.g., sr > zr > rr, sm > zm > mm).
	lead := foldedNotes
	if len(lead) > 400 {
		lead = lead[:400]
	}
	start := 0
	for {
		pos := strings.Index(lead[start:], sound)
		if pos < 0 {
			return false
		}
		abs := start + pos
		end := abs + len(sound)
		leftOK := abs == 0
		if !leftOK {
			r := rune(lead[abs-1])
			leftOK = !unicode.IsLetter(r)
		}
		rightOK := end == len(lead)
		if !rightOK {
			r := rune(lead[end])
			rightOK = !unicode.IsLetter(r)
		}
		if leftOK && rightOK {
			return true
		}
		start = abs + 1
		if start >= len(lead) {
			return false
		}
	}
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
			inFromAttr, exactFromAttr := matchesPhoneticAttr(w.From, fromRaw, fromClean)
			inTitleBracket := strings.Contains(lhs, "["+fromClean+"]")
			inTitleLHS := inTitleBracket || strings.Contains(lhs, fromClean)
			inFullTitle := !hasSplit && strings.Contains(foldedWord, fromClean)
			inLeadNotes := containsStandaloneSoundToken(foldedNotes, fromClean)
			if !inFromAttr && !inTitleLHS && !inFullTitle && !inLeadNotes {
				continue
			}
			if exactFromAttr {
				sc += 150
			} else if inFromAttr {
				sc += 90
			}
			if inTitleBracket {
				sc += 160
			} else if inTitleLHS {
				sc += 100
			}
			if !inFromAttr && !inTitleLHS && !inFullTitle && inLeadNotes {
				sc += 40
			}
		}

		if toClean != "" {
			inRuleAttr, exactRuleAttr := matchesPhoneticAttr(w.Rule, toRaw, toClean)
			inTitleBracket := hasSplit && strings.Contains(rhs, "["+toClean+"]")
			inTitleRHS := hasSplit && (inTitleBracket || strings.Contains(rhs, toClean))
			inFullTitle := !hasSplit && strings.Contains(foldedWord, toClean)
			if !inRuleAttr && !inTitleRHS && !inFullTitle {
				continue
			}
			if exactRuleAttr {
				sc += 150
			} else if inRuleAttr {
				sc += 90
			}
			if inTitleBracket {
				sc += 160
			} else if inTitleRHS {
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
