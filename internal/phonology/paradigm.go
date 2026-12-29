package phonology

import (
	"fmt"
	"sort"
	"strings"

	"github.com/ghchinoy/eldamoapi/index"
)

// ParadigmOptions configures get_morphological_paradigm for either an attested
// Eldamo page-ID or an unattested candidate coinage.
type ParadigmOptions struct {
	ID       string // Optional Eldamo page-ID
	Word     string // Optional headword or candidate coinage (when ID is omitted)
	Language string // Optional language code/name ('q'/'nq'/'quenya', 's'/'ns'/'sindarin')
	Speech   string // Optional POS ('n'/'noun', 'vb'/'verb'); inferred from entry or trailing '-'
	Stem     string // Optional explicit oblique stem (e.g., "restond-")
}

// PredictedForm holds a single deterministic inflectional prediction paired
// with its grammatical rule explanation and optional Eldamo rule/suffix ID.
type PredictedForm struct {
	Form   string `json:"form"`
	Value  string `json:"value"`
	Rule   string `json:"rule"`
	RuleID string `json:"rule_id,omitempty"`
	Note   string `json:"note,omitempty"`
}

// MorphologicalParadigm combines attested Eldamo inflections & stems with
// deterministic Quenya/Sindarin inflectional predictions and guidance.
type MorphologicalParadigm struct {
	Found               bool               `json:"found"`
	ID                  string             `json:"id,omitempty"`
	Word                string             `json:"word"`
	Language            string             `json:"language"`
	Speech              string             `json:"speech"`
	Gloss               string             `json:"gloss,omitempty"`
	Stem                string             `json:"stem,omitempty"`
	VerbClass           string             `json:"verb_class,omitempty"`
	TotalAttested       int                `json:"total_attested"`
	AttestedInflections []index.Inflection `json:"attested_inflections"`
	PredictedForms      []PredictedForm    `json:"predicted_forms"`
	Guidance            []string           `json:"guidance"`
}

const maxReturnedAttestedInflections = 30

var (
	quenyaLengthen = map[rune]rune{
		'a': 'á', 'e': 'é', 'i': 'í', 'o': 'ó', 'u': 'ú',
	}
	sindarinCircumflex = map[rune]rune{
		'a': 'â', 'e': 'ê', 'i': 'î', 'o': 'ô', 'u': 'û', 'y': 'ŷ',
	}
	priorityInflectForms = map[string]int{
		"plural":             100,
		"class-plural":       95,
		"dual":               90,
		"partitive-plural":   85,
		"genitive":           80,
		"gerund":             100,
		"infinitive":         95,
		"present":            90,
		"present 3rd-sg":     90,
		"past":               88,
		"passive-participle": 85,
		"active-participle":  84,
		"imperative":         80,
		"soft-mutation":      75,
		"nasal-mutation":     70,
		"suffix":             60,
	}
)

// BuildParadigm returns attested Eldamo stems/inflections alongside
// deterministic Quenya/Sindarin paradigm forms (plurals, oblique stems,
// lenition, verb-class gerunds and participles).
func BuildParadigm(idx *index.Index, opts ParadigmOptions) (*MorphologicalParadigm, error) {
	id := strings.TrimSpace(opts.ID)
	word := strings.TrimSpace(opts.Word)
	langRaw := strings.TrimSpace(opts.Language)
	speechRaw := strings.TrimSpace(opts.Speech)
	stemOverride := strings.TrimSpace(opts.Stem)

	var entry *index.FlatWord
	if id != "" && idx != nil {
		if w, ok := idx.GetWord(id); ok && w != nil {
			entry = w
		} else {
			return &MorphologicalParadigm{
				Found:               false,
				ID:                  id,
				AttestedInflections: []index.Inflection{},
				PredictedForms:      []PredictedForm{},
				Guidance:            []string{fmt.Sprintf("Word with ID %q not found in Eldamo index.", id)},
			}, nil
		}
	} else if word != "" && idx != nil {
		// Best-effort lookup by headword if language is supplied (or across Q/S).
		var langs []string
		if langRaw != "" {
			resolved, _ := idx.ResolveLanguages(langRaw, true)
			langs = resolved
		}
		matches, err := idx.SearchWithOptions(word, index.SearchOptions{
			Languages: langs,
			Speech:    index.NormalizeSpeech(speechRaw),
			SearchIn:  "head",
		})
		if err == nil {
			targetFolded := index.FoldDiacritics(normalizeHeadwordForExact(word))
			for _, m := range matches {
				if m.Word == nil || !isLexicalSpeech(m.Word.Speech) {
					continue
				}
				if index.FoldDiacritics(normalizeHeadwordForExact(m.Word.Word)) == targetFolded {
					entry = m.Word
					break
				}
			}
		}
	}

	if entry == nil && word == "" {
		return nil, fmt.Errorf("either 'id' or 'word' is required")
	}

	res := &MorphologicalParadigm{
		Found:               entry != nil,
		AttestedInflections: []index.Inflection{},
		PredictedForms:      []PredictedForm{},
		Guidance:            []string{},
	}

	if entry != nil {
		res.ID = entry.ID
		res.Word = entry.Word
		res.Language = entry.Language
		res.Speech = entry.Speech
		res.Gloss = entry.Gloss
		res.Stem = entry.Stem
		res.TotalAttested = len(entry.Inflections)
		res.AttestedInflections = selectPriorityInflections(entry.Inflections, maxReturnedAttestedInflections)
	} else {
		res.Word = word
		res.Language = langRaw
		res.Speech = index.NormalizeSpeech(speechRaw)
	}

	if stemOverride != "" {
		res.Stem = stemOverride
	}
	if res.Language == "" {
		return nil, fmt.Errorf("language is required when 'word' is not an attested Eldamo entry")
	}

	langGroup, ok := NormalizeLangGroup(res.Language)
	if !ok || (langGroup != "q" && langGroup != "s") {
		// Still return attested Eldamo inflections for Telerin/Adûnaic/Primitive entries,
		// noting deterministic paradigm rules only cover Quenya & Sindarin.
		if entry != nil {
			res.Guidance = append(res.Guidance,
				fmt.Sprintf("Returning %d attested Eldamo inflection(s) for language %q; deterministic paradigm prediction currently targets Quenya and Sindarin.", res.TotalAttested, res.Language))
			return res, nil
		}
		return nil, fmt.Errorf("unsupported language %q for morphological paradigm (expected Quenya or Sindarin, or an attested Eldamo page-ID)", res.Language)
	}

	// Infer POS if caller passed an unattested candidate without speech.
	if res.Speech == "" {
		if strings.HasSuffix(strings.TrimSpace(res.Word), "-") {
			res.Speech = "vb"
		} else {
			res.Speech = "n"
		}
	}

	kind := classifyPOS(res.Speech)
	switch {
	case langGroup == "q" && kind == "noun":
		buildQuenyaNounParadigm(res)
	case langGroup == "q" && kind == "verb":
		buildQuenyaVerbParadigm(res)
	case langGroup == "s" && kind == "noun":
		buildSindarinNounParadigm(idx, entry, res)
	case langGroup == "s" && kind == "verb":
		buildSindarinVerbParadigm(res)
	default:
		res.Guidance = append(res.Guidance,
			fmt.Sprintf("Speech class %q has no dedicated inflection table; showing %d attested Eldamo inflection(s).", res.Speech, res.TotalAttested))
	}

	return res, nil
}

func classifyPOS(speech string) string {
	s := strings.ToLower(strings.TrimSpace(speech))
	switch {
	case s == "vb" || s == "v" || strings.HasPrefix(s, "vb"):
		return "verb"
	case s == "n" || s == "noun" || strings.Contains(s, "name") || strings.Contains(s, "noun"):
		return "noun"
	default:
		return "other"
	}
}

func selectPriorityInflections(all []index.Inflection, limit int) []index.Inflection {
	if len(all) == 0 {
		return []index.Inflection{}
	}
	cp := make([]index.Inflection, len(all))
	copy(cp, all)
	sort.SliceStable(cp, func(i, j int) bool {
		pi := inflectionPriority(cp[i].Form)
		pj := inflectionPriority(cp[j].Form)
		if pi != pj {
			return pi > pj
		}
		return cp[i].Form < cp[j].Form
	})
	if len(cp) > limit {
		cp = cp[:limit]
	}
	return cp
}

func inflectionPriority(form string) int {
	low := strings.ToLower(strings.TrimSpace(form))
	if p, ok := priorityInflectForms[low]; ok {
		return p
	}
	for k, p := range priorityInflectForms {
		if strings.HasPrefix(low, k) {
			return p - 5
		}
	}
	return 10
}

func cleanBaseWord(w string) string {
	s := strings.TrimSpace(stripEditorialMarks(w))
	return strings.Trim(s, "-")
}

func cleanStem(stem string) string {
	s := strings.TrimSpace(stripEditorialMarks(stem))
	return strings.Trim(s, "-")
}

func findAttestedForm(infs []index.Inflection, formName string) (index.Inflection, bool) {
	target := strings.ToLower(formName)
	for _, inf := range infs {
		if strings.ToLower(strings.TrimSpace(inf.Form)) == target {
			return inf, true
		}
	}
	return index.Inflection{}, false
}

// --- Quenya Nouns ---

func buildQuenyaNounParadigm(res *MorphologicalParadigm) {
	base := cleanBaseWord(res.Word)
	lowBase := strings.ToLower(base)
	if lowBase == "" {
		return
	}

	stem := cleanStem(res.Stem)
	if stem != "" {
		res.PredictedForms = append(res.PredictedForms, PredictedForm{
			Form:  "oblique-stem",
			Value: stem + "-",
			Rule:  "Explicit oblique/inflectional stem used before case and plural endings.",
		})
	} else if strings.HasSuffix(lowBase, "on") && len([]rune(lowBase)) >= 4 {
		res.Guidance = append(res.Guidance,
			"Quenya nouns in -on from primitive *-ondō / *-ont- often take an oblique stem in -ond- or -ont- (e.g., andon → andond-/andondi, oron → oront-/oronti, reston → restond-/restondi); pass stem='...' if your compound derives from a -nd-/-nt- suffix.")
	}

	infBase := lowBase
	if stem != "" {
		infBase = strings.ToLower(stem)
	}
	runes := []rune(infBase)
	last := runes[len(runes)-1]

	// Plural
	var plural, pluralRule string
	switch {
	case stem != "" && !quenyaVowels[last]:
		plural = infBase + "i"
		pluralRule = "Consonant oblique stem takes -i plural (e.g., andond- → andondi, restond- → restondi)."
	case strings.HasSuffix(infBase, "ië") || strings.HasSuffix(infBase, "ie"):
		plural = string(runes[:len(runes)-1]) + "er"
		pluralRule = "Nouns in -ië form nominative plural in -ier to avoid -ii."
	case last == 'ë' || last == 'e':
		plural = string(runes[:len(runes)-1]) + "i"
		pluralRule = "Nouns in -ë replace final -ë with -i in the nominative plural (e.g., lassë → lassi)."
	case quenyaVowels[last]:
		plural = infBase + "r"
		pluralRule = "Vowel-final nouns (-a, -o, -u, -i) take -r plural (e.g., cirya → ciryar, calma → calmar)."
	default:
		plural = infBase + "i"
		pluralRule = "Consonant-final nouns take -i plural (e.g., elen → eleni)."
	}
	res.PredictedForms = append(res.PredictedForms, PredictedForm{
		Form:  "plural",
		Value: plural,
		Rule:  pluralRule,
	})

	// Dual
	var dual, dualRule string
	if last == 't' || last == 'd' {
		dual = infBase + "u"
		dualRule = "Stems ending in dental stop -t/-d take -u dual (e.g., alda/aldu)."
	} else if !quenyaVowels[last] {
		dual = infBase + "et"
		dualRule = "Consonant stems add epenthetic -e- before dual -t (or -u for natural pairs)."
	} else {
		dual = infBase + "t"
		dualRule = "Vowel-final nouns take -t dual (e.g., cirya → ciryat)."
	}
	res.PredictedForms = append(res.PredictedForms, PredictedForm{
		Form:  "dual",
		Value: dual,
		Rule:  dualRule,
	})

	// Partitive plural
	var partPl string
	switch {
	case last == 'n':
		partPl = string(runes[:len(runes)-1]) + "lli"
	case last == 'r':
		partPl = string(runes[:len(runes)-1]) + "lli"
	case last == 's':
		partPl = infBase + "eli"
	case !quenyaVowels[last]:
		partPl = infBase + "eli"
	default:
		partPl = infBase + "li"
	}
	res.PredictedForms = append(res.PredictedForms, PredictedForm{
		Form:  "partitive-plural",
		Value: partPl,
		Rule:  "Partitive plural adds -li (with nl/rl → ll assimilation or -e- epenthesis after consonants).",
	})

	// Genitive
	var gen string
	if last == 'a' {
		gen = string(runes[:len(runes)-1]) + "o"
	} else {
		gen = infBase + "o"
	}
	res.PredictedForms = append(res.PredictedForms, PredictedForm{
		Form:  "genitive",
		Value: gen,
		Rule:  "Genitive singular adds -o (displacing final -a: cirya → ciryo, calma → calmo).",
	})
}

// --- Quenya Verbs ---

func lengthenFirstVowelQuenya(s string) string {
	runes := []rune(s)
	for i, r := range runes {
		if l, ok := quenyaLengthen[r]; ok {
			runes[i] = l
			return string(runes)
		}
		if longVowels[r] {
			return s
		}
	}
	return s
}

func buildQuenyaVerbParadigm(res *MorphologicalParadigm) {
	base := strings.ToLower(cleanBaseWord(res.Word))
	if base == "" {
		return
	}
	isAStem := strings.HasSuffix(base, "a") || strings.HasSuffix(base, "ya") || strings.HasSuffix(base, "ta")
	if isAStem {
		res.VerbClass = "derived_a_stem"
		stemNoA := strings.TrimSuffix(base, "a")
		res.PredictedForms = append(res.PredictedForms,
			PredictedForm{Form: "aorist / infinitive", Value: base, Rule: "A-stem verbs keep final -a in the aorist and infinitive."},
			PredictedForm{Form: "present", Value: stemNoA + "ëa", Rule: "A-stem present shifts final -a → -ëa (or lengthens stem vowel in some late paradigms)."},
			PredictedForm{Form: "past", Value: base + "në", Rule: "Weak/derived A-stem verbs form past tense in -në (e.g., lanta- → lantanë)."},
			PredictedForm{Form: "gerund", Value: stemNoA + "ië", Rule: "Verbal noun/gerund in -ië (replacing stem-final -a)."},
			PredictedForm{Form: "active-participle", Value: base + "la", Rule: "Active participle in -la (e.g., lanta- → lantala)."},
			PredictedForm{Form: "passive-participle", Value: base + "ina", Rule: "Derived A-stem passive participle in -ina / -na (e.g., lanta- → lantaina)."},
		)
		res.Guidance = append(res.Guidance,
			fmt.Sprintf("Quenya derived A-stem verb (%s-): forms weak past in -në and passive participle in -ina/-na.", base))
	} else {
		res.VerbClass = "primary_basic"
		longStem := lengthenFirstVowelQuenya(base)
		res.PredictedForms = append(res.PredictedForms,
			PredictedForm{Form: "aorist / infinitive", Value: base + "ë", Rule: "Primary (basic) consonant-stem verbs take -ë in aorist/infinitive (connecting vowel -i- before suffixes)."},
			PredictedForm{Form: "present", Value: longStem + "a", Rule: "Primary verbs lengthen the stem vowel and add -a in the present (e.g., car- → cára, rac- → ráca)."},
			PredictedForm{Form: "gerund", Value: base + "ië", Rule: "Primary verb gerund adds -ië (e.g., car- → carië)."},
			PredictedForm{Form: "active-participle", Value: base + "ala", Rule: "Primary verb active participle adds -ala (e.g., car- → carala)."},
			PredictedForm{Form: "passive-participle", Value: longStem + "ina", Rule: "Primary consonant-stem passive participle lengthens the root vowel and adds -ina (e.g., rac- → rácina / attested rákina)."},
		)
		if att, ok := findAttestedForm(res.AttestedInflections, "passive-participle"); ok {
			res.Guidance = append(res.Guidance,
				fmt.Sprintf("Attested passive participle %q (%s) confirms primary-verb lengthened -ina pattern.", att.Word, att.Source))
		} else {
			res.Guidance = append(res.Guidance,
				fmt.Sprintf("Quenya primary consonant-stem verb (%s-): check for nasal-infix past (e.g., rac- → *rancë) and lengthened passive participle (%sina).", base, longStem))
		}
	}
}

// --- Sindarin Nouns ---

// sindarinIAffectionPlural computes a deterministic Sindarin i-affection plural
// per Tolkien's late Sindarin vowel-fronting rules.
func sindarinIAffectionPlural(word string) string {
	syls, _ := Syllabify(word, "s")
	if len(syls) == 0 {
		return word
	}
	var b strings.Builder
	lastIdx := len(syls) - 1
	for i, s := range syls {
		b.WriteString(s.Onset)
		nuc := s.Nucleus
		isFinal := i == lastIdx
		switch nuc {
		case "a":
			if isFinal && (len([]rune(s.Coda)) == 1 || isSingleConsonant(s.Coda, "s")) {
				b.WriteString("ai")
			} else {
				b.WriteString("e")
			}
		case "á", "â":
			if isFinal {
				b.WriteString("ai")
			} else {
				b.WriteString("e")
			}
		case "o":
			if isFinal {
				b.WriteString("y")
			} else {
				b.WriteString("e")
			}
		case "ó", "ô":
			if isFinal {
				b.WriteString("ŷ")
			} else {
				b.WriteString("e")
			}
		case "u":
			b.WriteString("y")
		case "ú", "û":
			if isFinal {
				b.WriteString("ui")
			} else {
				b.WriteString(nuc)
			}
		case "e":
			if isFinal && len(syls) == 1 {
				b.WriteString("î")
			} else {
				b.WriteString("i")
			}
		case "é", "ê":
			b.WriteString("î")
		case "ai":
			b.WriteString("î")
		case "au":
			b.WriteString("oe")
		case "io":
			b.WriteString("y")
		default:
			b.WriteString(nuc)
		}
		b.WriteString(s.Coda)
	}
	return b.String()
}

func sindarinClassPlural(word string) string {
	low := strings.ToLower(word)
	if low == "cair" {
		return "ciriath"
	}
	// Pre-tonic ai -> i before -ath/-iath in monosyllables like cair -> ciriath.
	if strings.Contains(low, "ai") {
		reduced := strings.Replace(low, "ai", "i", 1)
		return reduced + "ath"
	}
	// Shorten circumflex before polysyllabic -ath suffix (pêl -> pelath, rîdh -> ridhath).
	replacer := strings.NewReplacer("â", "a", "ê", "e", "î", "i", "ô", "o", "û", "u", "ŷ", "y")
	shortened := replacer.Replace(low)
	return shortened + "ath"
}

func sindarinLenitedWord(word string, nasalBlocked bool) (string, string) {
	low := strings.ToLower(word)
	if nasalBlocked {
		return low, "Initial consonant derives from a primitive nasalized stop (mb-/nd-/ŋg-): soft mutation is blocked in compounds (cf. Mordor < mor + √NDOR)."
	}
	for _, mut := range sindarinLenition {
		if strings.HasPrefix(low, mut.from) {
			rest := strings.TrimPrefix(low, mut.from)
			if mut.to == "" {
				return rest, fmt.Sprintf("Soft mutation drops initial '%s-' → '%s'.", mut.from, rest)
			}
			return mut.to + rest, fmt.Sprintf("Soft mutation shifts initial '%s-' → '%s-'.", mut.from, mut.to)
		}
	}
	return low, "Initial sound does not undergo Sindarin soft mutation."
}

func buildSindarinNounParadigm(idx *index.Index, entry *index.FlatWord, res *MorphologicalParadigm) {
	base := strings.ToLower(cleanBaseWord(res.Word))
	if base == "" {
		return
	}

	pluralVal := sindarinIAffectionPlural(base)
	pluralNote := "Deterministic Sindarin i-affection plural."
	if att, ok := findAttestedForm(res.AttestedInflections, "plural"); ok {
		pluralVal = att.Word
		pluralNote = fmt.Sprintf("Attested in Eldamo (%s).", att.Source)
	}
	res.PredictedForms = append(res.PredictedForms, PredictedForm{
		Form:  "plural",
		Value: pluralVal,
		Rule:  "Sindarin i-affection plural (final a→ai, o→y, u→y, ú/û→ui, ai→î, e→i/î; non-final a/o→e, ú/û preserved).",
		Note:  pluralNote,
	})

	classPl := sindarinClassPlural(base)
	classNote := ""
	if base == "cair" {
		classNote = "Attested class plural ciriath (< *kiryā + -ath) preserves primitive -i- stem."
	}
	res.PredictedForms = append(res.PredictedForms, PredictedForm{
		Form:   "class-plural",
		Value:  classPl,
		Rule:   "Collective/class plural suffix -ath (with circumflex/diphthong shortening in polysyllables).",
		RuleID: RuleSIUShortPolysyllable,
		Note:   classNote,
	})

	nasalBlocked := hasNasalStopOrigin(idx, entry)
	lenited, lenRule := sindarinLenitedWord(base, nasalBlocked)
	lenRuleID := RuleSSoftMutation
	if nasalBlocked {
		lenRuleID = RuleSVoicedAfterNasal
	}
	res.PredictedForms = append(res.PredictedForms, PredictedForm{
		Form:   "soft-mutation",
		Value:  lenited,
		Rule:   lenRule,
		RuleID: lenRuleID,
	})
}

// --- Sindarin Verbs ---

func lengthenSindarinStem(s string) string {
	runes := []rune(s)
	for i := len(runes) - 1; i >= 0; i-- {
		if c, ok := sindarinCircumflex[runes[i]]; ok {
			runes[i] = c
			return string(runes)
		}
		if longVowels[runes[i]] {
			return s
		}
	}
	return s
}

func buildSindarinVerbParadigm(res *MorphologicalParadigm) {
	base := strings.ToLower(cleanBaseWord(res.Word))
	if base == "" {
		return
	}
	isAStem := strings.HasSuffix(base, "a")
	if isAStem {
		res.VerbClass = "derived_a_stem"
		stemNoA := strings.TrimSuffix(base, "a")
		gerund := stemNoA + "ad"
		gerundNote := ""
		if att, ok := findAttestedForm(res.AttestedInflections, "gerund"); ok {
			gerund = att.Word
			gerundNote = fmt.Sprintf("Attested in Eldamo (%s).", att.Source)
		}
		res.PredictedForms = append(res.PredictedForms,
			PredictedForm{
				Form:   "gerund",
				Value:  gerund,
				Rule:   "Derived Sindarin A-stem (-a-) verbs form their gerund with -ad (e.g., ortha- → orthad).",
				RuleID: RuleSGerundAd,
				Note:   gerundNote,
			},
			PredictedForm{Form: "present 3rd-sg", Value: base, Rule: "A-stem verbs use the bare -a stem in 3rd-sg present."},
			PredictedForm{Form: "past", Value: stemNoA + "ant", Rule: "Derived A-stem verbs form past tense in -ant (e.g., ortha- → orthant)."},
			PredictedForm{Form: "active-participle", Value: stemNoA + "ol", Rule: "Derived A-stem active participle in -ol (e.g., orthol)."},
			PredictedForm{Form: "passive-participle", Value: stemNoA + "annen", Rule: "Derived A-stem passive participle in -annen (e.g., orthannen)."},
			PredictedForm{Form: "imperative", Value: stemNoA + "o", Rule: "Imperative replaces final -a with -o (e.g., ortho)."},
		)
		res.Guidance = append(res.Guidance,
			fmt.Sprintf("Sindarin derived A-stem verb (%s-): takes gerund -ad (%s), NOT primary-verb -ed¹.", base, gerund))
	} else {
		res.VerbClass = "primary_basic"
		gerund := base + "ed"
		gerundNote := ""
		if att, ok := findAttestedForm(res.AttestedInflections, "gerund"); ok {
			gerund = att.Word
			gerundNote = fmt.Sprintf("Attested in Eldamo (%s).", att.Source)
		}
		pres3 := lengthenSindarinStem(base)
		res.PredictedForms = append(res.PredictedForms,
			PredictedForm{
				Form:   "gerund",
				Value:  gerund,
				Rule:   "Primary/basic consonant-stem Sindarin verbs form their gerund with -ed¹ (e.g., car- → cared, rag- → *raged), NOT -ad.",
				RuleID: RuleSGerundEd,
				Note:   gerundNote,
			},
			PredictedForm{Form: "present 3rd-sg", Value: pres3, Rule: "Primary verbs lengthen the stem vowel in 3rd-sg present (e.g., car- → câr, ped- → pêd)."},
			PredictedForm{Form: "active-participle", Value: base + "el", Rule: "Primary verb active participle in -el (with i-affection in some stems)."},
			PredictedForm{Form: "passive-participle", Value: base + "en", Rule: "Primary verb passive participle in -en (check for nasal-infix forms like dag- → dangen)."},
			PredictedForm{Form: "imperative", Value: base + "o", Rule: "Primary verb imperative adds -o (e.g., ped- → pedo)."},
		)
		res.Guidance = append(res.Guidance,
			fmt.Sprintf("Sindarin primary consonant-stem verb (%s-): takes gerund -ed¹ (%s), NOT A-stem -ad (avoid *%sad).", base, gerund, base))
	}
}
