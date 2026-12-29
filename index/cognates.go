package index

import (
	"sort"
	"strings"
)

// CognateGroup groups sibling reflexes sharing a common primitive ancestor
// under a single Eldamo language code.
type CognateGroup struct {
	Language string
	Entries  []*FlatWord
}

// CognatesLookup holds the resolved shared ancestors and cross-branch sibling
// reflexes for a single Eldamo word.
type CognatesLookup struct {
	Word            *FlatWord
	SharedAncestors []*FlatWord
	Groups          []CognateGroup
	Total           int
}

const (
	defaultCognatesPerLang = 8
	maxCognatesPerLang     = 20
)

// GetCognates walks from id up to its shared ancestral stem(s)/root(s) and
// returns sibling reflexes across Eldamo languages, ranked by tightest shared
// ancestor, matching part-of-speech, and era tier.
func (idx *Index) GetCognates(id string, languages []string, maxPerLang int) (*CognatesLookup, bool) {
	origin, ok := idx.Words[strings.TrimSpace(id)]
	if !ok {
		return nil, false
	}

	if maxPerLang <= 0 {
		maxPerLang = defaultCognatesPerLang
	}
	if maxPerLang > maxCognatesPerLang {
		maxPerLang = maxCognatesPerLang
	}

	langFilter := make(map[string]bool, len(languages))
	for _, l := range languages {
		if l != "" {
			langFilter[strings.ToLower(l)] = true
		}
	}

	// Step 1: Collect ancestors up to 2 hops, recording hop distance and
	// preferring diachronic stems/roots over incidental compound affixes.
	type ancInfo struct {
		word     *FlatWord
		hops     int
		isDirect bool // came via diachronic edge rather than compound element
	}
	ancestors := make(map[string]ancInfo)
	var queue []struct {
		id   string
		hops int
	}
	queue = append(queue, struct {
		id   string
		hops int
	}{id: origin.ID, hops: 0})

	originIsAffix := strings.EqualFold(origin.Speech, "suf") || strings.EqualFold(origin.Speech, "pref")

	for len(queue) > 0 {
		curr := queue[0]
		queue = queue[1:]
		if curr.hops >= 2 {
			continue
		}
		for _, ancID := range idx.DerivsSource[curr.id] {
			aw, exists := idx.Words[ancID]
			if !exists || ancID == origin.ID {
				continue
			}
			// Skip generic suffix/prefix ancestors for non-affix words so compounds
			// don't pull hundreds of unrelated words sharing "-ië" or "-or".
			if !originIsAffix && (strings.EqualFold(aw.Speech, "suf") || strings.EqualFold(aw.Speech, "pref")) {
				continue
			}
			edgeIsDirect := idx.EdgeKind(ancID, curr.id) == "diachronic"
			nextHops := curr.hops + 1
			if prev, seen := ancestors[ancID]; !seen || nextHops < prev.hops || (nextHops == prev.hops && edgeIsDirect && !prev.isDirect) {
				ancestors[ancID] = ancInfo{word: aw, hops: nextHops, isDirect: edgeIsDirect}
				// Keep walking from non-root stems to reach the underlying root at hop 2,
				// but don't expand past a root.
				if !strings.EqualFold(aw.Speech, "root") {
					queue = append(queue, struct {
						id   string
						hops int
					}{id: ancID, hops: nextHops})
				}
			}
		}
	}

	// Build deterministic SharedAncestors list (closest stems first, then roots).
	sharedAnc := make([]*FlatWord, 0, len(ancestors))
	for _, info := range ancestors {
		sharedAnc = append(sharedAnc, info.word)
	}
	sort.Slice(sharedAnc, func(i, j int) bool {
		ai, aj := ancestors[sharedAnc[i].ID], ancestors[sharedAnc[j].ID]
		if ai.hops != aj.hops {
			return ai.hops < aj.hops
		}
		ri, rj := strings.EqualFold(sharedAnc[i].Speech, "root"), strings.EqualFold(sharedAnc[j].Speech, "root")
		if ri != rj {
			return !ri // specific primitive stems before broad roots
		}
		return sharedAnc[i].ID < sharedAnc[j].ID
	})

	// Step 2: Walk down 1–2 hops from each shared ancestor to gather sibling reflexes.
	type siblingScore struct {
		word  *FlatWord
		score int
	}
	candidates := make(map[string]siblingScore)
	originLang := strings.ToLower(origin.Language)

	consider := func(sib *FlatWord, anc ancInfo, downHops int, edgeKind string) {
		if sib == nil || sib.ID == origin.ID {
			return
		}
		// Never treat the shared ancestors themselves as sibling cognates.
		if _, isAnc := ancestors[sib.ID]; isAnc {
			return
		}
		if isNonLexicalSpeech(sib.Speech) {
			return
		}
		sibLang := strings.ToLower(sib.Language)
		if len(langFilter) > 0 && !langFilter[sibLang] {
			return
		}
		// Score: tighter ancestor + direct diachronic reflex + matching POS + cross-language + era tier.
		sc := languageEraScore(sib.Language)
		if anc.hops == 1 {
			sc += 60
		} else {
			sc += 25
		}
		if !strings.EqualFold(anc.word.Speech, "root") {
			// Sharing an exact primitive stem (e.g. p.kiryā, p.reddā, p.mbar(ă)) is
			// much stronger cognate evidence than sharing only a broad root.
			sc += 80
		}
		if downHops == 1 {
			sc += 50
		} else {
			sc += 15
		}
		if edgeKind == "diachronic" {
			sc += 35
		}
		if strings.EqualFold(sib.Speech, origin.Speech) {
			sc += 30
		}
		if sibLang != originLang {
			sc += 15
		}
		if prev, exists := candidates[sib.ID]; !exists || sc > prev.score {
			candidates[sib.ID] = siblingScore{word: sib, score: sc}
		}
	}

	for ancID, anc := range ancestors {
		for _, childID := range idx.DerivsTarget[ancID] {
			cw, exists := idx.Words[childID]
			if !exists {
				continue
			}
			ek1 := idx.EdgeKind(ancID, childID)
			consider(cw, anc, 1, ek1)

			// Walk 1 additional diachronic step through intermediate primitive/ancient
			// stems (e.g. p.KIR -> p.kiryā -> s.cair, or p.MBAR -> p.mbar(ă) -> s.bâr).
			if classifyLanguageCluster(cw.Language) == "primitive" || strings.EqualFold(cw.Language, "aq") || strings.EqualFold(cw.Language, "os") || strings.EqualFold(cw.Language, "on") {
				for _, grandID := range idx.DerivsTarget[childID] {
					gw, gExists := idx.Words[grandID]
					if !gExists {
						continue
					}
					ek2 := idx.EdgeKind(childID, grandID)
					if ek2 == "diachronic" {
						consider(gw, anc, 2, ek2)
					}
				}
			}
		}
	}

	// Step 3: Group by language and sort deterministically.
	byLang := make(map[string][]siblingScore)
	for _, sc := range candidates {
		lang := strings.ToLower(sc.word.Language)
		byLang[lang] = append(byLang[lang], sc)
	}

	langs := make([]string, 0, len(byLang))
	for l := range byLang {
		langs = append(langs, l)
	}
	sort.Slice(langs, func(i, j int) bool {
		ei, ej := languageEraScore(langs[i]), languageEraScore(langs[j])
		if ei != ej {
			return ei > ej
		}
		return langs[i] < langs[j]
	})

	groups := make([]CognateGroup, 0, len(langs))
	total := 0
	for _, l := range langs {
		items := byLang[l]
		sort.Slice(items, func(i, j int) bool {
			if items[i].score != items[j].score {
				return items[i].score > items[j].score
			}
			if len(items[i].word.Word) != len(items[j].word.Word) {
				return len(items[i].word.Word) < len(items[j].word.Word)
			}
			return items[i].word.ID < items[j].word.ID
		})
		if len(items) > maxPerLang {
			items = items[:maxPerLang]
		}
		entries := make([]*FlatWord, len(items))
		for i, it := range items {
			entries[i] = it.word
		}
		groups = append(groups, CognateGroup{Language: l, Entries: entries})
		total += len(entries)
	}

	return &CognatesLookup{
		Word:            origin,
		SharedAncestors: sharedAnc,
		Groups:          groups,
		Total:           total,
	}, true
}
