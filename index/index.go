package index

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"regexp"
	"strings"
)

// FlatWord represents a preprocessed Eldamo entry
type FlatWord struct {
	ID           string   `json:"id"`
	Word         string   `json:"word"`
	Language     string   `json:"language"`
	Speech       string   `json:"speech"`
	Gloss        string   `json:"gloss,omitempty"`
	NGloss       string   `json:"ngloss,omitempty"`
	Orthography  string   `json:"orthography,omitempty"`
	Stem         string   `json:"stem,omitempty"`
	Tengwar      string   `json:"tengwar,omitempty"`
	Category     string   `json:"category,omitempty"`
	Created      string   `json:"created,omitempty"`
	From         string   `json:"from,omitempty"`
	Mark         string   `json:"mark,omitempty"`
	NeoVersion   string   `json:"neo_version,omitempty"`
	Order        int      `json:"order,omitempty"`
	PhoneCol     int      `json:"phone_col,omitempty"`
	PhoneRow     int      `json:"phone_row,omitempty"`
	Rule         string   `json:"rule,omitempty"`
	Vetted       string   `json:"vetted,omitempty"`
	Notes        string   `json:"notes,omitempty"`
	NotesCleaned string   `json:"notes_cleaned,omitempty"`
	Refs         []string `json:"refs,omitempty"`
	Derivs       []string `json:"derivs,omitempty"`
	Precursors   []string `json:"precursors,omitempty"`
}

// TrieNode represents a single node in the prefix tree
type TrieNode struct {
	Children map[rune]*TrieNode
	WordIDs  []string
}

// Insert inserts a word and its corresponding ID into the Trie
func (n *TrieNode) Insert(word string, wordID string) {
	curr := n
	normalized := strings.ToLower(word)
	for _, char := range normalized {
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

// CollectIDs recursively gathers all word IDs at and below this node
func (n *TrieNode) CollectIDs() []string {
	var ids []string
	ids = append(ids, n.WordIDs...)
	for _, child := range n.Children {
		ids = append(ids, child.CollectIDs()...)
	}
	return ids
}

// SearchPrefix searches the Trie for a prefix and returns matching word IDs
func (n *TrieNode) SearchPrefix(prefix string) []string {
	curr := n
	normalized := strings.ToLower(prefix)
	for _, char := range normalized {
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

// Index holds the fully-parsed lexicon and the in-memory indexes
type Index struct {
	Words        map[string]*FlatWord // Fast lookup by word ID
	Trie         *TrieNode            // Prefix lookup for spellings
	InvertedMap  map[string][]string  // Keyword -> List of Word IDs
	DerivsSource map[string][]string  // Ancestor mapping: WordID -> List of source root IDs
	DerivsTarget map[string][]string  // Descendant mapping: WordID -> List of derived word IDs
}

var (
	nonAlphanumericRegex = regexp.MustCompile(`[^a-z0-9]+`)
	stopWords            = map[string]bool{
		"the": true, "a": true, "an": true, "and": true, "or": true, "but": true,
		"of": true, "to": true, "in": true, "on": true, "at": true, "for": true,
		"with": true, "by": true, "from": true, "is": true, "it": true, "this": true,
	}
)

// tokenize normalizes and splits a string into search-friendly keywords
func tokenize(text string) []string {
	normalized := strings.ToLower(text)
	cleaned := nonAlphanumericRegex.ReplaceAllString(normalized, " ")
	words := strings.Fields(cleaned)
	var tokens []string
	for _, w := range words {
		w = strings.TrimSpace(w)
		if len(w) > 1 && !stopWords[w] {
			tokens = append(tokens, w)
		}
	}
	return tokens
}

// NewIndex reads and processes the preprocessed JSONL file
func NewIndex(jsonData []byte) (*Index, error) {
	idx := &Index{
		Words:        make(map[string]*FlatWord),
		Trie:         &TrieNode{},
		InvertedMap:  make(map[string][]string),
		DerivsSource: make(map[string][]string),
		DerivsTarget: make(map[string][]string),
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

		// 1. Map by ID and form lookup tables (for second-pass derivation resolution)
		idx.Words[w.ID] = w
		if w.Word != "" {
			byWord[w.Word] = append(byWord[w.Word], w)
			lower := strings.ToLower(w.Word)
			byWordLower[lower] = append(byWordLower[lower], w)
		}

		// 2. Insert into Trie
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

	// 4. Second pass: populate derivation maps now that all word IDs and forms are known.
	// In Eldamo's schema, word.Derivs lists ancestor forms (what word derives FROM),
	// while word.Refs mostly holds textual citations (though synthetic/legacy datasets
	// may place numeric ancestor page IDs in Refs).
	addAncestorEdge := func(childID, ancestorID string) {
		if childID == "" || ancestorID == "" || childID == ancestorID {
			return
		}
		idx.DerivsSource[childID] = appendUnique(idx.DerivsSource[childID], ancestorID)
		idx.DerivsTarget[ancestorID] = appendUnique(idx.DerivsTarget[ancestorID], childID)
	}

	for _, w := range orderedWords {
		for _, refID := range w.Refs {
			if _, ok := idx.Words[refID]; ok {
				addAncestorEdge(w.ID, refID)
			}
		}
		for _, deriv := range w.Derivs {
			if ancID := resolveAncestorID(w, deriv, idx.Words, byWord, byWordLower); ancID != "" {
				addAncestorEdge(w.ID, ancID)
			}
		}
	}

	return idx, nil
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

// SearchPrefix retrieves words whose spellings begin with the prefix, filtered optional constraints
func (idx *Index) SearchPrefix(prefix string, lang, speech, category string) []*FlatWord {
	wordIDs := idx.Trie.SearchPrefix(prefix)
	return idx.filterAndHydrate(wordIDs, lang, speech, category)
}

// SearchKeyword executes a full-text multi-word query across the inverted index
func (idx *Index) SearchKeyword(query string, lang, speech, category string) []*FlatWord {
	tokens := tokenize(query)
	if len(tokens) == 0 {
		return nil
	}

	// Find the intersection of word IDs matching all query tokens
	var matchIDs []string
	first := true

	for _, token := range tokens {
		ids, found := idx.InvertedMap[token]
		if !found {
			// If one of our search keywords yields zero matches, the intersection is empty
			return nil
		}

		if first {
			matchIDs = make([]string, len(ids))
			copy(matchIDs, ids)
			first = false
		} else {
			matchIDs = intersect(matchIDs, ids)
		}

		if len(matchIDs) == 0 {
			break
		}
	}

	return idx.filterAndHydrate(matchIDs, lang, speech, category)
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

// GetRootAnchors recursively retrieves all descendants of a word/root and filters them for proper names or place names
func (idx *Index) GetRootAnchors(id string) []*FlatWord {
	var results []*FlatWord
	seen := make(map[string]bool)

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
