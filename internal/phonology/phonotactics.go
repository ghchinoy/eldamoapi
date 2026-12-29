package phonology

import (
	"fmt"
	"sort"
	"strings"
	"unicode"

	"github.com/ghchinoy/eldamoapi/index"
)

// Verified Eldamo v0.8.14 phonetic-rule / grammar / suffix IDs used to ground
// deterministic findings in canonical Eldamo citations.
const (
	// Quenya rules
	RuleQFinalConsonantsDental = "3283441787" // final consonants became dentals (-{pk}|-{mŋ} -> -t|-n)
	RuleQFinalClusterReduced   = "731874859"  // final consonant clusters reduced
	RuleQFinalSpirantsAltered  = "3424103699" // final spirants were altered (-{θð} -> -{tr})
	RuleQFinalLongShortened    = "2821506177" // long final vowels were shortened
	RuleQShortenedFinalSyls    = "1226591183" // q/grammar: shortened final syllables
	RuleQLongBeforeCluster     = "4125237087" // long vowels shortened before consonant clusters
	RuleQNMToNW                = "1197128543" // [nm], [ŋm] became [nw], [ŋgw]
	RuleQSRToSS                = "1606156545" // [sr] became [ss]
	RuleQZAssimilatedRL        = "1472480589" // [z] and [ð] assimilated to following [r], [l]
	RuleQZAssimilatedMN        = "10156157"   // [z] assimilated to following [m], [n] (zm -> mm)
	RuleQZToR                  = "3534004155" // [z] became [r] (Ñ. rm vs mm)
	RuleQRLToLL                = "1550655669" // [rl] and [lr] became [ll]
	RuleQInitNasalStop         = "2123493145" // initial nasals plus stops reduced to nasals (mb-/nd-/ŋg-)
	RuleQInitSStop             = "1605344503" // initial [s] plus voiceless stops became voiceless spirants
	RuleQInitSContinuant       = "1556924193" // initial [s] unvoiced following continuant (sm-/sn-/sr-/sl-)
	RuleQVoicedStopsUnvoiced   = "1625077395" // combinations of voiced stops were unvoiced
	RuleQThetaToS              = "3491983963" // [θ] became [s]

	// Sindarin rules
	RuleSSoftMutation        = "3345651089" // s/grammar: soft mutation
	RuleSVoicedAfterNasal    = "3123278727" // voiced spirants restopped after nasals (nasal-blocked lenition)
	RuleSVoicedAfterLiquid   = "1590520649" // voiced stops became spirants after liquids ({rl}{bdg} -> {rl}{vðɣ})
	RuleSVoicedAfterVowel    = "1726791627" // voiced stops became spirants after vowels
	RuleSVoicelessAfterVowel = "2240258959" // voiceless stops voiced after vowels
	RuleSLongBeforeCluster   = "2083930569" // long vowels shortened before clusters (V̄CC -> V̆CC)
	RuleSIUShortPolysyllable = "302560565"  // [ī], [ū] often shortened in polysyllables
	RuleSLongFinalShortened  = "2753394075" // os/phonetic-rule: long final vowels were shortened
	RuleSAuAePolysyllable    = "567222053"  // [au], [ae] became [o], [e] in polysyllables
	RuleSFinalIDiphthong     = "71909447"   // os/phonetic-rule: final i-diphthongs became long [ī] in polysyllables (cair -> cír-)
	RuleSMonosyllableLong    = "1053424933" // short vowels generally lengthened in monosyllables
	RuleSNMToNW              = "3258926163" // [nm], [ŋm] became [nw], [ŋw]
	RuleSGerundEd            = "4211354227" // s/suf: -ed¹ (gerund for primary/basic verbs)
	RuleSGerundAd            = "702350617"  // s/suf: -ad¹ (noun-suffix / derived A-stem gerund)
)

// AllCitedRuleIDs lists every Eldamo entry ID referenced by this package so
// unit tests can verify zero hallucinated or stale IDs against data/eldamo.jsonl.gz.
var AllCitedRuleIDs = []string{
	RuleQFinalConsonantsDental, RuleQFinalClusterReduced, RuleQFinalSpirantsAltered,
	RuleQFinalLongShortened, RuleQShortenedFinalSyls, RuleQLongBeforeCluster,
	RuleQNMToNW, RuleQSRToSS, RuleQZAssimilatedRL, RuleQZAssimilatedMN,
	RuleQZToR, RuleQRLToLL, RuleQInitNasalStop, RuleQInitSStop,
	RuleQInitSContinuant, RuleQVoicedStopsUnvoiced, RuleQThetaToS,
	RuleSSoftMutation, RuleSVoicedAfterNasal, RuleSVoicedAfterLiquid,
	RuleSVoicedAfterVowel, RuleSVoicelessAfterVowel, RuleSLongBeforeCluster,
	RuleSIUShortPolysyllable, RuleSLongFinalShortened, RuleSAuAePolysyllable,
	RuleSFinalIDiphthong, RuleSMonosyllableLong, RuleSNMToNW,
	RuleSGerundEd, RuleSGerundAd,
}

// Collision represents an existing Eldamo headword that matches a candidate
// coinage either verbatim (exact) or after Unicode diacritic folding.
type Collision struct {
	ID        string `json:"id"`
	Word      string `json:"word"`
	Language  string `json:"language"`
	Speech    string `json:"speech"`
	Gloss     string `json:"gloss,omitempty"`
	Mark      string `json:"mark,omitempty"`
	MatchType string `json:"match_type"` // "exact" or "diacritic_folded"
}

// Finding represents a deterministic phonotactic violation or advisory warning,
// anchored to a verified Eldamo phonetic-rule or grammar entry when available.
type Finding struct {
	Code      string `json:"code"`
	Severity  string `json:"severity"` // "violation" or "warning"
	Message   string `json:"message"`
	RuleID    string `json:"rule_id,omitempty"`
	RuleTitle string `json:"rule_title,omitempty"`
	RuleLang  string `json:"rule_lang,omitempty"`
}

// ResolvedElement summarizes an input element (Eldamo page-ID or headword)
// used for compound boundary, lenition, and vowel-shortening checks.
type ResolvedElement struct {
	Input           string `json:"input"`
	ID              string `json:"id,omitempty"`
	Word            string `json:"word"`
	Language        string `json:"language,omitempty"`
	Speech          string `json:"speech,omitempty"`
	Gloss           string `json:"gloss,omitempty"`
	NasalStopOrigin bool   `json:"nasal_stop_origin,omitempty"`
}

// PhonotacticsReport is the structured deterministic validation result for a
// candidate Quenya or Sindarin coinage.
type PhonotacticsReport struct {
	Word             string            `json:"word"`
	Language         string            `json:"language"`
	Valid            bool              `json:"valid"`
	Syllables        string            `json:"syllables"`
	Stress           string            `json:"stress"`
	StressIndex      int               `json:"stress_index"`
	IPA              string            `json:"ipa"`
	KokoroPhonemes   string            `json:"kokoro_phonemes,omitempty"`
	Collisions       []Collision       `json:"collisions"`
	Violations       []Finding         `json:"violations"`
	Warnings         []Finding         `json:"warnings"`
	ResolvedElements []ResolvedElement `json:"resolved_elements,omitempty"`
}

var (
	circumflexVowels = runeSet("âêîôûŷ")
	quenyaFinalOK    = runeSet("tnrsl")

	// Permitted Classical Quenya initial 2-letter consonant digraphs/clusters.
	quenyaInitialClusters = stringSet(
		"qu", "ty", "ny", "hy", "hw", "hl", "hr", "ly", "ry", "py", "ps", "ts", "nw", "sw", "tw", "gw", "ng",
	)

	// Permitted Classical Quenya 3-letter orthographic medial clusters (mostly
	// valid 2-consonant clusters followed by a glide or containing unitary 'qu'/'hy'/'hw').
	quenyaMedial3OK = stringSet(
		"nqu", "lqu", "rqu", "squ",
		"nty", "ndy", "lty", "rty", "sty", "mby", "mpy", "ncy", "ngy", "ldy", "rdy", "lmy", "rmy",
		"tty", "ppy", "ccy", "nny", "lly", "rry", "ssy",
		"ngw", "ndw", "ldw", "rdw", "ntw", "ltw", "rtw", "stw", "ncw", "lcw", "rcw", "lmw", "rmw",
		"nhy", "lhy", "rhy", "lhw", "rhw", "nhw",
		"nct", "lct", "rct", "nst", "lst", "rst", "mpr", "ntr", "ncr", "str", "skr",
		"ndh", "ldh", "rdh",
	)

	// Quenya clusters exempt from long-vowel shortening before consonant clusters (rule 4125237087).
	quenyaLongClusterExempt = stringSet(
		"ty", "qu", "kw", "hy", "hw", "ny", "ly", "ry", "py", "hr", "hl",
	)

	// Sindarin soft mutation (lenition) initial consonant map.
	sindarinLenition = []struct {
		from string
		to   string
		rule string
	}{
		{"lh", "l", RuleSSoftMutation},
		{"rh", "r", RuleSSoftMutation},
		{"hw", "w", RuleSSoftMutation},
		{"gw", "w", RuleSSoftMutation},
		{"p", "b", RuleSVoicelessAfterVowel},
		{"t", "d", RuleSVoicelessAfterVowel},
		{"c", "g", RuleSVoicelessAfterVowel},
		{"b", "v", RuleSVoicedAfterVowel},
		{"d", "dh", RuleSVoicedAfterVowel},
		{"g", "", RuleSVoicedAfterVowel},
		{"m", "v", RuleSSoftMutation},
		{"s", "h", RuleSSoftMutation},
	}
)

// Check validates a candidate Quenya or Sindarin word against deterministic
// phonotactics, Appendix E prosody/IPA, and Eldamo lexicon headword collisions.
func Check(idx *index.Index, word string, language string, elements []string) (*PhonotacticsReport, error) {
	trimmed := strings.TrimSpace(word)
	if trimmed == "" {
		return nil, fmt.Errorf("word is required")
	}

	langGroup, ok := NormalizeLangGroup(language)
	if !ok || (langGroup != "q" && langGroup != "s") {
		return nil, fmt.Errorf("unsupported language %q for check_phonotactics (expected Quenya 'q'/'nq'/'quenya' or Sindarin 's'/'ns'/'sindarin')", language)
	}

	pros := AnalyzeText(trimmed, langGroup)
	report := &PhonotacticsReport{
		Word:           trimmed,
		Language:       langGroup,
		Syllables:      pros.Syllables,
		Stress:         pros.Stress,
		StressIndex:    pros.StressIndex,
		IPA:            pros.CanonicalPhonemes,
		KokoroPhonemes: pros.KokoroPhonemes,
		Collisions:     []Collision{},
		Violations:     []Finding{},
		Warnings:       []Finding{},
	}

	resolved := resolveElements(idx, elements, langGroup)
	if len(resolved) > 0 {
		report.ResolvedElements = resolved
	}

	if idx != nil {
		report.Collisions = findHeadwordCollisions(idx, trimmed, langGroup)
	}

	// Clean editorial marks while preserving internal hyphens for compound analysis.
	cleaned := strings.Trim(stripEditorialMarks(strings.ReplaceAll(trimmed, "’", "'")), "-")
	if cleaned == "" {
		return nil, fmt.Errorf("word %q contains no Elvish letters", word)
	}

	// Validate each whitespace/hyphen component independently, plus whole-word element boundary rules.
	tokens := splitWordComponents(cleaned)
	switch langGroup {
	case "q":
		for _, tok := range tokens {
			checkQuenyaComponent(idx, tok, report)
		}
		checkQuenyaElements(idx, cleaned, resolved, report)
	case "s":
		for _, tok := range tokens {
			checkSindarinComponent(idx, tok, report)
		}
		checkSindarinElements(idx, cleaned, resolved, report)
	}

	report.Valid = len(report.Violations) == 0
	return report, nil
}

func splitWordComponents(cleaned string) []string {
	var out []string
	for _, field := range strings.Fields(cleaned) {
		for _, part := range strings.Split(field, "-") {
			p := strings.TrimSpace(part)
			if p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

func newFinding(idx *index.Index, code, severity, msg, ruleID string) Finding {
	f := Finding{
		Code:     code,
		Severity: severity,
		Message:  msg,
		RuleID:   ruleID,
	}
	if idx != nil && ruleID != "" {
		if w, ok := idx.GetWord(ruleID); ok && w != nil {
			f.RuleTitle = w.Word
			f.RuleLang = w.Language
		}
	}
	return f
}

func (r *PhonotacticsReport) addViolation(idx *index.Index, code, msg, ruleID string) {
	for _, existing := range r.Violations {
		if existing.Code == code && existing.Message == msg {
			return
		}
	}
	r.Violations = append(r.Violations, newFinding(idx, code, "violation", msg, ruleID))
}

func (r *PhonotacticsReport) addWarning(idx *index.Index, code, msg, ruleID string) {
	for _, existing := range r.Warnings {
		if existing.Code == code && existing.Message == msg {
			return
		}
	}
	r.Warnings = append(r.Warnings, newFinding(idx, code, "warning", msg, ruleID))
}

func isLexicalSpeech(speech string) bool {
	s := strings.ToLower(strings.TrimSpace(speech))
	return s != "phonetic-rule" && s != "grammar" && s != "text"
}

func normalizeHeadwordForExact(s string) string {
	return strings.ToLower(strings.Trim(stripEditorialMarks(s), "- "))
}

func findHeadwordCollisions(idx *index.Index, candidate string, langGroup string) []Collision {
	exactTarget := normalizeHeadwordForExact(candidate)
	foldedTarget := index.FoldDiacritics(exactTarget)
	if foldedTarget == "" {
		return []Collision{}
	}

	var familyLangs map[string]bool
	if langGroup == "q" {
		familyLangs = map[string]bool{"q": true, "nq": true, "mq": true, "eq": true, "aq": true}
	} else {
		familyLangs = map[string]bool{"s": true, "ns": true, "n": true, "os": true, "on": true, "en": true}
	}

	// Use Trie prefix lookup on foldedTarget for sub-millisecond collision scanning.
	candIDs := idx.Trie.SearchPrefix(foldedTarget)
	seen := make(map[string]bool, len(candIDs))
	var out []Collision

	for _, id := range candIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		w, ok := idx.GetWord(id)
		if !ok || w == nil || !isLexicalSpeech(w.Speech) {
			continue
		}
		if !familyLangs[strings.ToLower(w.Language)] {
			continue
		}
		hwExact := normalizeHeadwordForExact(w.Word)
		hwFolded := index.FoldDiacritics(hwExact)
		if hwFolded != foldedTarget {
			continue
		}
		matchType := "diacritic_folded"
		if hwExact == exactTarget {
			matchType = "exact"
		}
		out = append(out, Collision{
			ID:        w.ID,
			Word:      w.Word,
			Language:  w.Language,
			Speech:    w.Speech,
			Gloss:     w.Gloss,
			Mark:      w.Mark,
			MatchType: matchType,
		})
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].MatchType != out[j].MatchType {
			return out[i].MatchType == "exact"
		}
		iPrimary := out[i].Language == langGroup || out[i].Language == "n"+langGroup
		jPrimary := out[j].Language == langGroup || out[j].Language == "n"+langGroup
		if iPrimary != jPrimary {
			return iPrimary
		}
		return out[i].ID < out[j].ID
	})

	if len(out) > 20 {
		out = out[:20]
	}
	if out == nil {
		return []Collision{}
	}
	return out
}

func resolveElements(idx *index.Index, elements []string, langGroup string) []ResolvedElement {
	if len(elements) == 0 {
		return nil
	}
	out := make([]ResolvedElement, 0, len(elements))
	for _, raw := range elements {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		el := ResolvedElement{Input: trimmed, Word: trimmed}
		if idx != nil {
			if w, ok := idx.GetWord(trimmed); ok && w != nil {
				el.ID = w.ID
				el.Word = w.Word
				el.Language = w.Language
				el.Speech = w.Speech
				el.Gloss = w.Gloss
				el.NasalStopOrigin = hasNasalStopOrigin(idx, w)
			} else {
				// Best-effort headword lookup in target language family.
				matches, err := idx.SearchWithOptions(trimmed, index.SearchOptions{
					Languages: []string{langGroup, "n" + langGroup},
					SearchIn:  "head",
				})
				if err == nil && len(matches) > 0 {
					folded := index.FoldDiacritics(normalizeHeadwordForExact(trimmed))
					for _, m := range matches {
						if m.Word != nil && index.FoldDiacritics(normalizeHeadwordForExact(m.Word.Word)) == folded {
							el.ID = m.Word.ID
							el.Word = m.Word.Word
							el.Language = m.Word.Language
							el.Speech = m.Word.Speech
							el.Gloss = m.Word.Gloss
							el.NasalStopOrigin = hasNasalStopOrigin(idx, m.Word)
							break
						}
					}
				}
			}
		}
		out = append(out, el)
	}
	return out
}

// hasNasalStopOrigin checks whether a Sindarin word derives from a Primitive
// Elvish initial nasalized stop (mb-, nd-, ŋg- / ng-), which blocks normal
// compound soft mutation (e.g., S. dôr < √NDOR -> Mordor, S. dûn < √NDŪ).
func hasNasalStopOrigin(idx *index.Index, w *index.FlatWord) bool {
	if w == nil {
		return false
	}
	checkText := func(s string) bool {
		low := strings.ToLower(strings.TrimSpace(s))
		for _, field := range strings.Fields(low) {
			clean := strings.TrimLeft(field, "√*✶ᴹᴱᴺˢᵖ⁻-()[]")
			if strings.HasPrefix(clean, "nd") || strings.HasPrefix(clean, "mb") ||
				strings.HasPrefix(clean, "ng") || strings.HasPrefix(clean, "ŋg") {
				return true
			}
		}
		return false
	}
	for _, p := range w.Precursors {
		if checkText(p) {
			return true
		}
	}
	for _, d := range w.Derivs {
		if checkText(d) {
			return true
		}
	}
	if idx != nil {
		for _, anc := range idx.GetDerivations(w.ID, "ancestors") {
			if checkText(anc.Word) {
				return true
			}
		}
	}
	return false
}

// consonantRuns returns all contiguous consonant runs along with their start/end
// rune indices in runes, respecting 'qu' as a consonant cluster and treating
// vowels per the language group.
type consonantRun struct {
	text  string
	start int
	end   int
}

func extractConsonantRuns(word string, langGroup string) ([]rune, []consonantRun) {
	vowels, _, _, _ := phoneticParams(langGroup)
	runes := []rune(strings.ToLower(word))
	n := len(runes)
	var runs []consonantRun

	i := 0
	for i < n {
		if !unicode.IsLetter(runes[i]) {
			i++
			continue
		}
		isCons := func(pos int) (bool, int) {
			if pos+1 < n && runes[pos] == 'q' && runes[pos+1] == 'u' {
				return true, 2
			}
			if pos == 0 && langGroup == "s" && runes[pos] == 'i' && pos+1 < n && nonIVowels[runes[pos+1]] {
				return true, 1
			}
			if runes[pos] == 'y' && pos+1 < n && (quenyaVowels[runes[pos+1]] || nonIVowels[runes[pos+1]]) && (langGroup == "q" || pos == 0) {
				return true, 1
			}
			if vowels[runes[pos]] {
				return false, 1
			}
			return true, 1
		}

		c, step := isCons(i)
		if !c {
			i += step
			continue
		}
		start := i
		i += step
		for i < n && unicode.IsLetter(runes[i]) {
			c2, step2 := isCons(i)
			if !c2 {
				break
			}
			i += step2
		}
		runs = append(runs, consonantRun{
			text:  string(runes[start:i]),
			start: start,
			end:   i,
		})
	}
	return runes, runs
}

func hasLongVowel(s string) bool {
	for _, r := range s {
		if longVowels[r] {
			return true
		}
	}
	return false
}

// --- Quenya Validator ---

func checkQuenyaComponent(idx *index.Index, token string, report *PhonotacticsReport) {
	low := strings.ToLower(token)
	runes, runs := extractConsonantRuns(low, "q")
	n := len(runes)
	if n == 0 {
		return
	}

	// Orthography sanity checks.
	if strings.ContainsRune(low, 'k') {
		report.addWarning(idx, "q_orthography_k",
			fmt.Sprintf("Quenya orthography conventionally writes 'c' (or 'qu' for /kw/) rather than 'k' in %q.", token),
			"")
	}
	if strings.Contains(low, "th") {
		report.addWarning(idx, "q_archaic_th",
			fmt.Sprintf("Digraph 'th' in %q reflects archaic/Vanyarin Quenya; in Third Age Exilic Quenya [θ] merged with [s].", token),
			RuleQThetaToS)
	}
	if strings.Contains(low, "dh") || strings.Contains(low, "ch") {
		report.addViolation(idx, "q_non_quenya_digraph",
			fmt.Sprintf("Digraph 'dh'/'ch' in %q is not valid in Classical Quenya orthography (use 'h' for [x] and 'r'/'l'/'d' reflexes).", token),
			"")
	}

	for _, run := range runs {
		c := run.text
		cRunes := []rune(c)
		isInitial := run.start == 0
		isFinal := run.end == n

		// 1. Final consonant filter (TaN-RuSeL: only -t, -n, -r, -s, -l).
		if isFinal {
			if len(cRunes) > 1 {
				report.addViolation(idx, "q_final_cluster",
					fmt.Sprintf("Illegal Quenya word-final consonant cluster '-%s' in %q: Classical Quenya reduces final clusters and allows only single -t, -n, -r, -s, -l (TaN-RuSeL).", c, token),
					RuleQFinalClusterReduced)
			} else if !quenyaFinalOK[cRunes[0]] {
				rule := RuleQFinalConsonantsDental
				if cRunes[0] == 'f' || cRunes[0] == 'v' || cRunes[0] == 'h' {
					rule = RuleQFinalSpirantsAltered
				}
				report.addViolation(idx, "q_final_consonant",
					fmt.Sprintf("Illegal Quenya word-final consonant '-%s' in %q: Classical Quenya only permits -t, -n, -r, -s, or -l (TaN-RuSeL).", c, token),
					rule)
			}
			continue
		}

		// 2. Initial consonant / cluster checks.
		if isInitial {
			if len(cRunes) == 1 {
				switch cRunes[0] {
				case 'b', 'd', 'g':
					report.addViolation(idx, "q_initial_voiced_stop",
						fmt.Sprintf("Bare initial voiced stop '%c-' in %q is illegal in Classical Quenya (primitive initial mb-/nd-/ŋg- reduced to m-/n-/ŋ-).", cRunes[0], token),
						RuleQInitNasalStop)
				}
			} else {
				switch {
				case strings.HasPrefix(c, "mb") || strings.HasPrefix(c, "nd") || strings.HasPrefix(c, "ng"):
					report.addViolation(idx, "q_initial_nasal_stop",
						fmt.Sprintf("Initial nasal+stop cluster '%s-' in %q reduced to a single nasal in Quenya.", c, token),
						RuleQInitNasalStop)
				case strings.HasPrefix(c, "sp") || strings.HasPrefix(c, "st") || strings.HasPrefix(c, "sk") || strings.HasPrefix(c, "sc"):
					report.addViolation(idx, "q_initial_s_stop",
						fmt.Sprintf("Initial cluster '%s-' in %q is illegal in Classical Quenya (primitive sp-/st-/sk- became voiceless spirants).", c, token),
						RuleQInitSStop)
				case strings.HasPrefix(c, "sm") || strings.HasPrefix(c, "sn") || strings.HasPrefix(c, "sr") || strings.HasPrefix(c, "sl"):
					report.addViolation(idx, "q_initial_s_continuant",
						fmt.Sprintf("Initial cluster '%s-' in %q is illegal in Classical Quenya (primitive s+continuant unvoiced and later voiced to a single consonant).", c, token),
						RuleQInitSContinuant)
				case !quenyaInitialClusters[c]:
					report.addViolation(idx, "q_initial_cluster",
						fmt.Sprintf("Illegal Quenya initial consonant cluster '%s-' in %q (Classical Quenya allows only single consonants or qu-/ty-/ny-/hy-/hw-/hl-/hr-/ly-/ry-).", c, token),
						"")
				}
			}
			continue
		}

		// 3. Medial consonant / cluster checks.
		if len(cRunes) == 1 {
			switch cRunes[0] {
			case 'b', 'd', 'g':
				report.addViolation(idx, "q_intervocalic_voiced_stop",
					fmt.Sprintf("Bare intervocalic voiced stop '-%c-' in %q is disallowed in Classical Quenya (voiced stops occur only in clusters mb, nd, ng, ld, rd, lb).", cRunes[0], token),
					"")
			}
		} else {
			// Check well-known Quenya medial sound-law shifts.
			if strings.Contains(c, "nm") {
				report.addViolation(idx, "q_cluster_nm",
					fmt.Sprintf("Medial cluster 'nm' in %q should shift to 'nw' in Quenya (e.g., *canma -> canwa).", token),
					RuleQNMToNW)
			}
			if strings.Contains(c, "sr") {
				report.addViolation(idx, "q_cluster_sr",
					fmt.Sprintf("Medial cluster 'sr' in %q is not retained in Quenya: [sr] assimilated to [ss] (or [rr] from voiced [zr]).", token),
					RuleQSRToSS)
			}
			if strings.Contains(c, "zm") || strings.Contains(c, "sm") {
				report.addWarning(idx, "q_cluster_sm_zm",
					fmt.Sprintf("Medial cluster '%s' in %q requires careful diachronic handling: primitive [zm] assimilated to [mm] in Ancient Quenya (or Ñoldorin [rm] where [z] > [r]).", c, token),
					RuleQZAssimilatedMN)
			}
			if strings.Contains(c, "rl") || strings.Contains(c, "lr") {
				report.addWarning(idx, "q_cluster_rl_lr",
					fmt.Sprintf("Medial cluster '%s' in %q normally assimilates to 'll' in Quenya.", c, token),
					RuleQRLToLL)
			}
			for _, badPair := range []string{"bd", "dg", "gb", "db", "gd", "bg"} {
				if strings.Contains(c, badPair) {
					report.addViolation(idx, "q_voiced_stop_cluster",
						fmt.Sprintf("Voiced stop cluster '%s' in %q is illegal in Quenya (voiced stop pairs unvoiced).", badPair, token),
						RuleQVoicedStopsUnvoiced)
				}
			}

			// 3+ consonant medial clusters (e.g., *rmb, *ryr, *lmb).
			if len(cRunes) >= 3 && !quenyaMedial3OK[c] {
				report.addViolation(idx, "q_illegal_medial_cluster",
					fmt.Sprintf("Illegal Quenya medial consonant cluster '-%s-' in %q (exceeds permitted Quenya medial clusters; check for vowel epenthesis or assimilation).", c, token),
					"")
			}

			// Long vowel before consonant cluster (V̄CC -> V̆CC, except V̄ty/V̄qu/V̄hy/V̄hw/V̄ny/V̄ly/V̄ry).
			if run.start > 0 && longVowels[runes[run.start-1]] && !quenyaLongClusterExempt[c] {
				report.addWarning(idx, "q_long_vowel_before_cluster",
					fmt.Sprintf("Long vowel '%c' before consonant cluster '%s' in %q: Quenya normally shortens long vowels before consonant clusters (except before ty, qu, hy, hw, ny, ly, ry).", runes[run.start-1], c, token),
					RuleQLongBeforeCluster)
			}
		}
	}

	// 4. Final compound / polysyllabic vowel shortening (e.g., *Eldamár -> Eldamar).
	syls, _ := Syllabify(token, "q")
	if len(syls) >= 2 {
		lastSyl := syls[len(syls)-1]
		if hasLongVowel(lastSyl.Nucleus) {
			rule := RuleQShortenedFinalSyls
			if lastSyl.Coda == "" {
				rule = RuleQFinalLongShortened
			}
			report.addWarning(idx, "q_final_vowel_shortening",
				fmt.Sprintf("Long vowel in final syllable '-%s' of polysyllabic Quenya word %q: long vowels in final syllables and final compound elements normally shorten (e.g., már -> -mar).", lastSyl.Text, token),
				rule)
		}
	}
}

func checkQuenyaElements(idx *index.Index, word string, elements []ResolvedElement, report *PhonotacticsReport) {
	if len(elements) < 2 {
		return
	}
	foldedWord := index.FoldDiacritics(strings.ToLower(word))
	for i := 0; i < len(elements)-1; i++ {
		prevClean := index.FoldDiacritics(normalizeHeadwordForExact(elements[i].Word))
		nextClean := index.FoldDiacritics(normalizeHeadwordForExact(elements[i+1].Word))
		if prevClean == "" || nextClean == "" {
			continue
		}
		seam := string(prevClean[len(prevClean)-1]) + string(nextClean[0])
		switch seam {
		case "nm":
			if !strings.Contains(foldedWord, "nw") {
				report.addWarning(idx, "q_element_seam_nm",
					fmt.Sprintf("Element boundary %s + %s creates n+m: Quenya shifts [nm] -> [nw].", elements[i].Word, elements[i+1].Word),
					RuleQNMToNW)
			}
		case "sr":
			if !strings.Contains(foldedWord, "ss") && !strings.Contains(foldedWord, "rr") {
				report.addWarning(idx, "q_element_seam_sr",
					fmt.Sprintf("Element boundary %s + %s creates s+r: Quenya assimilates [sr] -> [ss] (or [rr] via voiced [zr]).", elements[i].Word, elements[i+1].Word),
					RuleQSRToSS)
			}
		case "sm", "zm":
			if !strings.Contains(foldedWord, "mm") && !strings.Contains(foldedWord, "rm") {
				report.addWarning(idx, "q_element_seam_sm_zm",
					fmt.Sprintf("Element boundary %s + %s creates %s: check assimilation to [mm] (AQ [zm] > [mm]) vs Ñoldorin [rm] ([z] > [r]).", elements[i].Word, elements[i+1].Word, seam),
					RuleQZAssimilatedMN)
			}
		case "rl", "lr":
			if !strings.Contains(foldedWord, "ll") {
				report.addWarning(idx, "q_element_seam_rl_lr",
					fmt.Sprintf("Element boundary %s + %s creates %s: Quenya normally assimilates [rl]/[lr] -> [ll].", elements[i].Word, elements[i+1].Word, seam),
					RuleQRLToLL)
			}
		}
	}

	// Check if final element had a long vowel (e.g., már) that remained unshortened.
	lastEl := elements[len(elements)-1]
	lastElClean := normalizeHeadwordForExact(lastEl.Word)
	if hasLongVowel(lastElClean) && hasLongVowel(word) {
		syls, _ := Syllabify(word, "q")
		if len(syls) >= 2 && hasLongVowel(syls[len(syls)-1].Nucleus) {
			report.addWarning(idx, "q_compound_final_shortening",
				fmt.Sprintf("Final compound element %q carries a long vowel; Quenya compounds normally shorten long vowels in the final element (e.g., már -> -mar).", lastEl.Word),
				RuleQShortenedFinalSyls)
		}
	}
}

// --- Sindarin Validator ---

func checkSindarinComponent(idx *index.Index, token string, report *PhonotacticsReport) {
	low := strings.ToLower(token)
	runes, runs := extractConsonantRuns(low, "s")
	n := len(runes)
	if n == 0 {
		return
	}

	// 1. Non-Sindarin orthographic characters.
	if strings.Contains(low, "qu") || strings.ContainsRune(low, 'q') {
		report.addViolation(idx, "s_orthography_q",
			fmt.Sprintf("Letter 'q'/'qu' in %q is not used in Sindarin orthography (use 'c', 'cw', or 'gw').", token),
			"")
	}
	if strings.ContainsRune(low, 'k') {
		report.addWarning(idx, "s_orthography_k",
			fmt.Sprintf("Sindarin orthography writes 'c' rather than 'k' for /k/ in %q.", token),
			"")
	}
	if strings.ContainsAny(low, "xz") {
		report.addViolation(idx, "s_orthography_xz",
			fmt.Sprintf("Letters 'x' and 'z' in %q are not native to Sindarin orthography.", token),
			"")
	}

	syls, stressIdx := Syllabify(token, "s")

	// 2. Circumflex vowels in polysyllabic Sindarin words.
	if len(syls) >= 2 {
		for _, r := range runes {
			if circumflexVowels[r] {
				report.addWarning(idx, "s_polysyllabic_circumflex",
					fmt.Sprintf("Circumflex '%c' in polysyllabic Sindarin word %q: circumflex marks over-long vowels in stressed monosyllables; polysyllables use acute (á/é/í/ó/ú) or shorten (e.g., pêl -> pel-, rîdh -> -ridh, î -> í).", r, token),
					RuleSMonosyllableLong)
				break
			}
		}

		// Final syllable long vowel shortening in polysyllables.
		lastSyl := syls[len(syls)-1]
		if hasLongVowel(lastSyl.Nucleus) {
			report.addWarning(idx, "s_final_vowel_shortening",
				fmt.Sprintf("Long vowel in final syllable '-%s' of polysyllabic Sindarin word %q: final long vowels normally shorten in polysyllables (e.g., rîdh -> -ridh).", lastSyl.Text, token),
				RuleSLongFinalShortened)
		}

		// Unstressed non-final au/ae reduction reminder.
		for i, s := range syls {
			if i != stressIdx && i < len(syls)-1 && (s.Nucleus == "au" || s.Nucleus == "ae") {
				report.addWarning(idx, "s_polysyllabic_au_ae",
					fmt.Sprintf("Unstressed diphthong '%s' in polysyllabic Sindarin word %q: [au] and [ae] often reduced to [o] and [e] in polysyllables.", s.Nucleus, token),
					RuleSAuAePolysyllable)
			}
		}
	}

	// 3. Consonant cluster rules.
	for _, run := range runs {
		c := run.text
		cRunes := []rune(c)
		isInitial := run.start == 0
		isFinal := run.end == n

		if strings.Contains(c, "nm") {
			report.addViolation(idx, "s_cluster_nm",
				fmt.Sprintf("Cluster 'nm' in %q shifts to 'nw' in Sindarin.", token),
				RuleSNMToNW)
		}

		// Long vowel before consonant cluster (skip single unitary Sindarin digraphs like dh, th, ch, ph, lh, rh, hw, gw, ng).
		if !isInitial && run.start > 0 && longVowels[runes[run.start-1]] && len(cRunes) >= 2 && !isSingleConsonant(c, "s") && c != "ng" {
			report.addWarning(idx, "s_long_vowel_before_cluster",
				fmt.Sprintf("Long vowel '%c' before consonant cluster '%s' in %q: Sindarin generally shortens long vowels before clusters (note exceptions like Círdan < cair-).", runes[run.start-1], c, token),
				RuleSLongBeforeCluster)
		}

		// Uncommon 4+ consonant clusters.
		if !isInitial && !isFinal && len(cRunes) >= 4 && !strings.Contains(c, "dh") && !strings.Contains(c, "th") && !strings.Contains(c, "ch") && !strings.Contains(c, "ng") {
			report.addViolation(idx, "s_excessive_cluster",
				fmt.Sprintf("Medial consonant cluster '-%s-' in %q is excessively heavy for Sindarin phonotactics.", c, token),
				"")
		}
	}
}

func checkSindarinElements(idx *index.Index, word string, elements []ResolvedElement, report *PhonotacticsReport) {
	if len(elements) == 0 {
		return
	}
	lowWord := strings.ToLower(word)
	foldedWord := index.FoldDiacritics(lowWord)
	syls, _ := Syllabify(word, "s")
	isPolysyllabic := len(syls) >= 2

	// 1. Pre-tonic & polysyllabic vowel shortening reminders from element forms (cair -> cír-, pêl -> pel-, rîdh -> -ridh).
	if isPolysyllabic {
		for i, el := range elements {
			elClean := normalizeHeadwordForExact(el.Word)
			elFolded := index.FoldDiacritics(elClean)
			if i == 0 && strings.Contains(elFolded, "ai") && strings.HasPrefix(foldedWord, elFolded) {
				report.addWarning(idx, "s_pretonic_ai_shortening",
					fmt.Sprintf("First compound element %q retains 'ai' in %q: in Sindarin compounds, pre-tonic/polysyllabic 'ai' commonly shifts to 'í'/'i' (e.g., cair -> cír-/cir-).", el.Word, word),
					RuleSFinalIDiphthong)
			}
			for _, r := range elClean {
				if circumflexVowels[r] {
					if strings.Contains(lowWord, string(r)) {
						report.addWarning(idx, "s_element_circumflex_shortening",
							fmt.Sprintf("Element %q has circumflex '%c' which should shorten or shift to acute in polysyllabic compound %q (e.g., pêl -> pel-, rîdh -> -ridh, î -> í).", el.Word, r, word),
							RuleSIUShortPolysyllable)
					}
					break
				}
			}
		}
	}

	// 2. Lenition (soft mutation) & nasal-blocked exceptions at adjacent element boundaries.
	for i := 0; i < len(elements)-1; i++ {
		prevEl := elements[i]
		nextEl := elements[i+1]
		prevClean := index.FoldDiacritics(normalizeHeadwordForExact(prevEl.Word))
		nextClean := index.FoldDiacritics(normalizeHeadwordForExact(nextEl.Word))
		if prevClean == "" || nextClean == "" {
			continue
		}
		// Skip suffix elements starting with '-' (e.g., -ed, -ad) for initial-stop lenition checks.
		if strings.HasPrefix(strings.TrimSpace(nextEl.Word), "-") {
			continue
		}

		prevLast := prevClean[len(prevClean)-1]
		prevEndsNasal := prevLast == 'n' || prevLast == 'm' || strings.HasSuffix(prevClean, "ng")
		prevTriggersLenition := sindarinVowels[rune(prevLast)] || prevLast == 'r' || prevLast == 'l'

		for _, mut := range sindarinLenition {
			if !strings.HasPrefix(nextClean, mut.from) {
				continue
			}
			// Check nasal-blocked exception first (e.g., mor + ndor -> Mordor, cair + dûn < √NDŪ -> *círdúnad).
			if nextEl.NasalStopOrigin || prevEndsNasal {
				if mut.to != "" {
					overLenited := string(prevLast) + mut.to
					if strings.Contains(foldedWord, overLenited) {
						reason := fmt.Sprintf("previous element %q ends in a nasal", prevEl.Word)
						if nextEl.NasalStopOrigin {
							reason = fmt.Sprintf("%q derives from a primitive nasalized stop (mb-/nd-/ŋg-)", nextEl.Word)
						}
						report.addWarning(idx, "s_nasal_blocked_lenition",
							fmt.Sprintf("Possible over-lenition (%s -> %s) at %s + %s in %q: lenition is blocked because %s (cf. Mordor < mor + √NDOR, not *Mordhor).", mut.from, mut.to, prevEl.Word, nextEl.Word, word, reason),
							RuleSVoicedAfterNasal)
					}
				}
				break
			}

			// Standard compound soft mutation after vowel or liquid (r/l).
			if prevTriggersLenition {
				unlenitedSeam := string(prevLast) + mut.from
				lenitedSeam := string(prevLast) + mut.to
				// Check whether the candidate preserves the unlenited boundary.
				// Avoid false positives when mut.from == "d" and the word actually has "dh".
				hasUnlenited := strings.Contains(foldedWord, unlenitedSeam)
				if hasUnlenited && mut.from == "d" && strings.Contains(foldedWord, string(prevLast)+"dh") {
					hasUnlenited = false
				}
				if hasUnlenited && (mut.to == "" || !strings.Contains(foldedWord, lenitedSeam)) {
					rule := mut.rule
					if (prevLast == 'r' || prevLast == 'l') && (mut.from == "b" || mut.from == "d" || mut.from == "g") {
						rule = RuleSVoicedAfterLiquid
					}
					lenitedDesc := mut.to
					if lenitedDesc == "" {
						lenitedDesc = "ø (drops)"
					}
					report.addWarning(idx, "s_compound_lenition",
						fmt.Sprintf("Compound boundary %s + %s in %q may require Sindarin soft mutation (%s -> %s after '%c'; e.g., cirdant -> *círdhant).", prevEl.Word, nextEl.Word, word, mut.from, lenitedDesc, prevLast),
						rule)
				}
			}
			break
		}
	}

	// 3. Primary-verb vs derived A-stem gerund mismatch (-ed¹ vs -ad¹).
	for _, el := range elements {
		sp := strings.ToLower(strings.TrimSpace(el.Speech))
		if sp != "vb" && sp != "v" && !strings.HasPrefix(sp, "vb") {
			continue
		}
		elClean := index.FoldDiacritics(normalizeHeadwordForExact(el.Word))
		if elClean == "" {
			continue
		}
		isAStem := strings.HasSuffix(elClean, "a")
		if !isAStem && strings.HasSuffix(foldedWord, "ad") {
			report.addWarning(idx, "s_primary_verb_gerund",
				fmt.Sprintf("Primary/basic Sindarin verb %q paired with '-ad' in %q: basic (non-A-stem) verbs normally form their gerund with '-ed' (rule -ed¹, e.g., *círraged rather than *cirragad), whereas '-ad' belongs to derived A-stem verbs (-a).", el.Word, word),
				RuleSGerundEd)
		} else if isAStem && strings.HasSuffix(foldedWord, "ed") {
			report.addWarning(idx, "s_derived_verb_gerund",
				fmt.Sprintf("Derived A-stem Sindarin verb %q paired with '-ed' in %q: A-stem verbs (-a) normally form their gerund with '-ad' rather than '-ed'.", el.Word, word),
				RuleSGerundAd)
		}
	}
}
