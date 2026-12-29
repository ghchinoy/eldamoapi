package index

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Inflection represents an attested inflected form extracted from Eldamo's
// <ref><inflect form="..." variant="..."/></ref> metadata.
type Inflection struct {
	Form    string `json:"form"`
	Word    string `json:"word"`
	Source  string `json:"source,omitempty"`
	Variant string `json:"variant,omitempty"`
}

// FlatWord represents a preprocessed Eldamo entry
type FlatWord struct {
	ID           string       `json:"id"`
	Word         string       `json:"word"`
	Language     string       `json:"language"`
	Speech       string       `json:"speech"`
	Gloss        string       `json:"gloss,omitempty"`
	NGloss       string       `json:"ngloss,omitempty"`
	Orthography  string       `json:"orthography,omitempty"`
	Stem         string       `json:"stem,omitempty"`
	Tengwar      string       `json:"tengwar,omitempty"`
	Category     string       `json:"category,omitempty"`
	Created      string       `json:"created,omitempty"`
	From         string       `json:"from,omitempty"`
	Mark         string       `json:"mark,omitempty"`
	NeoVersion   string       `json:"neo_version,omitempty"`
	Order        int          `json:"order,omitempty"`
	PhoneCol     int          `json:"phone_col,omitempty"`
	PhoneRow     int          `json:"phone_row,omitempty"`
	Rule         string       `json:"rule,omitempty"`
	Vetted       string       `json:"vetted,omitempty"`
	Notes        string       `json:"notes,omitempty"`
	NotesCleaned string       `json:"notes_cleaned,omitempty"`
	Refs         []string     `json:"refs,omitempty"`
	Derivs       []string     `json:"derivs,omitempty"`
	DerivIDs     []string     `json:"deriv_ids,omitempty"`
	Elements     []string     `json:"elements,omitempty"`
	ElementIDs   []string     `json:"element_ids,omitempty"`
	Precursors   []string     `json:"precursors,omitempty"`
	Inflections  []Inflection `json:"inflections,omitempty"`
}

// TrieNode represents a single node in the prefix tree
type TrieNode struct {
	Children map[rune]*TrieNode
	WordIDs  []string
}

// Insert inserts a word and its corresponding ID into the Trie using diacritic folding.
func (n *TrieNode) Insert(word string, wordID string) {
	folded := FoldDiacritics(word)
	if folded == "" {
		return
	}
	n.insertFolded(folded, wordID)
	if stripped := stripWordMarkers(folded); stripped != "" && stripped != folded {
		n.insertFolded(stripped, wordID)
	}
}

func (n *TrieNode) insertFolded(folded string, wordID string) {
	curr := n
	for _, char := range folded {
		if curr.Children == nil {
			curr.Children = make(map[rune]*TrieNode)
		}
		if _, ok := curr.Children[char]; !ok {
			curr.Children[char] = &TrieNode{}
		}
		curr = curr.Children[char]
	}
	curr.WordIDs = append(curr.WordIDs, wordID)
}

// CollectIDs recursively gathers all word IDs at and below this node using a
// single shared slice accumulator to avoid per-node allocations.
func (n *TrieNode) CollectIDs() []string {
	var ids []string
	n.collectIDsInto(&ids)
	return ids
}

func (n *TrieNode) collectIDsInto(out *[]string) {
	*out = append(*out, n.WordIDs...)
	for _, child := range n.Children {
		child.collectIDsInto(out)
	}
}

// SearchPrefix searches the Trie for a diacritic-folded prefix and returns matching word IDs.
func (n *TrieNode) SearchPrefix(prefix string) []string {
	folded := FoldDiacritics(strings.TrimSpace(prefix))
	if folded == "" {
		return nil
	}
	ids := n.searchPrefixFolded(folded)
	if stripped := stripWordMarkers(folded); stripped != "" && stripped != folded {
		ids = append(ids, n.searchPrefixFolded(stripped)...)
	}
	return ids
}

func (n *TrieNode) searchPrefixFolded(folded string) []string {
	curr := n
	for _, char := range folded {
		if curr.Children == nil {
			return nil
		}
		next, ok := curr.Children[char]
		if !ok {
			return nil
		}
		curr = next
	}
	return curr.CollectIDs()
}

// wordSearchMeta holds precomputed diacritic-folded fields and static tier
// weights so search result ranking runs in microseconds without re-folding.
type wordSearchMeta struct {
	foldedWord    string
	strippedWord  string
	foldedGloss   string
	foldedNGloss  string
	glossSegments []string
	eraScore      int
	speechScore   int
}

// Index holds the fully-parsed lexicon and the in-memory indexes
type Index struct {
	Words        map[string]*FlatWord // Fast lookup by word ID
	Trie         *TrieNode            // Prefix lookup for spellings
	InvertedMap  map[string][]string  // Keyword -> List of Word IDs
	DerivsSource map[string][]string  // Ancestor mapping: WordID -> List of source root/element IDs
	DerivsTarget map[string][]string  // Descendant mapping: WordID -> List of derived/compound word IDs
	edgeKinds    map[[2]string]string // (ancestorID, childID) -> "diachronic" | "element"
	orderedWords []*FlatWord          // Deterministic slice of all words for linear RE2 scans

	searchMeta  map[string]wordSearchMeta
	languages   map[string]bool
	speeches    map[string]bool
	categories  map[string]bool
	langList    []string
	speechList  []string
	catList     []string
}

var stopWords = map[string]bool{
	"the": true, "a": true, "an": true, "and": true, "or": true, "but": true,
	"of": true, "to": true, "in": true, "on": true, "at": true, "for": true,
	"with": true, "by": true, "from": true, "is": true, "it": true, "this": true,
}

// tokenize folds diacritics and splits text on Unicode non-alphanumeric
// boundaries into search-friendly keywords without regex overhead.
func tokenize(text string) []string {
	folded := FoldDiacritics(text)
	var tokens []string
	start := -1
	for i, r := range folded {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if start == -1 {
				start = i
			}
		} else if start != -1 {
			w := folded[start:i]
			if len(w) > 1 && !stopWords[w] {
				tokens = append(tokens, w)
			}
			start = -1
		}
	}
	if start != -1 {
		w := folded[start:]
		if len(w) > 1 && !stopWords[w] {
			tokens = append(tokens, w)
		}
	}
	return tokens
}

func splitGlossSegments(glosses ...string) []string {
	var segs []string
	for _, g := range glosses {
		if g == "" {
			continue
		}
		parts := strings.FieldsFunc(g, func(r rune) bool {
			return r == ',' || r == ';' || r == '/' || r == '(' || r == ')' || r == '[' || r == ']'
		})
		for _, p := range parts {
			p = strings.TrimSpace(strings.Trim(p, `"'*?!.`))
			if p == "" {
				continue
			}
			segs = append(segs, p)
			if trimmed, ok := strings.CutPrefix(p, "to "); ok {
				if trimmed = strings.TrimSpace(trimmed); trimmed != "" {
					segs = append(segs, trimmed)
				}
			}
		}
	}
	return segs
}

func languageEraScore(lang string) int {
	switch strings.ToLower(lang) {
	case "q", "s", "p":
		return 40
	case "nq", "ns", "np", "t", "ad":
		return 30
	case "mq", "n", "mp", "on", "os", "aq":
		return 15
	case "eq", "g", "ep", "en", "ilk", "eilk":
		return 5
	default:
		return 10
	}
}

func speechTierScore(speech string) int {
	switch strings.ToLower(speech) {
	case "n", "noun", "vb", "verb", "adj", "adjective", "root", "adv", "adverb",
		"masc-name", "fem-name", "place-name", "proper-name", "collective-name", "family-name":
		return 10
	case "phonetic-rule", "phoneme", "phonetic-group", "phonetics", "grammar":
		return -10
	default:
		return 0
	}
}

// NewIndex reads and processes the preprocessed JSONL file
func NewIndex(jsonData []byte) (*Index, error) {
	idx := &Index{
		Words:        make(map[string]*FlatWord),
		Trie:         &TrieNode{},
		InvertedMap:  make(map[string][]string),
		DerivsSource: make(map[string][]string),
		DerivsTarget: make(map[string][]string),
		edgeKinds:    make(map[[2]string]string),
		searchMeta:   make(map[string]wordSearchMeta),
		languages:    make(map[string]bool),
		speeches:     make(map[string]bool),
		categories:   make(map[string]bool),
	}

	var orderedWords []*FlatWord
	byWord := make(map[string][]*FlatWord)
	byWordLower := make(map[string][]*FlatWord)

	reader := bufio.NewReader(bytes.NewReader(jsonData))
	for {
		line, err := reader.ReadBytes('\n')
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}

		var word FlatWord
		if err := json.Unmarshal(line, &word); err != nil {
			return nil, err
		}

		w := &word
		orderedWords = append(orderedWords, w)

		// 1. Map by ID, track distinct filter values, and precompute search metadata.
		idx.Words[w.ID] = w
		if w.Language != "" {
			idx.languages[strings.ToLower(w.Language)] = true
		}
		if w.Speech != "" {
			idx.speeches[strings.ToLower(w.Speech)] = true
		}
		if w.Category != "" {
			idx.categories[strings.ToUpper(w.Category)] = true
		}

		foldedWord := FoldDiacritics(w.Word)
		foldedGloss := FoldDiacritics(w.Gloss)
		foldedNGloss := FoldDiacritics(w.NGloss)
		idx.searchMeta[w.ID] = wordSearchMeta{
			foldedWord:    foldedWord,
			strippedWord:  stripWordMarkers(foldedWord),
			foldedGloss:   foldedGloss,
			foldedNGloss:  foldedNGloss,
			glossSegments: splitGlossSegments(foldedGloss, foldedNGloss),
			eraScore:      languageEraScore(w.Language),
			speechScore:   speechTierScore(w.Speech),
		}

		if w.Word != "" {
			byWord[w.Word] = append(byWord[w.Word], w)
			lower := strings.ToLower(w.Word)
			byWordLower[lower] = append(byWordLower[lower], w)
		}

		// 2. Insert into Trie (diacritic-folded)
		idx.Trie.Insert(w.Word, w.ID)

		// 3. Tokenize for Inverted Index
		// Index fields: word, gloss, ngloss, and cleaned notes
		tokenSource := w.Word + " " + w.Gloss + " " + w.NGloss + " " + w.NotesCleaned
		tokens := tokenize(tokenSource)

		// Deduplicate tokens per word to avoid duplicate reference overhead
		seenTokens := make(map[string]bool)
		for _, token := range tokens {
			if !seenTokens[token] {
				seenTokens[token] = true
				idx.InvertedMap[token] = append(idx.InvertedMap[token], w.ID)
			}
		}
	}

	// Build sorted slices of distinct filter values for schema generation & validation.
	idx.orderedWords = orderedWords
	idx.langList = sortedKeys(idx.languages)
	idx.speechList = sortedKeys(idx.speeches)
	idx.catList = sortedKeys(idx.categories)

	// 4. Second pass: populate derivation & compound-element maps now that all
	// word IDs and forms are known. Pre-resolved DerivIDs and ElementIDs from
	// cmd/eldamo-build-bundle take priority (preserving exact XML language and
	// <ref source="..."> foreign-key links); legacy datasets without DerivIDs
	// fall back to heuristic form resolution via resolveAncestorID.
	addAncestorEdge := func(childID, ancestorID, kind string) {
		if childID == "" || ancestorID == "" || childID == ancestorID {
			return
		}
		if _, ok := idx.Words[ancestorID]; !ok {
			return
		}
		idx.DerivsSource[childID] = appendUnique(idx.DerivsSource[childID], ancestorID)
		idx.DerivsTarget[ancestorID] = appendUnique(idx.DerivsTarget[ancestorID], childID)
		key := [2]string{ancestorID, childID}
		// Preserve "diachronic" when both a direct derivation and compound-element
		// link exist between the same pair.
		if existing := idx.edgeKinds[key]; existing == "" || kind == "diachronic" {
			idx.edgeKinds[key] = kind
		}
	}

	for _, w := range orderedWords {
		for _, refID := range w.Refs {
			if _, ok := idx.Words[refID]; ok {
				addAncestorEdge(w.ID, refID, "diachronic")
			}
		}
		if len(w.DerivIDs) > 0 {
			for _, ancID := range w.DerivIDs {
				addAncestorEdge(w.ID, ancID, "diachronic")
			}
		} else {
			for _, deriv := range w.Derivs {
				if ancID := resolveAncestorID(w, deriv, idx.Words, byWord, byWordLower); ancID != "" {
					addAncestorEdge(w.ID, ancID, "diachronic")
				}
			}
		}
		for _, elemID := range w.ElementIDs {
			addAncestorEdge(w.ID, elemID, "element")
		}
	}

	return idx, nil
}

// EdgeKind returns the relationship kind ("diachronic" or "element") for a
// directed ancestor -> descendant edge, defaulting to "diachronic".
func (idx *Index) EdgeKind(ancestorID, childID string) string {
	if k := idx.edgeKinds[[2]string{ancestorID, childID}]; k != "" {
		return k
	}
	return "diachronic"
}

func appendUnique(slice []string, val string) []string {
	for _, s := range slice {
		if s == val {
			return slice
		}
	}
	return append(slice, val)
}

func stripTrailingSuperscripts(s string) string {
	return strings.TrimRight(s, "⁰¹²³⁴⁵⁶⁷⁸⁹")
}

// resolveAncestorID resolves an Eldamo derivs token (either an exact page ID or a
// word/root form such as "SAY", "indō", or "-ssē/-ssā") to the best-matching
// canonical ancestor page ID.
func resolveAncestorID(
	child *FlatWord,
	token string,
	words map[string]*FlatWord,
	byWord map[string][]*FlatWord,
	byWordLower map[string][]*FlatWord,
) string {
	token = strings.TrimSpace(token)
	if token == "" {
		return ""
	}
	if _, ok := words[token]; ok && token != child.ID {
		return token
	}

	candidates := byWord[token]
	if len(candidates) == 0 {
		if stripped := stripTrailingSuperscripts(token); stripped != token {
			candidates = byWord[stripped]
		}
	}
	if len(candidates) == 0 {
		candidates = byWordLower[strings.ToLower(token)]
	}
	if len(candidates) == 0 {
		return ""
	}

	var best *FlatWord
	bestScore := -1000
	for _, c := range candidates {
		if c.ID == child.ID {
			continue
		}
		score := ancestorCandidateScore(child, c)
		if best == nil || score > bestScore || (score == bestScore && c.ID < best.ID) {
			best = c
			bestScore = score
		}
	}
	if best == nil {
		return ""
	}
	return best.ID
}

// ancestorCandidateScore ranks candidate ancestor entries by linguistic/era
// compatibility with the child word so ambiguous root forms (e.g. pad vs p)
// resolve cleanly and deterministically.
func ancestorCandidateScore(child, cand *FlatWord) int {
	score := 0
	switch cand.Speech {
	case "root":
		score += 15
	case child.Speech:
		score += 5
	}

	cLang := strings.ToLower(child.Language)
	aLang := strings.ToLower(cand.Language)

	switch cLang {
	case "ad":
		switch aLang {
		case "pad":
			score += 50
		case "p":
			score += 25
		case "mp":
			score += 15
		}
	case "mp":
		switch aLang {
		case "mp":
			score += 45
		case "p":
			score += 35
		case "ep":
			score += 20
		case "pad":
			score -= 30
		}
	case "ep":
		switch aLang {
		case "ep":
			score += 45
		case "mp":
			score += 30
		case "p":
			score += 20
		case "pad":
			score -= 30
		}
	case "p":
		switch aLang {
		case "p":
			score += 50
		case "mp":
			score += 30
		case "np":
			score += 20
		case "ep":
			score += 10
		case "pad":
			score -= 30
		}
	default:
		// Modern / historical Elvish languages (q, mq, nq, eq, aq, s, ns, os, n, on, etc.)
		switch aLang {
		case "p":
			score += 50
		case "mp":
			score += 38
		case "np":
			score += 30
		case "ep":
			score += 22
		case "aq":
			if cLang == "q" || cLang == "mq" || cLang == "nq" || cLang == "eq" {
				score += 45
			} else {
				score += 10
			}
		case "os", "on":
			if cLang == "s" || cLang == "ns" || cLang == "n" || cLang == "en" {
				score += 45
			} else {
				score += 10
			}
		case "q", "s", "n", "mq", "t":
			score += 15
		case "pad", "ad":
			score -= 30
		}
	}

	return score
}

// Languages returns the sorted list of distinct language codes in the index.
func (idx *Index) Languages() []string {
	out := make([]string, len(idx.langList))
	copy(out, idx.langList)
	return out
}

// Speeches returns the sorted list of distinct part-of-speech codes in the index.
func (idx *Index) Speeches() []string {
	out := make([]string, len(idx.speechList))
	copy(out, idx.speechList)
	return out
}

// Categories returns the sorted list of distinct category codes in the index.
func (idx *Index) Categories() []string {
	out := make([]string, len(idx.catList))
	copy(out, idx.catList)
	return out
}

// HasLanguage reports whether the normalized language code exists in the index.
func (idx *Index) HasLanguage(code string) bool {
	return idx.languages[strings.ToLower(strings.TrimSpace(code))]
}

// HasSpeech reports whether the speech code exists in the index.
func (idx *Index) HasSpeech(code string) bool {
	return idx.speeches[strings.ToLower(strings.TrimSpace(code))]
}

// HasCategory reports whether the category code exists in the index.
func (idx *Index) HasCategory(code string) bool {
	return idx.categories[strings.ToUpper(strings.TrimSpace(code))]
}

// ResolveLanguage normalizes a user-supplied language filter, preserving direct
// dataset codes and mapping human-readable aliases (e.g. "quenya" -> "q").
func (idx *Index) ResolveLanguage(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if idx.HasLanguage(trimmed) {
		return strings.ToLower(trimmed)
	}
	return NormalizeLanguage(trimmed)
}

// neoPairFor maps classical Eldamo language codes to their corresponding
// Neo-Elvish codes when include_neo is enabled.
var neoPairFor = map[string]string{
	"q": "nq",
	"s": "ns",
	"p": "np",
}

// ResolveLanguages parses a single or comma-separated language filter string
// (supporting aliases like "quenya", "sindarin", "quenya+neo", "sindarin+neo",
// or "q,nq"), expands Neo-Elvish pairs when includeNeo is true, and returns
// (validCodes, unknownTokens).
func (idx *Index) ResolveLanguages(raw string, includeNeo bool) ([]string, []string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}

	var codes []string
	var unknown []string
	addCode := func(code string) {
		if code == "" {
			return
		}
		codes = appendUnique(codes, code)
	}

	for _, part := range strings.Split(trimmed, ",") {
		tok := strings.TrimSpace(part)
		if tok == "" {
			continue
		}
		folded := FoldDiacritics(tok)
		switch folded {
		case "quenya+neo", "q+nq":
			if idx.HasLanguage("q") {
				addCode("q")
			}
			if idx.HasLanguage("nq") {
				addCode("nq")
			}
			continue
		case "sindarin+neo", "s+ns":
			if idx.HasLanguage("s") {
				addCode("s")
			}
			if idx.HasLanguage("ns") {
				addCode("ns")
			}
			continue
		case "primitive+neo", "p+np":
			if idx.HasLanguage("p") {
				addCode("p")
			}
			if idx.HasLanguage("np") {
				addCode("np")
			}
			continue
		}

		resolved := idx.ResolveLanguage(tok)
		if !idx.HasLanguage(resolved) {
			unknown = appendUnique(unknown, tok)
			continue
		}
		addCode(resolved)
		if includeNeo {
			if neo, ok := neoPairFor[resolved]; ok && idx.HasLanguage(neo) {
				addCode(neo)
			}
		}
	}
	return codes, unknown
}

// SearchOptions configures advanced lexicon searches across multiple languages,
// field scopes ("all", "head", "notes"), and RE2 regular expressions.
type SearchOptions struct {
	Languages []string // Resolved Eldamo language codes (empty = all)
	Speech    string   // Resolved part-of-speech code
	Category  string   // Normalized semantic category code
	SearchIn  string   // "all" (default), "head", or "notes"
	Regex     bool     // Treat query as an RE2 regular expression
}

// SearchMatch pairs a matched FlatWord with an optional short excerpt when the
// match occurred inside prose notes.
type SearchMatch struct {
	Word         *FlatWord
	MatchSnippet string
}

const (
	maxRegexPatternLen = 256
	defaultSnippetSize = 160
)

func notesText(w *FlatWord) string {
	if w.NotesCleaned != "" {
		return w.NotesCleaned
	}
	return w.Notes
}

// SearchWithOptions executes a lexicon search with multi-language filtering,
// field scoping ("all", "head", "notes"), and optional linear-time RE2 regex
// matching with short notes excerpts.
func (idx *Index) SearchWithOptions(query string, opts SearchOptions) ([]SearchMatch, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}

	scope := strings.ToLower(strings.TrimSpace(opts.SearchIn))
	switch scope {
	case "", "all":
		scope = "all"
	case "head", "notes":
	default:
		return nil, fmt.Errorf("invalid search_in %q (expected 'all', 'head', or 'notes')", opts.SearchIn)
	}

	langSet := make(map[string]bool, len(opts.Languages))
	for _, l := range opts.Languages {
		if l != "" {
			langSet[strings.ToLower(l)] = true
		}
	}
	resolvedSpeech := idx.ResolveSpeech(opts.Speech)
	resolvedCat := NormalizeCategory(opts.Category)

	matchesFilters := func(w *FlatWord) bool {
		if len(langSet) > 0 && !langSet[strings.ToLower(w.Language)] {
			return false
		}
		if resolvedSpeech != "" && !strings.EqualFold(w.Speech, resolvedSpeech) {
			return false
		}
		if resolvedCat != "" && !strings.EqualFold(w.Category, resolvedCat) {
			return false
		}
		return true
	}

	if opts.Regex {
		if len(q) > maxRegexPatternLen {
			return nil, fmt.Errorf("regex pattern too long (%d bytes; max %d)", len(q), maxRegexPatternLen)
		}
		pattern := q
		if !strings.HasPrefix(pattern, "(?") {
			pattern = "(?i)" + pattern
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			return nil, fmt.Errorf("invalid regex %q: %w", q, err)
		}

		type scoredMatch struct {
			match SearchMatch
			score int
		}
		var scored []scoredMatch

		for _, w := range idx.orderedWords {
			if !matchesFilters(w) {
				continue
			}
			headHit := false
			notesHit := false
			var snippet string

			if scope == "all" || scope == "head" {
				if re.MatchString(w.Word) || re.MatchString(w.Gloss) || re.MatchString(w.NGloss) {
					headHit = true
				}
			}
			if scope == "all" || scope == "notes" {
				nt := notesText(w)
				if nt != "" {
					if loc := re.FindStringIndex(nt); loc != nil {
						notesHit = true
						snippet = extractSnippet(nt, loc[0], loc[1], defaultSnippetSize)
					}
				}
			}
			if !headHit && !notesHit {
				continue
			}
			meta := idx.searchMeta[w.ID]
			sc := meta.eraScore + meta.speechScore
			if headHit {
				if re.MatchString(w.Word) {
					sc += 500
				} else {
					sc += 300
				}
			} else {
				sc += 50
			}
			scored = append(scored, scoredMatch{
				match: SearchMatch{Word: w, MatchSnippet: snippet},
				score: sc,
			})
		}

		sort.Slice(scored, func(i, j int) bool {
			if scored[i].score != scored[j].score {
				return scored[i].score > scored[j].score
			}
			wi, wj := scored[i].match.Word, scored[j].match.Word
			if len(wi.Word) != len(wj.Word) {
				return len(wi.Word) < len(wj.Word)
			}
			return wi.ID < wj.ID
		})

		out := make([]SearchMatch, len(scored))
		for i, s := range scored {
			out[i] = s.match
		}
		return out, nil
	}

	// Non-regex mode: use inverted index + Trie with optional scope narrowing.
	seen := make(map[string]bool)
	var ids []string

	for _, id := range idx.keywordMatchIDs(q) {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if scope != "notes" {
		for _, id := range idx.Trie.SearchPrefix(q) {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}

	// If scope=="notes" and punctuation/bracketed text (e.g. "[sr]") yielded no
	// inverted-index tokens or needs exact substring matching, fall back to a
	// case-insensitive linear notes scan.
	foldedQ := FoldDiacritics(q)
	tokens := tokenize(q)
	if scope == "notes" && len(tokens) == 0 {
		for _, w := range idx.orderedWords {
			if !matchesFilters(w) {
				continue
			}
			nt := notesText(w)
			if nt == "" {
				continue
			}
			lowerNT := strings.ToLower(nt)
			if idxPos := strings.Index(lowerNT, strings.ToLower(q)); idxPos >= 0 {
				ids = append(ids, w.ID)
			}
		}
	}

	var candidates []*FlatWord
	for _, id := range ids {
		w, ok := idx.Words[id]
		if !ok || !matchesFilters(w) {
			continue
		}
		if scope == "head" {
			meta := idx.searchMeta[w.ID]
			headText := meta.foldedWord + " " + meta.foldedGloss + " " + meta.foldedNGloss
			prefixHit := foldedQ != "" && (strings.HasPrefix(meta.foldedWord, foldedQ) || strings.HasPrefix(meta.strippedWord, stripWordMarkers(foldedQ)))
			if !prefixHit && !containsAllTokens(headText, tokens) {
				continue
			}
		} else if scope == "notes" {
			nt := notesText(w)
			if nt == "" {
				continue
			}
			foldedNotes := FoldDiacritics(nt)
			if len(tokens) > 0 && !containsAllTokens(foldedNotes, tokens) {
				continue
			}
		}
		candidates = append(candidates, w)
	}

	idx.rankResults(q, candidates)
	out := make([]SearchMatch, len(candidates))
	for i, w := range candidates {
		var snippet string
		if scope == "notes" {
			snippet = findNotesSnippet(notesText(w), q, tokens, defaultSnippetSize)
		}
		out[i] = SearchMatch{Word: w, MatchSnippet: snippet}
	}
	return out, nil
}

func containsAllTokens(haystack string, tokens []string) bool {
	if len(tokens) == 0 {
		return false
	}
	for _, tok := range tokens {
		if !strings.Contains(haystack, tok) {
			return false
		}
	}
	return true
}

func findNotesSnippet(text, query string, tokens []string, maxRunes int) string {
	if text == "" {
		return ""
	}
	lower := strings.ToLower(text)
	if pos := strings.Index(lower, strings.ToLower(query)); pos >= 0 {
		return extractSnippet(text, pos, pos+len(query), maxRunes)
	}
	for _, tok := range tokens {
		if pos := strings.Index(lower, tok); pos >= 0 {
			return extractSnippet(text, pos, pos+len(tok), maxRunes)
		}
	}
	return extractSnippet(text, 0, min(len(text), 1), maxRunes)
}

// extractSnippet returns a UTF-8 rune-safe context window (~maxRunes) centered
// around byte offsets [matchStart:matchEnd] in text.
func extractSnippet(text string, matchStart, matchEnd, maxRunes int) string {
	if text == "" || maxRunes <= 0 {
		return ""
	}
	if matchStart < 0 {
		matchStart = 0
	}
	if matchStart > len(text) {
		matchStart = len(text)
	}
	if matchEnd < matchStart {
		matchEnd = matchStart
	}
	if matchEnd > len(text) {
		matchEnd = len(text)
	}

	runes := []rune(text)
	if len(runes) <= maxRunes {
		return strings.TrimSpace(text)
	}

	startRune := utf8.RuneCountInString(text[:matchStart])
	endRune := utf8.RuneCountInString(text[:matchEnd])
	matchLen := endRune - startRune
	pad := max((maxRunes-matchLen)/2, 0)

	winStart := startRune - pad
	winEnd := endRune + pad
	if winStart < 0 {
		winEnd = min(len(runes), winEnd-winStart)
		winStart = 0
	}
	if winEnd > len(runes) {
		winStart = max(0, winStart-(winEnd-len(runes)))
		winEnd = len(runes)
	}
	if winEnd-winStart > maxRunes {
		winEnd = winStart + maxRunes
	}

	snippet := strings.TrimSpace(string(runes[winStart:winEnd]))
	if winStart > 0 {
		snippet = "…" + snippet
	}
	if winEnd < len(runes) {
		snippet += "…"
	}
	return snippet
}

// ResolveSpeech normalizes a user-supplied part-of-speech filter, preserving
// direct dataset codes (such as synthetic "noun" in unit fixtures) and mapping
// English names (e.g. "noun" -> "n", "verb" -> "vb") on real Eldamo datasets.
func (idx *Index) ResolveSpeech(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if idx.HasSpeech(trimmed) {
		return strings.ToLower(trimmed)
	}
	return NormalizeSpeech(trimmed)
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Search combines diacritic-folded keyword search and prefix spelling search,
// deduplicating and ranking results by field relevance and linguistic era tier.
func (idx *Index) Search(query, lang, speech, category string) []*FlatWord {
	resolvedLang := idx.ResolveLanguage(lang)
	resolvedSpeech := idx.ResolveSpeech(speech)
	resolvedCat := NormalizeCategory(category)

	seen := make(map[string]bool)
	var ids []string

	for _, id := range idx.keywordMatchIDs(query) {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	for _, id := range idx.Trie.SearchPrefix(query) {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}

	words := idx.filterAndHydrate(ids, resolvedLang, resolvedSpeech, resolvedCat)
	idx.rankResults(query, words)
	return words
}

// SearchPrefix retrieves words whose diacritic-folded spellings begin with the
// prefix, filtered by optional constraints and ranked by relevance.
func (idx *Index) SearchPrefix(prefix string, lang, speech, category string) []*FlatWord {
	wordIDs := idx.Trie.SearchPrefix(prefix)
	words := idx.filterAndHydrate(wordIDs, idx.ResolveLanguage(lang), idx.ResolveSpeech(speech), NormalizeCategory(category))
	idx.rankResults(prefix, words)
	return words
}

// SearchKeyword executes a diacritic-folded full-text multi-word query across
// the inverted index, intersecting smallest posting lists first and ranking
// matches by field relevance and linguistic era.
func (idx *Index) SearchKeyword(query string, lang, speech, category string) []*FlatWord {
	matchIDs := idx.keywordMatchIDs(query)
	if len(matchIDs) == 0 {
		return nil
	}
	words := idx.filterAndHydrate(matchIDs, idx.ResolveLanguage(lang), idx.ResolveSpeech(speech), NormalizeCategory(category))
	idx.rankResults(query, words)
	return words
}

func (idx *Index) keywordMatchIDs(query string) []string {
	tokens := tokenize(query)
	if len(tokens) == 0 {
		return nil
	}

	postings := make([][]string, 0, len(tokens))
	for _, token := range tokens {
		ids, found := idx.InvertedMap[token]
		if !found || len(ids) == 0 {
			return nil
		}
		postings = append(postings, ids)
	}

	// Intersect smallest posting list first to minimize memory and CPU work.
	sort.Slice(postings, func(i, j int) bool {
		return len(postings[i]) < len(postings[j])
	})

	matchIDs := make([]string, len(postings[0]))
	copy(matchIDs, postings[0])
	for i := 1; i < len(postings) && len(matchIDs) > 0; i++ {
		matchIDs = intersect(matchIDs, postings[i])
	}
	return matchIDs
}

func (idx *Index) rankResults(query string, words []*FlatWord) {
	if len(words) <= 1 {
		return
	}
	foldedQuery := FoldDiacritics(strings.TrimSpace(query))
	strippedQuery := stripWordMarkers(foldedQuery)
	tokens := tokenize(query)

	scores := make([]int, len(words))
	for i, w := range words {
		scores[i] = idx.scoreWord(w, foldedQuery, strippedQuery, tokens)
	}

	// Pair indices so sort.Slice compares precomputed scores without map lookups.
	order := make([]int, len(words))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(i, j int) bool {
		ai, bj := order[i], order[j]
		if scores[ai] != scores[bj] {
			return scores[ai] > scores[bj]
		}
		wa, wb := words[ai], words[bj]
		if len(wa.Word) != len(wb.Word) {
			return len(wa.Word) < len(wb.Word)
		}
		return wa.ID < wb.ID
	})

	sorted := make([]*FlatWord, len(words))
	for i, origIdx := range order {
		sorted[i] = words[origIdx]
	}
	copy(words, sorted)
}

func (idx *Index) scoreWord(w *FlatWord, foldedQuery, strippedQuery string, tokens []string) int {
	meta := idx.searchMeta[w.ID]
	score := meta.eraScore + meta.speechScore

	if foldedQuery != "" {
		if meta.foldedWord == foldedQuery || (strippedQuery != "" && meta.strippedWord == strippedQuery) {
			return score + 1000
		}
		for _, seg := range meta.glossSegments {
			if seg == foldedQuery || (strippedQuery != "" && seg == strippedQuery) {
				return score + 750
			}
		}
		if strings.HasPrefix(meta.foldedWord, foldedQuery) || (strippedQuery != "" && strings.HasPrefix(meta.strippedWord, strippedQuery)) {
			return score + 500
		}
	}

	if len(tokens) > 0 {
		headText := meta.foldedWord + " " + meta.foldedGloss + " " + meta.foldedNGloss
		matchedHead := 0
		for _, tok := range tokens {
			if strings.Contains(headText, tok) {
				matchedHead++
			}
		}
		if matchedHead == len(tokens) {
			return score + 300
		}
		if matchedHead > 0 {
			return score + 150
		}
	}

	return score + 50
}

// GetWord retrieves a single word by its page-id
func (idx *Index) GetWord(id string) (*FlatWord, bool) {
	word, ok := idx.Words[id]
	return word, ok
}

// GetDerivations retrieves ancestors or descendants of a word
func (idx *Index) GetDerivations(id string, direction string) []*FlatWord {
	var targetIDs []string
	if strings.ToLower(direction) == "ancestors" {
		targetIDs = idx.DerivsSource[id]
	} else {
		targetIDs = idx.DerivsTarget[id]
	}

	var results []*FlatWord
	seen := make(map[string]bool)
	for _, targetID := range targetIDs {
		if seen[targetID] {
			continue
		}
		seen[targetID] = true
		if word, found := idx.Words[targetID]; found {
			results = append(results, word)
		}
	}
	return results
}

// GetRootAnchors recursively retrieves all descendants (both diachronic
// derivations and compound elements) of a word/root and filters them for
// proper names or place names, ordered by era tier then alphabetically.
func (idx *Index) GetRootAnchors(id string) []*FlatWord {
	var results []*FlatWord
	seen := map[string]bool{id: true}

	var traverse func(currID string)
	traverse = func(currID string) {
		targets := idx.DerivsTarget[currID]
		for _, tID := range targets {
			if seen[tID] {
				continue
			}
			seen[tID] = true
			if word, found := idx.Words[tID]; found {
				speechLower := strings.ToLower(word.Speech)
				if strings.Contains(speechLower, "name") {
					results = append(results, word)
				}
				traverse(tID)
			}
		}
	}

	traverse(id)
	sort.Slice(results, func(i, j int) bool {
		ei, ej := languageEraScore(results[i].Language), languageEraScore(results[j].Language)
		if ei != ej {
			return ei > ej
		}
		if results[i].Word != results[j].Word {
			return results[i].Word < results[j].Word
		}
		return results[i].ID < results[j].ID
	})
	return results
}

// filterAndHydrate filters a list of word IDs and converts them into FlatWord objects
func (idx *Index) filterAndHydrate(ids []string, lang, speech, category string) []*FlatWord {
	var results []*FlatWord
	seen := make(map[string]bool)

	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true

		word, found := idx.Words[id]
		if !found {
			continue
		}

		// Apply Filters
		if lang != "" && !strings.EqualFold(word.Language, lang) {
			continue
		}
		if speech != "" && !strings.EqualFold(word.Speech, speech) {
			continue
		}
		if category != "" && !strings.EqualFold(word.Category, category) {
			continue
		}

		results = append(results, word)
	}

	return results
}

// intersect returns the common elements between two string slices
func intersect(a, b []string) []string {
	m := make(map[string]bool)
	for _, item := range a {
		m[item] = true
	}

	var res []string
	for _, item := range b {
		if m[item] {
			res = append(res, item)
		}
	}
	return res
}
