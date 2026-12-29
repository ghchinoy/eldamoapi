// Package phonology implements deterministic, pure-Go metrical phonology
// (syllabification, syllable weight, primary stress, Appendix E IPA / Kokoro
// phoneme conversion) and Quenya/Sindarin phonotactic validation over the
// Eldamo lexicon index.
//
// Syllabification and stress rules are aligned with
// ~/projects/eldamo-app/internal/prosody/stress.go (cross-validated against
// Digital Tolkien Project's `arda` oracle), and canonical/Kokoro IPA rules are
// aligned with ~/projects/pronouncing-elvish/pronounce.py (Appendix E).
package phonology

import (
	"fmt"
	"strings"
	"unicode"
)

// Weight classifies the metrical weight of an Eldarin syllable.
type Weight string

const (
	WeightLight      Weight = "Light"
	WeightHeavy      Weight = "Heavy"
	WeightSuperheavy Weight = "Superheavy"
)

// Syllable represents a segmented syllable with onset, nucleus, coda, and weight.
type Syllable struct {
	Onset       string `json:"onset"`
	Nucleus     string `json:"nucleus"`
	Coda        string `json:"coda"`
	Text        string `json:"text"`
	Weight      Weight `json:"weight"`
	IsDiphthong bool   `json:"is_diphthong"`
	IsStressed  bool   `json:"is_stressed"`
}

// ComponentAnalysis holds prosodic and IPA analysis for a single stress domain
// (a simple word or one hyphenated compound component).
type ComponentAnalysis struct {
	Component         string     `json:"component"`
	Syllables         []Syllable `json:"syllables"`
	StressIndex       int        `json:"stress_index"`
	Formatted         string     `json:"formatted"`
	CanonicalPhonemes string     `json:"canonical_phonemes"`
	KokoroPhonemes    string     `json:"kokoro_phonemes"`
}

// WordAnalysis holds complete prosodic and IPA analysis for a single word token.
type WordAnalysis struct {
	Word              string              `json:"word"`
	Lang              string              `json:"lang"`
	LangGroup         string              `json:"lang_group"`
	Supported         bool                `json:"supported"`
	Formatted         string              `json:"formatted"`
	Stress            string              `json:"stress"`
	StressIndex       int                 `json:"stress_index"`
	CanonicalPhonemes string              `json:"canonical_phonemes"`
	KokoroPhonemes    string              `json:"kokoro_phonemes"`
	Components        []ComponentAnalysis `json:"components"`
}

// TextProsody summarizes prosody and Appendix E IPA for a word or multi-word phrase.
type TextProsody struct {
	Text              string         `json:"text"`
	LangGroup         string         `json:"lang_group"`
	Syllables         string         `json:"syllables"`
	Stress            string         `json:"stress"`
	StressIndex       int            `json:"stress_index"`
	CanonicalPhonemes string         `json:"canonical_phonemes"`
	KokoroPhonemes    string         `json:"kokoro_phonemes"`
	Words             []WordAnalysis `json:"words"`
}

var (
	quenyaVowels    = runeSet("aeiouáéíóúāēīōūäëïöü")
	sindarinVowels  = runeSet("aeiouyáéíóúýāēīōūâêîôûŷäëïöüÿ")
	primitiveVowels = runeSet("aeiouāēīōūăěĭŏŭ")
	longVowels      = runeSet("áéíóúýāēīōūâêîôûŷ")
	nonIVowels      = runeSet("aeouäëöüáéóúâêôûāēōū")

	quenyaDiphthongs    = stringSet("ai", "oi", "ui", "au", "eu", "iu")
	sindarinDiphthongs  = stringSet("ai", "ei", "ui", "au", "ae", "oe")
	primitiveDiphthongs = stringSet("ai", "ei", "oi", "ui", "au", "eu", "ou")

	universalSingleDigraphs = stringSet("th", "dh", "ch", "ph")
	codaDigraphs            = stringSet("th", "dh", "ch", "ph", "ng")
	unitaryByLang           = map[string]map[string]bool{
		"q": stringSet("qu", "hy", "hw"),
		"s": stringSet("th", "dh", "ch", "ph", "lh", "rh", "hw", "gw", "qu"),
		"p": stringSet("qu", "gw"),
	}

	commonDiphthongIPA = map[string]string{
		"ai": "aɪ",
		"ui": "uɪ",
		"au": "aʊ",
	}
	quenyaDiphthongIPA = map[string]string{
		"oi": "ɔɪ",
		"iu": "ju",
		"eu": "eʊ",
	}
	sindarinDiphthongIPA = map[string]string{
		"ae": "aɪ",
		"ei": "eɪ",
		"oe": "ɔɪ",
	}

	canonicalCharIPA = map[rune]string{
		'a': "a", 'ä': "a", 'ă': "a",
		'e': "ɛ", 'ë': "ɛ", 'ě': "ɛ",
		'i': "i", 'ï': "i", 'ĭ': "i",
		'o': "ɔ", 'ö': "ɔ", 'ŏ': "ɔ",
		'u': "u", 'ü': "u", 'ŭ': "u",
		'y': "y", 'ÿ': "y",
		'á': "aː", 'â': "aː", 'ā': "aː",
		'é': "eː", 'ê': "eː", 'ē': "eː",
		'í': "iː", 'î': "iː", 'ī': "iː",
		'ó': "oː", 'ô': "oː", 'ō': "oː",
		'ú': "uː", 'û': "uː", 'ū': "uː",
		'ý': "yː", 'ŷ': "yː",
		'c': "k",
		'g': "ɡ",
		'q': "k",
		'r': "r",
		'ð': "ð",
		'θ': "θ",
		'χ': "x",
		'ŋ': "ŋ",
	}
)

func runeSet(s string) map[rune]bool {
	m := make(map[rune]bool, len([]rune(s)))
	for _, r := range s {
		m[r] = true
	}
	return m
}

func stringSet(items ...string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, item := range items {
		m[item] = true
	}
	return m
}

// NormalizeLangGroup maps an Eldamo language code or name to "q", "s", or "p".
// Returns ("", false) when classical Eldarin Appendix E stress rules do not apply.
func NormalizeLangGroup(lang string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "q", "nq", "mq", "eq", "pq", "aq", "quenya", "neo-quenya", "quenya+neo":
		return "q", true
	case "s", "ns", "n", "on", "en", "os", "sindarin", "neo-sindarin", "sindarin+neo", "noldorin":
		return "s", true
	case "p", "np", "ep", "primitive", "primitive elvish":
		return "p", true
	default:
		return "", false
	}
}

func phoneticParams(lang string) (map[rune]bool, map[string]bool, string, bool) {
	group, ok := NormalizeLangGroup(lang)
	switch group {
	case "q":
		return quenyaVowels, quenyaDiphthongs, "q", true
	case "s":
		return sindarinVowels, sindarinDiphthongs, "s", true
	case "p":
		return primitiveVowels, primitiveDiphthongs, "p", true
	default:
		return sindarinVowels, sindarinDiphthongs, "", ok
	}
}

func isSingleConsonant(cluster string, langGroup string) bool {
	c := strings.ToLower(cluster)
	if universalSingleDigraphs[c] {
		return true
	}
	if set, ok := unitaryByLang[langGroup]; ok {
		return set[c]
	}
	return false
}

func splitConsonantCluster(cluster string, langGroup string) (string, string) {
	runes := []rune(cluster)
	n := len(runes)
	if n == 0 {
		return "", ""
	}
	if n == 1 {
		return "", cluster
	}
	if n == 2 && isSingleConsonant(cluster, langGroup) {
		return "", cluster
	}
	// Preserve leading single-phoneme digraphs in coda (e.g. Caradhras -> ca.radh.ras, Angband -> ang.band).
	if n >= 3 && codaDigraphs[strings.ToLower(string(runes[:2]))] {
		return string(runes[:2]), string(runes[2:])
	}
	// Preserve trailing unitary digraph in onset (e.g. Ecthelion -> ec.the.li.on, Alqualondë -> al.qua.lon.dë).
	if n >= 2 && isSingleConsonant(string(runes[n-2:]), langGroup) {
		return string(runes[:n-2]), string(runes[n-2:])
	}
	return string(runes[:1]), string(runes[1:])
}

func stripEditorialMarks(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune("√*?!†^#‽()[]{}.,;:\"'‘’“”¹²³⁴⁵⁶⁷⁸⁹⁰", r) {
			continue
		}
		if unicode.IsDigit(r) {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// Syllabify segments a single Eldarin word (without compound splitting) into
// Syllables with metrical weights and primary stress marked.
func Syllabify(word string, lang string) ([]Syllable, int) {
	vowels, diphthongs, langGroup, _ := phoneticParams(lang)
	if langGroup == "" {
		langGroup = "s"
	}

	cleaned := strings.ToLower(stripEditorialMarks(word))
	cleaned = strings.ReplaceAll(cleaned, "-", "")
	cleaned = strings.ReplaceAll(cleaned, " ", "")
	// Pre-process x -> ks for metrical weight (e.g. Helcaraxë -> hel.ca.rak.së)
	cleaned = strings.ReplaceAll(cleaned, "x", "ks")

	runes := []rune(cleaned)
	n := len(runes)
	if n == 0 {
		return nil, -1
	}

	type nucleusSpan struct {
		start       int
		end         int
		text        string
		isDiphthong bool
	}

	var nuclei []nucleusSpan
	for i := 0; i < n; {
		if i+1 < n && runes[i] == 'q' && runes[i+1] == 'u' {
			// Labiovelar digraph 'qu' (/kw/) is a consonant onset, not a vowel nucleus.
			i += 2
			continue
		}
		// Sindarin word-initial 'i' before a/e/o/u is consonantal /j/ (e.g., Ioreth -> IO.reth, Iarwain -> IAR.wain).
		if i == 0 && langGroup == "s" && runes[i] == 'i' && i+1 < n && nonIVowels[runes[i+1]] {
			i++
			continue
		}
		// Consonantal 'y' before a vowel (Quenya already excludes 'y' from vowels; handle word-initial y+V generally).
		if runes[i] == 'y' && i+1 < n && (quenyaVowels[runes[i+1]] || nonIVowels[runes[i+1]]) && (langGroup == "q" || i == 0) {
			i++
			continue
		}
		if i+1 < n {
			pair := string(runes[i : i+2])
			if diphthongs[pair] || (langGroup == "s" && i == n-2 && pair == "aw") {
				nuclei = append(nuclei, nucleusSpan{start: i, end: i + 2, text: pair, isDiphthong: true})
				i += 2
				continue
			}
		}
		if vowels[runes[i]] {
			nuclei = append(nuclei, nucleusSpan{start: i, end: i + 1, text: string(runes[i]), isDiphthong: false})
			i++
			continue
		}
		i++
	}

	if len(nuclei) == 0 {
		syl := Syllable{Onset: cleaned, Text: cleaned, Weight: WeightLight, IsStressed: true}
		return []Syllable{syl}, 0
	}

	onsets := make([]string, len(nuclei))
	codas := make([]string, len(nuclei))
	onsets[0] = string(runes[:nuclei[0].start])
	codas[len(nuclei)-1] = string(runes[nuclei[len(nuclei)-1].end:])

	for idx := 0; idx < len(nuclei)-1; idx++ {
		cluster := string(runes[nuclei[idx].end:nuclei[idx+1].start])
		codaCurr, onsetNext := splitConsonantCluster(cluster, langGroup)
		codas[idx] = codaCurr
		onsets[idx+1] = onsetNext
	}

	syllables := make([]Syllable, len(nuclei))
	for idx, nuc := range nuclei {
		syl := Syllable{
			Onset:       onsets[idx],
			Nucleus:     nuc.text,
			Coda:        codas[idx],
			Text:        onsets[idx] + nuc.text + codas[idx],
			IsDiphthong: nuc.isDiphthong,
		}
		syl.Weight = CalculateWeight(syl)
		syllables[idx] = syl
	}

	stressIdx := DetermineStressIndex(syllables)
	if stressIdx >= 0 && stressIdx < len(syllables) {
		syllables[stressIdx].IsStressed = true
	}
	return syllables, stressIdx
}

// CalculateWeight returns Light, Heavy, or Superheavy for a segmented syllable.
func CalculateWeight(syl Syllable) Weight {
	if syl.Nucleus == "" {
		return WeightLight
	}
	isLong := false
	for _, r := range syl.Nucleus {
		if longVowels[r] {
			isLong = true
			break
		}
	}
	hasCoda := len(syl.Coda) > 0
	switch {
	case (isLong || syl.IsDiphthong) && hasCoda:
		return WeightSuperheavy
	case isLong || syl.IsDiphthong || hasCoda:
		return WeightHeavy
	default:
		return WeightLight
	}
}

// DetermineStressIndex applies Tolkien Appendix E (classical Latin-like) stress placement.
func DetermineStressIndex(syllables []Syllable) int {
	n := len(syllables)
	if n == 0 {
		return -1
	}
	if n <= 2 {
		return 0
	}
	penultIdx := n - 2
	w := syllables[penultIdx].Weight
	if w == WeightHeavy || w == WeightSuperheavy {
		return penultIdx
	}
	return n - 3
}

func formatStressed(syllables []Syllable, stressIdx int, sep string) string {
	parts := make([]string, len(syllables))
	for i, s := range syllables {
		if i == stressIdx {
			parts[i] = strings.ToUpper(s.Text)
		} else {
			parts[i] = strings.ToLower(s.Text)
		}
	}
	return strings.Join(parts, sep)
}

func describeStress(syllables []Syllable, stressIdx int) string {
	n := len(syllables)
	if n == 0 || stressIdx < 0 || stressIdx >= n {
		return ""
	}
	stressed := strings.ToUpper(syllables[stressIdx].Text)
	switch {
	case n == 1:
		return fmt.Sprintf("monosyllable (%s)", stressed)
	case stressIdx == n-1:
		return fmt.Sprintf("ultima (%s)", stressed)
	case stressIdx == n-2:
		return fmt.Sprintf("penult (%s, %s)", stressed, strings.ToLower(string(syllables[stressIdx].Weight)))
	case stressIdx == n-3:
		return fmt.Sprintf("antepenult (%s, light penult)", stressed)
	default:
		return fmt.Sprintf("syllable %d (%s)", stressIdx+1, stressed)
	}
}

func mapNucleusIPA(nuc string, isDiphthong bool, langGroup string) string {
	if isDiphthong {
		if v, ok := commonDiphthongIPA[nuc]; ok {
			return v
		}
		if langGroup == "q" {
			if v, ok := quenyaDiphthongIPA[nuc]; ok {
				return v
			}
		} else {
			if v, ok := sindarinDiphthongIPA[nuc]; ok {
				return v
			}
			if nuc == "aw" {
				return "aʊ"
			}
		}
	}
	var b strings.Builder
	for _, r := range nuc {
		if mapped, ok := canonicalCharIPA[r]; ok {
			b.WriteString(mapped)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func mapConsonantsIPA(cluster string, langGroup string, isWordInitial bool, isWordFinal bool, isOnset bool, nextOnset string) string {
	if cluster == "" {
		return ""
	}
	runes := []rune(strings.ToLower(cluster))
	n := len(runes)
	var b strings.Builder

	for i := 0; i < n; {
		if i+1 < n {
			pair := string(runes[i : i+2])
			switch pair {
			case "qu":
				b.WriteString("kw")
				i += 2
				continue
			case "ph":
				b.WriteString("f")
				i += 2
				continue
			case "th":
				b.WriteString("θ")
				i += 2
				continue
			case "dh":
				b.WriteString("ð")
				i += 2
				continue
			case "ch":
				b.WriteString("x")
				i += 2
				continue
			case "hy":
				if isOnset {
					b.WriteString("ç")
					i += 2
					continue
				}
			case "hw":
				if isOnset && i == 0 {
					b.WriteString("ʍ")
					i += 2
					continue
				}
			case "lh":
				if isWordInitial && i == 0 {
					b.WriteString("l̥")
					i += 2
					continue
				}
			case "rh":
				if isWordInitial && i == 0 {
					b.WriteString("r̥")
					i += 2
					continue
				}
			case "ng":
				// Word-final or word-initial 'ng' is /ŋ/; medial 'ng' is /ŋɡ/.
				if (isWordFinal && i+2 == n) || (isWordInitial && i == 0) {
					b.WriteString("ŋ")
				} else {
					b.WriteString("ŋɡ")
				}
				i += 2
				continue
			}
		}

		r := runes[i]
		// Sindarin word-initial i+V onset -> /j/
		if isWordInitial && isOnset && i == 0 && r == 'i' && langGroup == "s" {
			b.WriteString("j")
			i++
			continue
		}
		// Consonantal 'y' in onset -> /j/
		if isOnset && r == 'y' {
			b.WriteString("j")
			i++
			continue
		}
		// Coda 'n' before velar onset ('g', 'c', 'k', 'q') -> /ŋ/ (e.g. Lhongant -> l̥ɔŋ.ɡant).
		if !isOnset && i == n-1 && r == 'n' && nextOnset != "" {
			nextFirst := []rune(strings.ToLower(nextOnset))[0]
			if nextFirst == 'g' || nextFirst == 'c' || nextFirst == 'k' || nextFirst == 'q' {
				b.WriteString("ŋ")
				i++
				continue
			}
		}
		// Sindarin word-final single -f -> /v/ (e.g. Fladrif, Nindalf; not -ff).
		if isWordFinal && !isOnset && i == n-1 && r == 'f' && langGroup != "q" && (i == 0 || runes[i-1] != 'f') {
			b.WriteString("v")
			i++
			continue
		}
		if mapped, ok := canonicalCharIPA[r]; ok {
			b.WriteString(mapped)
		} else {
			b.WriteRune(r)
		}
		i++
	}
	return b.String()
}

// SyllablesToCanonicalIPA converts segmented Syllables into canonical Tolkien
// Appendix E IPA (matching pronouncing-elvish's elvish_to_canonical_ipa).
func SyllablesToCanonicalIPA(syllables []Syllable, stressIdx int, langGroup string) string {
	if len(syllables) == 0 {
		return ""
	}
	var b strings.Builder
	total := len(syllables)
	for i, s := range syllables {
		if i == stressIdx {
			b.WriteString("ˈ")
		}
		nextOnset := ""
		if i+1 < total {
			nextOnset = syllables[i+1].Onset
		}
		b.WriteString(mapConsonantsIPA(s.Onset, langGroup, i == 0, false, true, ""))
		b.WriteString(mapNucleusIPA(s.Nucleus, s.IsDiphthong, langGroup))
		b.WriteString(mapConsonantsIPA(s.Coda, langGroup, false, i == total-1, false, nextOnset))
	}
	return b.String()
}

// AdaptIPAForKokoro adapts canonical Appendix E IPA to Kokoro's phoneme
// inventory (matching pronouncing-elvish's adapt_ipa_for_engine(..., "kokoro")).
func AdaptIPAForKokoro(canonical string) string {
	replacer := strings.NewReplacer(
		"l̥", "lh",
		"r̥", "ɾh",
		"ʍ", "hw",
		"χ", "x",
		"r", "ɾ",
	)
	return replacer.Replace(canonical)
}

// AnalyzeWord analyzes a single Eldarin word (splitting internal hyphens and
// apostrophe elisions into independent stress domains).
func AnalyzeWord(word string, lang string) WordAnalysis {
	group, supported := NormalizeLangGroup(lang)
	res := WordAnalysis{
		Word:        strings.TrimSpace(word),
		Lang:        strings.TrimSpace(lang),
		LangGroup:   group,
		Supported:   supported,
		StressIndex: -1,
	}
	if !supported {
		return res
	}

	// Treat apostrophe elisions (e.g. Aglar'ni) similarly to hyphenated components.
	normalized := strings.ReplaceAll(word, "’", "'")
	cleaned := strings.Trim(stripEditorialMarks(normalized), "-")
	if cleaned == "" {
		res.Supported = false
		return res
	}

	rawParts := strings.Split(cleaned, "-")
	var parts []string
	for _, p := range rawParts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	if len(parts) == 0 {
		res.Supported = false
		return res
	}

	formattedParts := make([]string, 0, len(parts))
	canonicalParts := make([]string, 0, len(parts))
	kokoroParts := make([]string, 0, len(parts))
	stressParts := make([]string, 0, len(parts))
	for _, part := range parts {
		syls, stressIdx := Syllabify(part, lang)
		if len(syls) == 0 {
			continue
		}
		fmtDot := formatStressed(syls, stressIdx, ".")
		canon := SyllablesToCanonicalIPA(syls, stressIdx, group)
		kokoro := AdaptIPAForKokoro(canon)
		res.Components = append(res.Components, ComponentAnalysis{
			Component:         part,
			Syllables:         syls,
			StressIndex:       stressIdx,
			Formatted:         fmtDot,
			CanonicalPhonemes: canon,
			KokoroPhonemes:    kokoro,
		})
		formattedParts = append(formattedParts, fmtDot)
		canonicalParts = append(canonicalParts, canon)
		kokoroParts = append(kokoroParts, kokoro)
		stressParts = append(stressParts, describeStress(syls, stressIdx))
	}
	if len(res.Components) == 0 {
		res.Supported = false
		return res
	}

	res.Formatted = strings.Join(formattedParts, "-")
	res.CanonicalPhonemes = strings.Join(canonicalParts, " ")
	res.KokoroPhonemes = strings.Join(kokoroParts, " ")
	res.Stress = strings.Join(stressParts, "; ")
	res.StressIndex = res.Components[0].StressIndex
	return res
}

// AnalyzeText analyzes a single word or multi-word Elvish phrase. When lang is
// empty, defaults to Sindarin/general Appendix E rules (matching pronouncing-elvish).
func AnalyzeText(text string, lang string) TextProsody {
	effectiveLang := strings.TrimSpace(lang)
	if effectiveLang == "" {
		effectiveLang = "s"
	}
	group, ok := NormalizeLangGroup(effectiveLang)
	if !ok {
		group = "s"
		effectiveLang = "s"
	}

	fields := strings.Fields(strings.TrimSpace(text))
	out := TextProsody{
		Text:        strings.TrimSpace(text),
		LangGroup:   group,
		StressIndex: -1,
	}
	if len(fields) == 0 {
		return out
	}

	sylParts := make([]string, 0, len(fields))
	canonParts := make([]string, 0, len(fields))
	kokoroParts := make([]string, 0, len(fields))
	stressParts := make([]string, 0, len(fields))

	for _, tok := range fields {
		a := AnalyzeWord(tok, effectiveLang)
		if !a.Supported || len(a.Components) == 0 {
			continue
		}
		out.Words = append(out.Words, a)
		sylParts = append(sylParts, a.Formatted)
		canonParts = append(canonParts, a.CanonicalPhonemes)
		kokoroParts = append(kokoroParts, a.KokoroPhonemes)
		if len(fields) == 1 {
			stressParts = append(stressParts, a.Stress)
		} else {
			stressParts = append(stressParts, fmt.Sprintf("%s: %s", a.Word, a.Stress))
		}
	}

	out.Syllables = strings.Join(sylParts, " ")
	out.CanonicalPhonemes = strings.Join(canonParts, " ")
	out.KokoroPhonemes = strings.Join(kokoroParts, " ")
	out.Stress = strings.Join(stressParts, "; ")
	if len(out.Words) > 0 {
		out.StressIndex = out.Words[0].StressIndex
	}
	return out
}
