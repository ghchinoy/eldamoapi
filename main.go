package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"math"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/ghchinoy/eldamoapi/data"
	"github.com/ghchinoy/eldamoapi/index"
	"github.com/ghchinoy/eldamoapi/internal/phonology"
	"github.com/ghchinoy/mcpkit/netsec"
	mcpskills "github.com/ghchinoy/mcpkit/skills"
	"github.com/ghchinoy/mcpkit/telemetry"
	"github.com/ghchinoy/mcpkit/transport"
	"github.com/google/jsonschema-go/jsonschema"
	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

const (
	eldamoServerVersion      = "0.4.0"
	eldamoWebsiteURL         = "https://candir.mithlond.com"
	eldamoWordResourcePrefix = "eldamo://word/"
	eldamoWordURITemplate    = "eldamo://word/{id}"
	eldamoListCacheTTLMs     = 300_000   // 5 minutes for immutable catalog metadata
	eldamoResourceCacheTTLMs = 3_600_000 // 1 hour for immutable embedded lexicon resources
	eldamoStreamKeepAlive    = 25 * time.Second
	eldamoIconDataURI        = "data:image/svg+xml;base64,PHN2ZyB4bWxucz0iaHR0cDovL3d3dy53My5vcmcvMjAwMC9zdmciIHZpZXdCb3g9IjAgMCAyNCAyNCIgZmlsbD0ibm9uZSIgc3Ryb2tlPSIjMTBCOTgxIiBzdHJva2Utd2lkdGg9IjIiPjxwb2x5Z29uIHBvaW50cz0iMTIgMiAxNSAxMCAyMiAxMiAxNSAxNCAxMiAyMiA5IDE0IDIgMTIgOSAxMCIvPjwvc3ZnPg=="
)

var (
	eldamoSchemaCache = mcp.NewSchemaCache()
	ttsHTTPClient     = &http.Client{Timeout: 30 * time.Second}
)

func boolPtr(v bool) *bool { return &v }

var lexiconIndex *index.Index

const (
	defaultSearchLimit = 20
	maxSearchLimit     = 50
)

type EnquireLexiconArgs struct {
	Query      string `json:"query" jsonschema:"The keyword, prefix, or (when regex=true) RE2 regular expression to search for (diacritic-insensitive in standard mode, e.g., 'star', 'elendil', 'namarie')."`
	Language   string `json:"language,omitempty" jsonschema:"Optional Eldamo language filter (e.g., 'q' Late Quenya, 'nq' Neo-Quenya, 's' Sindarin, 'ns' Neo-Sindarin, 'p' Primitive Elvish, 'n' Noldorin, 't' Telerin, 'ad' Adunaic, or common names like 'quenya'/'sindarin'). Note: 'q'/'quenya' and 's'/'sindarin' filter strictly to Tolkien's late-period corpus and exclude Neo-Elvish unless include_neo=true, language='q,nq'/'s,ns', or language is omitted."`
	IncludeNeo bool   `json:"include_neo,omitempty" jsonschema:"When true, expands classical language filters to include their Neo-Elvish counterparts ('q'->'q,nq', 's'->'s,ns', 'p'->'p,np') so fan/Neo-Elvish neologisms are not hidden."`
	Speech     string `json:"speech,omitempty" jsonschema:"Optional part-of-speech code (e.g., 'n' noun, 'vb' verb, 'adj' adjective, 'adv' adverb, 'root', 'phrase', 'masc-name', 'fem-name', 'place-name', 'proper-name', 'suf', 'pref'). English names like 'noun' or 'verb' are also normalized."`
	Category   string `json:"category,omitempty" jsonschema:"Optional Eldamo semantic taxonomy category code (e.g., 'PW_SR' Stars, 'AN_BI' Birds, 'GR_PN' Pronouns). Use language='nq'/'ns' (or include_neo=true) for Neo-Elvish or speech='root' for roots."`
	SearchIn   string `json:"search_in,omitempty" jsonschema:"Field scope: 'all' (default: word, gloss, ngloss, and prose notes), 'head' (headword + glosses only), or 'notes' (prose notes and phonetic rules only, returning match_snippet excerpts)."`
	Regex      bool   `json:"regex,omitempty" jsonschema:"When true, interpret query as a case-insensitive linear-time Go RE2 regular expression (great for phonetic rules like '\\[sr\\]' or buried compound mentions in notes)."`
	Limit      int    `json:"limit,omitempty" jsonschema:"Maximum number of ranked matches to return per page (default 20, max 50). Use offset to paginate beyond 50 matches."`
	Offset     int    `json:"offset,omitempty" jsonschema:"Number of ranked matches to skip for pagination (default 0). Check 'total' and 'has_more' to fetch subsequent pages."`
}

type SemanticSearchArgs struct {
	Query      string `json:"query" jsonschema:"Natural-language concept, poetic image, or phrase to search semantically (e.g., 'melancholy sunset', 'shipbuilder of the western havens', 'library catalog')."`
	Language   string `json:"language,omitempty" jsonschema:"Optional Eldamo language filter ('q', 'nq', 's', 'ns', 'p', 'quenya', 'sindarin', or comma-separated 'q,nq'/'s,ns')."`
	IncludeNeo bool   `json:"include_neo,omitempty" jsonschema:"When true, expands classical language filters to include Neo-Elvish counterparts ('q'->'q,nq', 's'->'s,ns', 'p'->'p,np')."`
	Speech     string `json:"speech,omitempty" jsonschema:"Optional part-of-speech filter ('n', 'vb', 'adj', 'root', etc.). Non-lexical grammar/phonetic-rule entries are excluded by default unless explicitly requested here."`
	Category   string `json:"category,omitempty" jsonschema:"Optional Eldamo semantic taxonomy category code (e.g., 'PW_SR', 'AN_BI')."`
	Hybrid     *bool  `json:"hybrid,omitempty" jsonschema:"When true (default), fuses semantic similarity with deterministic keyword search via RRF (k=60) and a gentle era-tier tiebreaker."`
	Limit      int    `json:"limit,omitempty" jsonschema:"Maximum number of ranked conceptual matches to return (default 10, max 30)."`
}

type SemanticSearchEntry struct {
	*LexiconEntrySummary
	Similarity float32 `json:"similarity"`
}

type SemanticSearchResult struct {
	Count          int                    `json:"count"`
	Hybrid         bool                   `json:"hybrid"`
	EmbeddingModel string                 `json:"embedding_model"`
	Matches        []*SemanticSearchEntry `json:"matches"`
}

type GetWordDetailsArgs struct {
	ID string `json:"id" jsonschema:"The unique page-id of the word (e.g., '218765')"`
}

const maxBatchWordDetails = 20

type BatchGetWordDetailsArgs struct {
	IDs    []string `json:"ids" jsonschema:"List of 1 to 20 unique Eldamo page-IDs to fetch in a single call (e.g., ['1006418195', '162356279'])."`
	Fields []string `json:"fields,omitempty" jsonschema:"Optional projection mask limiting returned fields per entry (always includes 'id'; allowed: word, language, speech, gloss, ngloss, orthography, stem, tengwar, category, created, from, mark, neo_version, order, phone_col, phone_row, rule, vetted, notes, notes_cleaned, refs, derivs, elements, precursors). Omit to return full WordDetail objects."`
}

type BatchGetWordDetailsResult struct {
	Requested  int              `json:"requested"`
	FoundCount int              `json:"found_count"`
	MissingIDs []string         `json:"missing_ids,omitempty"`
	Words      []map[string]any `json:"words"`
}

type GetCognatesArgs struct {
	ID             string `json:"id" jsonschema:"The unique Eldamo page-ID of the word to find cross-branch cognates for (e.g., '2977430193' for Q. cirya¹)."`
	Language       string `json:"language,omitempty" jsonschema:"Optional Eldamo language filter for returned cognates (e.g., 's', 's,ns', 'q,nq', 't', 'ad'). Omit to group reflexes across all languages."`
	IncludeNeo     bool   `json:"include_neo,omitempty" jsonschema:"When true, expands classical language filters to include Neo-Elvish counterparts ('q'->'q,nq', 's'->'s,ns', 'p'->'p,np')."`
	MaxPerLanguage int    `json:"max_per_language,omitempty" jsonschema:"Maximum sibling reflexes to return per language group (default 8, max 20)."`
}

type CognateGroupSummary struct {
	Language string                 `json:"language"`
	Entries  []*LexiconEntrySummary `json:"entries"`
}

type GetCognatesResult struct {
	Found           bool                   `json:"found"`
	Word            *LexiconEntrySummary   `json:"word,omitempty"`
	SharedAncestors []*LexiconEntrySummary `json:"shared_ancestors,omitempty"`
	Groups          []CognateGroupSummary  `json:"groups"`
	Total           int                    `json:"total"`
}

type SearchPhoneticRulesArgs struct {
	From       string `json:"from,omitempty" jsonschema:"Optional source sound or cluster pattern (e.g., 'sr', 'nm', 'zm', 'zr', 'V̄CC'). Expands Eldamo '{...}' phoneme classes cleanly and also surfaces multi-stage developments noted in rule summaries (e.g., sr > zr > rr)."`
	To         string `json:"to,omitempty" jsonschema:"Optional resulting sound or cluster pattern (e.g., 'ss', 'nw', 'mm', 'V̆CC'). Expands Eldamo '{...}' phoneme classes."`
	Language   string `json:"language,omitempty" jsonschema:"Optional language filter (e.g., 'q,aq', 's,os', 'quenya', 'sindarin', 'ad'). Accepts single codes or arbitrary comma-separated combinations."`
	IncludeNeo bool   `json:"include_neo,omitempty" jsonschema:"When true, expands classical language filters to include Neo-Elvish counterparts."`
	Context    string `json:"context,omitempty" jsonschema:"Optional positional context filter: 'initial', 'medial', 'final', or 'cluster'."`
	Query      string `json:"query,omitempty" jsonschema:"Optional free-text keyword filter across full rule titles and prose notes (e.g., 'shortened', 'lenition', 'apocope', 'sr > zr')."`
	Limit      int    `json:"limit,omitempty" jsonschema:"Maximum number of matching phonetic rules to return (default 20, max 50)."`
}

type PhoneticRuleSummary struct {
	ID       string `json:"id"`
	Word     string `json:"word"`
	Language string `json:"language"`
	From     string `json:"from,omitempty"`
	Rule     string `json:"rule,omitempty"`
	PhoneCol int    `json:"phone_col,omitempty"`
	PhoneRow int    `json:"phone_row,omitempty"`
	Excerpt  string `json:"excerpt,omitempty"`
}

type SearchPhoneticRulesResult struct {
	Total int                    `json:"total"`
	Count int                    `json:"count"`
	Rules []*PhoneticRuleSummary `json:"rules"`
}

type GetDerivationsArgs struct {
	ID        string `json:"id" jsonschema:"The unique page-id of the word (e.g., '218765')"`
	Direction string `json:"direction,omitempty" jsonschema:"The direction of derivation: 'ancestors' (what this word was derived from) or 'descendants' (what words were derived from this word). Defaults to 'descendants'."`
}

type GetRootAnchorsArgs struct {
	ID string `json:"id" jsonschema:"The unique page-id of the root or base word (e.g., '2071154627' for root LIK)"`
}

type GetEtymologyGraphArgs struct {
	IDs       []string `json:"ids" jsonschema:"One or more Eldamo page IDs to anchor the etymological lineage graph (e.g., ['662130851', '1583596137'])"`
	Direction string   `json:"direction,omitempty" jsonschema:"Traversal direction: 'ancestors', 'descendants', or 'both' (defaults to 'both')"`
	MaxDepth  int      `json:"max_depth,omitempty" jsonschema:"Maximum derivation hops from seed IDs (default 3, max 6)"`
	Format    string   `json:"format,omitempty" jsonschema:"Output format: 'json' (default), 'dot' (semantic Graphviz DOT for Mithlond/Lustrous themes), or 'both'"`
	Title     string   `json:"title,omitempty" jsonschema:"Optional diagram title when format includes 'dot'"`
}

type CheckPhonotacticsArgs struct {
	Word     string   `json:"word" jsonschema:"The candidate Quenya or Sindarin word (or hyphenated compound) to validate."`
	Language string   `json:"language" jsonschema:"Target Elvish language: 'q'/'nq'/'quenya' for Quenya or 's'/'ns'/'sindarin' for Sindarin."`
	Elements []string `json:"elements,omitempty" jsonschema:"Optional list of constituent Eldamo page-IDs or headwords (e.g., ['cair', 'dant'] or ['1507132685', '1731569362']) to enable compound boundary, Sindarin lenition/nasal-block, vowel-shortening, and verb-gerund checks."`
}

type GetMorphologicalParadigmArgs struct {
	ID       string `json:"id,omitempty" jsonschema:"Optional Eldamo page-ID of an attested word (e.g., '1507132685' for S. cair, '610050725' for Q. rac-, '3118961593' for MQ. andon, '3636684693' for NS. rag-)."`
	Word     string `json:"word,omitempty" jsonschema:"Optional headword or unattested candidate coinage when 'id' is omitted (e.g., 'reston')."`
	Language string `json:"language,omitempty" jsonschema:"Target language ('q'/'nq'/'quenya' or 's'/'ns'/'sindarin'); required when 'word' is an unattested coinage."`
	Speech   string `json:"speech,omitempty" jsonschema:"Optional part-of-speech hint for unattested coinages ('n'/'noun' or 'vb'/'verb'; inferred from trailing '-' when omitted)."`
	Stem     string `json:"stem,omitempty" jsonschema:"Optional explicit oblique stem override for nouns (e.g., 'restond-' for candidate 'reston' -> plural 'restondi')."`
}

type RenderElvishAudioArgs struct {
	Text     string  `json:"text" jsonschema:"The Elvish word or phrase to pronounce."`
	Voice    string  `json:"voice,omitempty" jsonschema:"Optional voice identifier. Recommended: 'ef_dora' (default, pure monophthongs & crisp alveolar tap), 'if_sara' (Sindarin/verse), 'bf_emma' (British RP), 'em_alex', 'im_nicola', 'ff_siwis' (legacy 'sarah', 'bella', 'adam' also supported)."`
	Speed    float64 `json:"speed,omitempty" jsonschema:"Optional playback speed, default 0.8."`
	Language string  `json:"language,omitempty" jsonschema:"Optional Elvish language mode ('quenya' or 'sindarin'; also accepts Eldamo codes 'q'/'nq'/'s'/'ns') for accurate hiatus, consonantal y, and final -f rules."`
	IPAOnly  bool    `json:"ipa_only,omitempty" jsonschema:"When true, returns canonical Appendix E IPA, Kokoro phonemes, syllabification, and primary stress computed locally without calling the remote TTS service (no audio_url; works offline and during TTS outages)."`
}

type RenderElvishAudioResult struct {
	Text              string  `json:"text"`
	Voice             string  `json:"voice,omitempty"`
	Speed             float64 `json:"speed,omitempty"`
	Language          string  `json:"language,omitempty"`
	Phonemes          string  `json:"phonemes"`
	CanonicalPhonemes string  `json:"canonical_phonemes,omitempty"`
	Syllables         string  `json:"syllables,omitempty"`
	Stress            string  `json:"stress,omitempty"`
	Source            string  `json:"source,omitempty"`
	AudioURL          string  `json:"audio_url,omitempty"`
}

// LexiconEntrySummary is a compact projection of index.FlatWord used by list
// tools (enquire_lexicon, get_derivations, get_root_anchors) that omits raw
// HTML and multi-KB etymology notes to keep MCP responses small. Full notes
// are available via get_word_details(id) or eldamo://word/{id}.
type LexiconEntrySummary struct {
	ID         string   `json:"id"`
	Word       string   `json:"word"`
	Language   string   `json:"language"`
	Speech     string   `json:"speech"`
	Gloss      string   `json:"gloss,omitempty"`
	NGloss     string   `json:"ngloss,omitempty"`
	Stem       string   `json:"stem,omitempty"`
	Tengwar    string   `json:"tengwar,omitempty"`
	Category   string   `json:"category,omitempty"`
	Mark       string   `json:"mark,omitempty"`
	Vetted       string   `json:"vetted,omitempty"`
	Derivs       []string `json:"derivs,omitempty"`
	Elements     []string `json:"elements,omitempty"`
	Precursors   []string `json:"precursors,omitempty"`
	MatchSnippet string   `json:"match_snippet,omitempty"`
}

// WordDetail is the structured detail view for get_word_details. It includes
// all metadata and plain-text notes_cleaned while omitting redundant raw HTML
// notes whenever notes_cleaned is populated.
type WordDetail struct {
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
	Elements     []string `json:"elements,omitempty"`
	Precursors   []string `json:"precursors,omitempty"`
}

func summarizeWord(w *index.FlatWord) *LexiconEntrySummary {
	if w == nil {
		return nil
	}
	return &LexiconEntrySummary{
		ID:         w.ID,
		Word:       w.Word,
		Language:   w.Language,
		Speech:     w.Speech,
		Gloss:      w.Gloss,
		NGloss:     w.NGloss,
		Stem:       w.Stem,
		Tengwar:    w.Tengwar,
		Category:   w.Category,
		Mark:       w.Mark,
		Vetted:     w.Vetted,
		Derivs:     w.Derivs,
		Elements:   w.Elements,
		Precursors: w.Precursors,
	}
}

func summarizeWords(words []*index.FlatWord) []*LexiconEntrySummary {
	out := make([]*LexiconEntrySummary, 0, len(words))
	for _, w := range words {
		out = append(out, summarizeWord(w))
	}
	return out
}

func wordDetailFromFlat(w *index.FlatWord) *WordDetail {
	if w == nil {
		return nil
	}
	rawNotes := ""
	if w.NotesCleaned == "" {
		rawNotes = w.Notes
	}
	return &WordDetail{
		ID:           w.ID,
		Word:         w.Word,
		Language:     w.Language,
		Speech:       w.Speech,
		Gloss:        w.Gloss,
		NGloss:       w.NGloss,
		Orthography:  w.Orthography,
		Stem:         w.Stem,
		Tengwar:      w.Tengwar,
		Category:     w.Category,
		Created:      w.Created,
		From:         w.From,
		Mark:         w.Mark,
		NeoVersion:   w.NeoVersion,
		Order:        w.Order,
		PhoneCol:     w.PhoneCol,
		PhoneRow:     w.PhoneRow,
		Rule:         w.Rule,
		Vetted:       w.Vetted,
		Notes:        rawNotes,
		NotesCleaned: w.NotesCleaned,
		Refs:         w.Refs,
		Derivs:       w.Derivs,
		Elements:     w.Elements,
		Precursors:   w.Precursors,
	}
}

// isStructuredFirstClient reports whether the caller negotiated MCP 2026-07-28
// (via the MCP-Protocol-Version HTTP header or JSON-RPC _meta), indicating it
// natively consumes structuredContent and should receive a concise summary
// (<= 1 KiB) in content[0].text rather than a duplicated prose/DOT payload.
func isStructuredFirstClient(req *mcp.CallToolRequest) bool {
	if req == nil {
		return false
	}
	if req.Extra != nil && req.Extra.Header != nil {
		if v := strings.TrimSpace(req.Extra.Header.Get("MCP-Protocol-Version")); v >= "2026-07-28" {
			return true
		}
	}
	if req.Params != nil {
		if meta := req.Params.GetMeta(); meta != nil {
			if v, ok := meta["io.modelcontextprotocol/protocolVersion"].(string); ok && strings.TrimSpace(v) >= "2026-07-28" {
				return true
			}
		}
	}
	return false
}

// truncateRunes returns s truncated to at most maxRunes Unicode runes with an
// ellipsis suffix when truncated.
func truncateRunes(s string, maxRunes int) (string, bool) {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s, false
	}
	return strings.TrimSpace(string(runes[:maxRunes])) + "…", true
}

func formatSummaryLine(s *LexiconEntrySummary) string {
	gloss := s.Gloss
	if gloss == "" {
		gloss = s.NGloss
	}
	var line string
	if gloss != "" {
		line = fmt.Sprintf("- [%s] %s (%s, %s): %s", s.ID, s.Word, s.Language, s.Speech, gloss)
	} else {
		line = fmt.Sprintf("- [%s] %s (%s, %s)", s.ID, s.Word, s.Language, s.Speech)
	}
	if s.MatchSnippet != "" {
		line += fmt.Sprintf("  |  note match: %q", s.MatchSnippet)
	}
	return line
}

type EnquireLexiconResult struct {
	Total   int                    `json:"total"`
	Count   int                    `json:"count"`
	Offset  int                    `json:"offset,omitempty"`
	HasMore bool                   `json:"has_more,omitempty"`
	Matches []*LexiconEntrySummary `json:"matches"`
}

type GetWordDetailsResult struct {
	Found bool        `json:"found"`
	Word  *WordDetail `json:"word,omitempty"`
}

type GetDerivationsResult struct {
	ID        string                 `json:"id"`
	Direction string                 `json:"direction"`
	Count     int                    `json:"count"`
	Results   []*LexiconEntrySummary `json:"results"`
}

type GetRootAnchorsResult struct {
	ID      string                 `json:"id"`
	Count   int                    `json:"count"`
	Anchors []*LexiconEntrySummary `json:"anchors"`
}

type GetEtymologyGraphResult struct {
	Graph *index.EtymologyGraph `json:"graph,omitempty"`
	DOT   string                `json:"dot,omitempty"`
}

func normalizeTTSLanguage(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return ""
	case "q", "nq", "quenya":
		return "quenya"
	case "s", "ns", "sindarin":
		return "sindarin"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func renderElvishAudioHandler(ctx context.Context, req *mcp.CallToolRequest, args RenderElvishAudioArgs) (*mcp.CallToolResult, *RenderElvishAudioResult, error) {
	claims, ok := ClaimsFromContext(ctx)
	language := normalizeTTSLanguage(args.Language)

	if args.IPAOnly {
		if !ok || (!authorizeScopes(claims, "lexicon:read") && !authorizeScopes(claims, "audio:generate")) {
			log.Printf("[Tool Result] render_elvish_audio (ipa_only): rejected: missing required scope lexicon:read or audio:generate")
			return &mcp.CallToolResult{
				Content: []mcp.Content{
					&mcp.TextContent{Text: "Error: insufficient scope — IPA analysis requires 'lexicon:read' or 'audio:generate' scope."},
				},
				IsError: true,
			}, nil, nil
		}
		text := strings.TrimSpace(args.Text)
		if text == "" {
			return &mcp.CallToolResult{
				Content: []mcp.Content{
					&mcp.TextContent{Text: "Error: text cannot be empty."},
				},
				IsError: true,
			}, nil, nil
		}
		log.Printf("[Tool Call] render_elvish_audio: text=%q (ipa_only=true, language=%q)", text, language)
		pros := phonology.AnalyzeText(text, language)
		log.Printf("[Tool Result] render_elvish_audio: local_g2p for %q (language=%q, syllables=%q, canonical=%q, phonemes=%q)",
			text, language, pros.Syllables, pros.CanonicalPhonemes, pros.KokoroPhonemes)

		var sb strings.Builder
		fmt.Fprintf(&sb, "Appendix E pronunciation for %q (ipa_only", text)
		if language != "" {
			fmt.Fprintf(&sb, ", language: %s", language)
		}
		sb.WriteString(").\n")
		if pros.CanonicalPhonemes != "" {
			fmt.Fprintf(&sb, "\nCanonical IPA: %s", pros.CanonicalPhonemes)
		}
		if pros.Syllables != "" {
			fmt.Fprintf(&sb, "\nSyllables: %s", pros.Syllables)
		}
		if pros.Stress != "" {
			fmt.Fprintf(&sb, "\nStress: %s", pros.Stress)
		}
		fmt.Fprintf(&sb, "\nKokoro Phonemes: %s", pros.KokoroPhonemes)

		result := &RenderElvishAudioResult{
			Text:              text,
			Language:          language,
			Phonemes:          pros.KokoroPhonemes,
			CanonicalPhonemes: pros.CanonicalPhonemes,
			Syllables:         pros.Syllables,
			Stress:            pros.Stress,
			Source:            "local_g2p",
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: sb.String()},
			},
		}, result, nil
	}

	if !ok || !authorizeScopes(claims, "audio:generate") {
		log.Printf("[Tool Result] render_elvish_audio: rejected: missing required scope audio:generate")
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: "Error: insufficient scope — rendering Elvish audio requires the 'audio:generate' scope."},
			},
			IsError: true,
		}, nil, nil
	}

	voice := strings.TrimSpace(args.Voice)
	if voice == "" {
		voice = "ef_dora"
	}
	speed := args.Speed
	if speed == 0 {
		speed = 0.8 // Default to slightly slower
	}

	log.Printf("[Tool Call] render_elvish_audio: text=%q (voice=%q, speed=%.1f, language=%q, ipa_only=false)", args.Text, voice, speed, language)

	ttsURL := strings.TrimRight(strings.TrimSpace(os.Getenv("ELVISH_TTS_URL")), "/")
	if ttsURL == "" {
		log.Printf("[Tool Result] render_elvish_audio: error: ELVISH_TTS_URL not configured")
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: "Error: ELVISH_TTS_URL not configured (tip: pass ipa_only=true for offline Appendix E IPA, syllables, and stress)."},
			},
			IsError: true,
		}, nil, nil
	}

	payload := map[string]any{
		"text":  args.Text,
		"voice": voice,
		"speed": speed,
	}
	if language != "" {
		payload["language"] = language
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, nil, fmt.Errorf("marshaling TTS payload: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, ttsURL+"/api/g2p", bytes.NewBuffer(body))
	if err != nil {
		return nil, nil, fmt.Errorf("creating TTS request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := ttsHTTPClient.Do(httpReq)
	if err != nil {
		log.Printf("[Tool Result] render_elvish_audio: failed to call TTS service: %v", err)
		return nil, nil, fmt.Errorf("failed to call TTS service (hint: pass ipa_only=true for offline IPA/stress): %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		errSnippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		detail := strings.TrimSpace(string(errSnippet))
		var apiErr struct {
			Detail string `json:"detail"`
		}
		if json.Unmarshal(errSnippet, &apiErr) == nil && apiErr.Detail != "" {
			detail = apiErr.Detail
		}
		log.Printf("[Tool Result] render_elvish_audio: TTS service returned status %d: %s", resp.StatusCode, detail)
		hint := ""
		if resp.StatusCode >= 500 {
			hint = " (hint: pass ipa_only=true for offline IPA/stress)"
		}
		if detail != "" {
			return nil, nil, fmt.Errorf("TTS service returned status %d: %s%s", resp.StatusCode, detail, hint)
		}
		return nil, nil, fmt.Errorf("TTS service returned status: %d%s", resp.StatusCode, hint)
	}

	var ttsResp struct {
		AudioURL          string `json:"audio_url"`
		Phonemes          string `json:"phonemes"`
		CanonicalPhonemes string `json:"canonical_phonemes"`
		Syllables         string `json:"syllables"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&ttsResp); err != nil {
		log.Printf("[Tool Result] render_elvish_audio: failed to decode response: %v", err)
		return nil, nil, fmt.Errorf("failed to decode TTS response: %w", err)
	}

	localPros := phonology.AnalyzeText(args.Text, language)
	fullAudioURL := ttsURL + ttsResp.AudioURL
	log.Printf("[Tool Result] render_elvish_audio: synthesized for %q (voice=%q, language=%q, canonical=%q, phonemes=%q, audio_url=%q)",
		args.Text, voice, language, ttsResp.CanonicalPhonemes, ttsResp.Phonemes, fullAudioURL)

	var sb strings.Builder
	fmt.Fprintf(&sb, "Synthesized pronunciation for %q (voice: %s, speed: %.1f", args.Text, voice, speed)
	if language != "" {
		fmt.Fprintf(&sb, ", language: %s", language)
	}
	sb.WriteString(").\n")
	if ttsResp.CanonicalPhonemes != "" {
		fmt.Fprintf(&sb, "\nCanonical IPA: %s", ttsResp.CanonicalPhonemes)
	}
	if ttsResp.Syllables != "" {
		fmt.Fprintf(&sb, "\nSyllables: %s", ttsResp.Syllables)
	}
	if localPros.Stress != "" {
		fmt.Fprintf(&sb, "\nStress: %s", localPros.Stress)
	}
	fmt.Fprintf(&sb, "\nKokoro Phonemes: %s\nAudio URL: %s", ttsResp.Phonemes, fullAudioURL)

	result := &RenderElvishAudioResult{
		Text:              args.Text,
		Voice:             voice,
		Speed:             speed,
		Language:          language,
		Phonemes:          ttsResp.Phonemes,
		CanonicalPhonemes: ttsResp.CanonicalPhonemes,
		Syllables:         ttsResp.Syllables,
		Stress:            localPros.Stress,
		Source:            "tts_service",
		AudioURL:          fullAudioURL,
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: sb.String()},
		},
	}, result, nil
}

func enquireLexiconHandler(ctx context.Context, req *mcp.CallToolRequest, args EnquireLexiconArgs) (*mcp.CallToolResult, *EnquireLexiconResult, error) {
	query := strings.TrimSpace(args.Query)
	resolvedLangs, unknownLangs := lexiconIndex.ResolveLanguages(args.Language, args.IncludeNeo)
	resolvedSpeech := lexiconIndex.ResolveSpeech(args.Speech)
	resolvedCat := index.NormalizeCategory(args.Category)
	searchIn := strings.ToLower(strings.TrimSpace(args.SearchIn))
	if searchIn == "" {
		searchIn = "all"
	}

	var filters []string
	if len(resolvedLangs) > 0 {
		filters = append(filters, fmt.Sprintf("languages=%q", strings.Join(resolvedLangs, ",")))
	}
	if args.IncludeNeo {
		filters = append(filters, "include_neo=true")
	}
	if resolvedSpeech != "" {
		filters = append(filters, fmt.Sprintf("speech=%q", resolvedSpeech))
	}
	if resolvedCat != "" {
		filters = append(filters, fmt.Sprintf("category=%q", resolvedCat))
	}
	if searchIn != "all" {
		filters = append(filters, fmt.Sprintf("search_in=%q", searchIn))
	}
	if args.Regex {
		filters = append(filters, "regex=true")
	}
	if args.Offset > 0 {
		filters = append(filters, fmt.Sprintf("offset=%d", args.Offset))
	}
	filterStr := "none"
	if len(filters) > 0 {
		filterStr = strings.Join(filters, ", ")
	}

	log.Printf("[Tool Call] enquire_lexicon: query=%q (filters: %s)", query, filterStr)
	if query == "" {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: "Error: query cannot be empty"},
			},
			IsError: true,
		}, nil, nil
	}

	if len(unknownLangs) > 0 {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("Error: unknown language filter %q. Common Eldamo codes: q (Quenya), nq (Neo-Quenya), s (Sindarin), ns (Neo-Sindarin), p (Primitive Elvish), n (Noldorin), t (Telerin), ad (Adunaic); combine with comma ('q,nq') or set include_neo=true.", strings.Join(unknownLangs, ", "))},
			},
			IsError: true,
		}, nil, nil
	}
	if resolvedSpeech != "" && !lexiconIndex.HasSpeech(resolvedSpeech) {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("Error: unknown speech filter %q. Common Eldamo codes: n (noun), vb (verb), adj (adjective), adv (adverb), root, phrase, masc-name, fem-name, place-name, proper-name, suf, pref.", args.Speech)},
			},
			IsError: true,
		}, nil, nil
	}
	if resolvedCat != "" && !lexiconIndex.HasCategory(resolvedCat) {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("Error: unknown category filter %q. Category uses Eldamo semantic taxonomy codes (e.g., PW_SR for Stars, AN_BI for Birds, GR_PN for Pronouns); use language='nq'/'ns' (or include_neo=true) for Neo-Elvish or speech='root' for roots.", args.Category)},
			},
			IsError: true,
		}, nil, nil
	}
	if args.Offset < 0 {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: "Error: offset cannot be negative"},
			},
			IsError: true,
		}, nil, nil
	}

	combined, err := lexiconIndex.SearchWithOptions(query, index.SearchOptions{
		Languages: resolvedLangs,
		Speech:    resolvedSpeech,
		Category:  resolvedCat,
		SearchIn:  searchIn,
		Regex:     args.Regex,
	})
	if err != nil {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("Error: %v", err)},
			},
			IsError: true,
		}, nil, nil
	}
	if len(combined) == 0 {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("No matches found for query %q with the specified filters.", query)},
			},
		}, &EnquireLexiconResult{Total: 0, Count: 0, Offset: args.Offset, HasMore: false, Matches: []*LexiconEntrySummary{}}, nil
	}

	// Apply requested limit (default 20, capped at 50) and offset pagination.
	maxResults := args.Limit
	if maxResults <= 0 {
		maxResults = defaultSearchLimit
	}
	if maxResults > maxSearchLimit {
		maxResults = maxSearchLimit
	}
	offset := args.Offset
	if offset >= len(combined) {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("Found %d total matches, but offset %d is beyond the last result.", len(combined), offset)},
			},
		}, &EnquireLexiconResult{Total: len(combined), Count: 0, Offset: offset, HasMore: false, Matches: []*LexiconEntrySummary{}}, nil
	}

	end := min(offset+maxResults, len(combined))
	page := combined[offset:end]
	hasMore := end < len(combined)
	summaries := make([]*LexiconEntrySummary, len(page))
	for i, m := range page {
		s := summarizeWord(m.Word)
		s.MatchSnippet = m.MatchSnippet
		summaries[i] = s
	}

	var sb strings.Builder
	if offset > 0 || hasMore {
		fmt.Fprintf(&sb, "Found %d matches (showing %d–%d of %d", len(combined), offset+1, end, len(combined))
		if hasMore {
			fmt.Fprintf(&sb, "; pass offset=%d for next page or narrow with filters", end)
		}
		sb.WriteString("):\n")
	} else {
		fmt.Fprintf(&sb, "Found %d matches:\n", len(combined))
	}
	textPreviewCount := len(summaries)
	if isStructuredFirstClient(req) && textPreviewCount > 8 {
		// Keep content[0].text concise (< 1 KiB) for MCP 2026-07-28 clients;
		// all ranked summaries are present in structuredContent.matches.
		textPreviewCount = 8
	}
	for _, s := range summaries[:textPreviewCount] {
		sb.WriteString(formatSummaryLine(s))
		sb.WriteByte('\n')
	}
	if textPreviewCount < len(summaries) {
		fmt.Fprintf(&sb, "… plus %d more matches in structuredContent.matches.\n", len(summaries)-textPreviewCount)
	}
	sb.WriteString("\nCall get_word_details(id) or read eldamo://word/{id} for complete Eldamo notes and citations.")

	log.Printf("[Tool Result] enquire_lexicon: found %d matches (returned %d at offset=%d) for query=%q", len(combined), len(summaries), offset, query)
	out := &EnquireLexiconResult{
		Total:   len(combined),
		Count:   len(summaries),
		Offset:  offset,
		HasMore: hasMore,
		Matches: summaries,
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: sb.String()},
		},
	}, out, nil
}

func semanticSearchLexiconHandler(ctx context.Context, req *mcp.CallToolRequest, args SemanticSearchArgs) (*mcp.CallToolResult, *SemanticSearchResult, error) {
	if !semanticSearchEnabled() {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: "Error: semantic search is not configured on this server"},
			},
			IsError: true,
		}, nil, nil
	}

	query := strings.TrimSpace(args.Query)
	if query == "" {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: "Error: query cannot be empty"},
			},
			IsError: true,
		}, nil, nil
	}

	resolvedLangs, unknownLangs := lexiconIndex.ResolveLanguages(args.Language, args.IncludeNeo)
	if len(unknownLangs) > 0 {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("Error: unknown language filter %q.", strings.Join(unknownLangs, ", "))},
			},
			IsError: true,
		}, nil, nil
	}
	resolvedSpeech := lexiconIndex.ResolveSpeech(args.Speech)
	if resolvedSpeech != "" && !lexiconIndex.HasSpeech(resolvedSpeech) {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("Error: unknown speech filter %q.", args.Speech)},
			},
			IsError: true,
		}, nil, nil
	}
	resolvedCat := index.NormalizeCategory(args.Category)
	if resolvedCat != "" && !lexiconIndex.HasCategory(resolvedCat) {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("Error: unknown category filter %q.", args.Category)},
			},
			IsError: true,
		}, nil, nil
	}

	hybrid := true
	if args.Hybrid != nil {
		hybrid = *args.Hybrid
	}

	var filters []string
	if len(resolvedLangs) > 0 {
		filters = append(filters, fmt.Sprintf("languages=%q", strings.Join(resolvedLangs, ",")))
	}
	if args.IncludeNeo {
		filters = append(filters, "include_neo=true")
	}
	if resolvedSpeech != "" {
		filters = append(filters, fmt.Sprintf("speech=%q", resolvedSpeech))
	}
	if resolvedCat != "" {
		filters = append(filters, fmt.Sprintf("category=%q", resolvedCat))
	}
	filters = append(filters, fmt.Sprintf("hybrid=%v", hybrid))
	if args.Limit > 0 {
		filters = append(filters, fmt.Sprintf("limit=%d", args.Limit))
	}
	log.Printf("[Tool Call] semantic_search_lexicon: query=%q (filters: %s)", query, strings.Join(filters, ", "))

	tEmb := time.Now()
	qVec, cacheHit, err := queryEmbedder.EmbedQuery(ctx, query)
	embedMs := time.Since(tEmb).Milliseconds()
	if err != nil {
		log.Printf("[Tool Result] semantic_search_lexicon: embedding failed for %q: %v", query, err)
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("Error: failed to embed query: %v", err)},
			},
			IsError: true,
		}, nil, nil
	}

	tScan := time.Now()
	matches, err := lexiconIndex.SemanticSearch(vectorIndex, query, qVec, index.VectorSearchOptions{
		Languages: resolvedLangs,
		Speech:    resolvedSpeech,
		Category:  resolvedCat,
		Hybrid:    hybrid,
		Limit:     args.Limit,
	})
	scanMs := time.Since(tScan).Milliseconds()
	if err != nil {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("Error: %v", err)},
			},
			IsError: true,
		}, nil, nil
	}

	slog.Info("mcp semantic search completed",
		"event", "mcp_semantic_search",
		"query", query,
		"languages", strings.Join(resolvedLangs, ","),
		"speech", resolvedSpeech,
		"category", resolvedCat,
		"hybrid", hybrid,
		"cache_hit", cacheHit,
		"embedding_ms", embedMs,
		"scan_ms", scanMs,
		"result_count", len(matches),
		"model", queryEmbedder.ModelName(),
	)

	entries := make([]*SemanticSearchEntry, len(matches))
	for i, m := range matches {
		entries[i] = &SemanticSearchEntry{
			LexiconEntrySummary: summarizeWord(m.Word),
			Similarity:          float32(math.Round(float64(m.Similarity)*10000) / 10000),
		}
	}

	if len(entries) == 0 {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("No conceptual matches found for %q with the specified filters.", query)},
			},
		}, &SemanticSearchResult{Count: 0, Hybrid: hybrid, EmbeddingModel: queryEmbedder.ModelName(), Matches: []*SemanticSearchEntry{}}, nil
	}

	var sb strings.Builder
	mode := "hybrid RRF"
	if !hybrid {
		mode = "pure semantic"
	}
	fmt.Fprintf(&sb, "Found %d conceptual matches (%s):\n", len(entries), mode)
	previewCount := len(entries)
	if isStructuredFirstClient(req) && previewCount > 8 {
		previewCount = 8
	}
	for _, e := range entries[:previewCount] {
		fmt.Fprintf(&sb, "%s [sim=%.3f]\n", formatSummaryLine(e.LexiconEntrySummary), e.Similarity)
	}
	if previewCount < len(entries) {
		fmt.Fprintf(&sb, "… plus %d more matches in structuredContent.matches.\n", len(entries)-previewCount)
	}
	sb.WriteString("\nCall get_word_details(id) or read eldamo://word/{id} for complete Eldamo notes and citations.")

	out := &SemanticSearchResult{
		Count:          len(entries),
		Hybrid:         hybrid,
		EmbeddingModel: queryEmbedder.ModelName(),
		Matches:        entries,
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: sb.String()},
		},
	}, out, nil
}

func getWordDetailsHandler(ctx context.Context, req *mcp.CallToolRequest, args GetWordDetailsArgs) (*mcp.CallToolResult, *GetWordDetailsResult, error) {
	id := strings.TrimSpace(args.ID)
	log.Printf("[Tool Call] get_word_details: id=%q", id)
	if id == "" {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: "Error: id cannot be empty"},
			},
			IsError: true,
		}, nil, nil
	}

	word, found := lexiconIndex.GetWord(id)
	if !found {
		log.Printf("[Tool Result] get_word_details: word ID %q not found", id)
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("Word with ID %q not found.", id)},
			},
		}, &GetWordDetailsResult{Found: false}, nil
	}

	detail := wordDetailFromFlat(word)
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s (%s, %s) [id=%s]\n", detail.Word, detail.Language, detail.Speech, detail.ID)
	if detail.Gloss != "" {
		fmt.Fprintf(&sb, "Gloss: %s\n", detail.Gloss)
	}
	if detail.NGloss != "" && detail.NGloss != detail.Gloss {
		fmt.Fprintf(&sb, "Neo-Gloss: %s\n", detail.NGloss)
	}
	if detail.Stem != "" {
		fmt.Fprintf(&sb, "Stem: %s\n", detail.Stem)
	}
	if detail.Tengwar != "" {
		fmt.Fprintf(&sb, "Tengwar: %s\n", detail.Tengwar)
	}
	if detail.Category != "" {
		fmt.Fprintf(&sb, "Category: %s\n", detail.Category)
	}
	if len(detail.Derivs) > 0 {
		fmt.Fprintf(&sb, "Derivs: %s\n", strings.Join(detail.Derivs, ", "))
	}
	notesText := detail.NotesCleaned
	if notesText == "" {
		notesText = detail.Notes
	}
	if notesText != "" {
		if isStructuredFirstClient(req) {
			if preview, truncated := truncateRunes(notesText, 240); truncated {
				fmt.Fprintf(&sb, "\nNotes preview: %s\n(Full verbatim notes — %d chars — provided in structuredContent.word.notes_cleaned.)", preview, len(notesText))
			} else {
				fmt.Fprintf(&sb, "\nNotes:\n%s", notesText)
			}
		} else {
			fmt.Fprintf(&sb, "\nNotes:\n%s", notesText)
		}
	}

	log.Printf("[Tool Result] get_word_details: found details for word ID %q", id)
	out := &GetWordDetailsResult{Found: true, Word: detail}
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: sb.String()},
		},
	}, out, nil
}

var allowedWordDetailFields = map[string]bool{
	"id": true, "word": true, "language": true, "speech": true,
	"gloss": true, "ngloss": true, "orthography": true, "stem": true,
	"tengwar": true, "category": true, "created": true, "from": true,
	"mark": true, "neo_version": true, "order": true, "phone_col": true,
	"phone_row": true, "rule": true, "vetted": true, "notes": true,
	"notes_cleaned": true, "refs": true, "derivs": true, "elements": true,
	"precursors": true,
}

func wordDetailToMap(d *WordDetail, fields []string) map[string]any {
	full := make(map[string]any, 16)
	full["id"] = d.ID
	full["word"] = d.Word
	full["language"] = d.Language
	full["speech"] = d.Speech
	if d.Gloss != "" {
		full["gloss"] = d.Gloss
	}
	if d.NGloss != "" {
		full["ngloss"] = d.NGloss
	}
	if d.Orthography != "" {
		full["orthography"] = d.Orthography
	}
	if d.Stem != "" {
		full["stem"] = d.Stem
	}
	if d.Tengwar != "" {
		full["tengwar"] = d.Tengwar
	}
	if d.Category != "" {
		full["category"] = d.Category
	}
	if d.Created != "" {
		full["created"] = d.Created
	}
	if d.From != "" {
		full["from"] = d.From
	}
	if d.Mark != "" {
		full["mark"] = d.Mark
	}
	if d.NeoVersion != "" {
		full["neo_version"] = d.NeoVersion
	}
	if d.Order != 0 {
		full["order"] = d.Order
	}
	if d.PhoneCol != 0 {
		full["phone_col"] = d.PhoneCol
	}
	if d.PhoneRow != 0 {
		full["phone_row"] = d.PhoneRow
	}
	if d.Rule != "" {
		full["rule"] = d.Rule
	}
	if d.Vetted != "" {
		full["vetted"] = d.Vetted
	}
	if d.Notes != "" {
		full["notes"] = d.Notes
	}
	if d.NotesCleaned != "" {
		full["notes_cleaned"] = d.NotesCleaned
	}
	if len(d.Refs) > 0 {
		full["refs"] = d.Refs
	}
	if len(d.Derivs) > 0 {
		full["derivs"] = d.Derivs
	}
	if len(d.Elements) > 0 {
		full["elements"] = d.Elements
	}
	if len(d.Precursors) > 0 {
		full["precursors"] = d.Precursors
	}

	if len(fields) == 0 {
		return full
	}
	projected := map[string]any{"id": d.ID}
	for _, f := range fields {
		if v, ok := full[f]; ok {
			projected[f] = v
		}
	}
	return projected
}

func batchGetWordDetailsHandler(ctx context.Context, req *mcp.CallToolRequest, args BatchGetWordDetailsArgs) (*mcp.CallToolResult, *BatchGetWordDetailsResult, error) {
	seen := make(map[string]bool, len(args.IDs))
	ids := make([]string, 0, len(args.IDs))
	for _, raw := range args.IDs {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}

	log.Printf("[Tool Call] batch_get_word_details: count=%d, fields=%v", len(ids), args.Fields)
	if len(ids) == 0 {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: "Error: ids must contain at least one Eldamo page-ID"},
			},
			IsError: true,
		}, nil, nil
	}
	if len(ids) > maxBatchWordDetails {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("Error: too many ids (%d); maximum per call is %d", len(ids), maxBatchWordDetails)},
			},
			IsError: true,
		}, nil, nil
	}

	var normFields []string
	var invalidFields []string
	for _, raw := range args.Fields {
		f := strings.ToLower(strings.TrimSpace(raw))
		if f == "" {
			continue
		}
		if !allowedWordDetailFields[f] {
			invalidFields = append(invalidFields, raw)
			continue
		}
		normFields = append(normFields, f)
	}
	if len(invalidFields) > 0 {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("Error: unknown field(s) %q. Allowed fields: id, word, language, speech, gloss, ngloss, orthography, stem, tengwar, category, created, from, mark, neo_version, order, phone_col, phone_row, rule, vetted, notes, notes_cleaned, refs, derivs, elements, precursors.", strings.Join(invalidFields, ", "))},
			},
			IsError: true,
		}, nil, nil
	}

	words := make([]map[string]any, 0, len(ids))
	var missing []string
	var summaries []*LexiconEntrySummary
	for _, id := range ids {
		w, found := lexiconIndex.GetWord(id)
		if !found {
			missing = append(missing, id)
			continue
		}
		detail := wordDetailFromFlat(w)
		words = append(words, wordDetailToMap(detail, normFields))
		summaries = append(summaries, summarizeWord(w))
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "Fetched %d/%d word details", len(words), len(ids))
	if len(normFields) > 0 {
		fmt.Fprintf(&sb, " (fields: %s)", strings.Join(normFields, ", "))
	}
	if len(missing) > 0 {
		fmt.Fprintf(&sb, "; missing IDs: %s", strings.Join(missing, ", "))
	}
	sb.WriteString(":\n")

	previewCount := len(summaries)
	if isStructuredFirstClient(req) && previewCount > 8 {
		previewCount = 8
	}
	for _, s := range summaries[:previewCount] {
		sb.WriteString(formatSummaryLine(s))
		sb.WriteByte('\n')
	}
	if previewCount < len(summaries) {
		fmt.Fprintf(&sb, "… plus %d more entries in structuredContent.words.\n", len(summaries)-previewCount)
	}
	if isStructuredFirstClient(req) {
		sb.WriteString("Full requested fields are provided in structuredContent.words.")
	} else {
		showNotes := len(normFields) == 0
		for _, f := range normFields {
			if f == "notes_cleaned" || f == "notes" {
				showNotes = true
				break
			}
		}
		if showNotes {
			for _, wm := range words {
				if nc, ok := wm["notes_cleaned"].(string); ok && nc != "" {
					fmt.Fprintf(&sb, "\n[%v] %v: %s\n", wm["id"], wm["word"], nc)
				}
			}
		}
	}

	log.Printf("[Tool Result] batch_get_word_details: found %d/%d (missing=%d)", len(words), len(ids), len(missing))
	out := &BatchGetWordDetailsResult{
		Requested:  len(ids),
		FoundCount: len(words),
		MissingIDs: missing,
		Words:      words,
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: sb.String()},
		},
	}, out, nil
}

func getCognatesHandler(ctx context.Context, req *mcp.CallToolRequest, args GetCognatesArgs) (*mcp.CallToolResult, *GetCognatesResult, error) {
	id := strings.TrimSpace(args.ID)
	resolvedLangs, unknownLangs := lexiconIndex.ResolveLanguages(args.Language, args.IncludeNeo)
	log.Printf("[Tool Call] get_cognates: id=%q, languages=%v, max_per_language=%d", id, resolvedLangs, args.MaxPerLanguage)

	if id == "" {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: "Error: id cannot be empty"},
			},
			IsError: true,
		}, nil, nil
	}
	if len(unknownLangs) > 0 {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("Error: unknown language filter %q.", strings.Join(unknownLangs, ", "))},
			},
			IsError: true,
		}, nil, nil
	}

	lookup, found := lexiconIndex.GetCognates(id, resolvedLangs, args.MaxPerLanguage)
	if !found {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("Word with ID %q not found.", id)},
			},
		}, &GetCognatesResult{Found: false, Groups: []CognateGroupSummary{}}, nil
	}

	ancSummaries := summarizeWords(lookup.SharedAncestors)
	groups := make([]CognateGroupSummary, len(lookup.Groups))
	for i, g := range lookup.Groups {
		groups[i] = CognateGroupSummary{
			Language: g.Language,
			Entries:  summarizeWords(g.Entries),
		}
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "Cognates for [%s] %s (%s, %s): %d sibling reflex(es) across %d language(s).\n",
		lookup.Word.ID, lookup.Word.Word, lookup.Word.Language, lookup.Word.Speech, lookup.Total, len(groups))
	if len(ancSummaries) > 0 {
		var ancLabels []string
		for _, a := range ancSummaries {
			ancLabels = append(ancLabels, fmt.Sprintf("[%s] %s.%s", a.ID, a.Language, a.Word))
		}
		fmt.Fprintf(&sb, "Shared ancestors: %s\n", strings.Join(ancLabels, ", "))
	}

	shown := 0
	maxTextItems := lookup.Total
	if isStructuredFirstClient(req) && maxTextItems > 8 {
		maxTextItems = 8
	}
	for _, g := range groups {
		if shown >= maxTextItems {
			break
		}
		for _, e := range g.Entries {
			if shown >= maxTextItems {
				break
			}
			sb.WriteString(formatSummaryLine(e))
			sb.WriteByte('\n')
			shown++
		}
	}
	if shown < lookup.Total {
		fmt.Fprintf(&sb, "… plus %d more cognates in structuredContent.groups.\n", lookup.Total-shown)
	}

	log.Printf("[Tool Result] get_cognates: id=%q ancestors=%d total=%d groups=%d", id, len(ancSummaries), lookup.Total, len(groups))
	out := &GetCognatesResult{
		Found:           true,
		Word:            summarizeWord(lookup.Word),
		SharedAncestors: ancSummaries,
		Groups:          groups,
		Total:           lookup.Total,
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: sb.String()},
		},
	}, out, nil
}

func searchPhoneticRulesHandler(ctx context.Context, req *mcp.CallToolRequest, args SearchPhoneticRulesArgs) (*mcp.CallToolResult, *SearchPhoneticRulesResult, error) {
	resolvedLangs, unknownLangs := lexiconIndex.ResolveLanguages(args.Language, args.IncludeNeo)
	log.Printf("[Tool Call] search_phonetic_rules: from=%q, to=%q, languages=%v, context=%q, query=%q",
		args.From, args.To, resolvedLangs, args.Context, args.Query)

	if len(unknownLangs) > 0 {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("Error: unknown language filter %q.", strings.Join(unknownLangs, ", "))},
			},
			IsError: true,
		}, nil, nil
	}

	matches, total, err := lexiconIndex.SearchPhoneticRules(index.PhoneticRuleOptions{
		From:      args.From,
		To:        args.To,
		Languages: resolvedLangs,
		Context:   args.Context,
		Query:     args.Query,
		Limit:     args.Limit,
	})
	if err != nil {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("Error: %v", err)},
			},
			IsError: true,
		}, nil, nil
	}

	rules := make([]*PhoneticRuleSummary, len(matches))
	for i, m := range matches {
		rules[i] = &PhoneticRuleSummary{
			ID:       m.Word.ID,
			Word:     m.Word.Word,
			Language: m.Word.Language,
			From:     m.Word.From,
			Rule:     m.Word.Rule,
			PhoneCol: m.Word.PhoneCol,
			PhoneRow: m.Word.PhoneRow,
			Excerpt:  m.Excerpt,
		}
	}

	if len(rules) == 0 {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: "No phonetic rules matched the specified filters."},
			},
		}, &SearchPhoneticRulesResult{Total: 0, Count: 0, Rules: []*PhoneticRuleSummary{}}, nil
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "Found %d phonetic rule(s) (showing %d):\n", total, len(rules))
	previewCount := len(rules)
	if isStructuredFirstClient(req) && previewCount > 8 {
		previewCount = 8
	}
	for _, r := range rules[:previewCount] {
		fmt.Fprintf(&sb, "- [%s] (%s) %s", r.ID, r.Language, r.Word)
		if r.From != "" || r.Rule != "" {
			fmt.Fprintf(&sb, "  [%s → %s]", r.From, r.Rule)
		}
		sb.WriteByte('\n')
	}
	if previewCount < len(rules) {
		fmt.Fprintf(&sb, "… plus %d more rules in structuredContent.rules.\n", len(rules)-previewCount)
	}
	sb.WriteString("\nCall get_word_details(id) for full sound-law notes and manuscript citations.")

	log.Printf("[Tool Result] search_phonetic_rules: total=%d returned=%d", total, len(rules))
	out := &SearchPhoneticRulesResult{
		Total: total,
		Count: len(rules),
		Rules: rules,
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: sb.String()},
		},
	}, out, nil
}

func checkPhonotacticsHandler(ctx context.Context, req *mcp.CallToolRequest, args CheckPhonotacticsArgs) (*mcp.CallToolResult, *phonology.PhonotacticsReport, error) {
	log.Printf("[Tool Call] check_phonotactics: word=%q, language=%q, elements=%v", args.Word, args.Language, args.Elements)
	report, err := phonology.Check(lexiconIndex, args.Word, args.Language, args.Elements)
	if err != nil {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("Error: %v", err)},
			},
			IsError: true,
		}, nil, nil
	}

	var sb strings.Builder
	status := "VALID"
	if !report.Valid {
		status = "INVALID"
	}
	fmt.Fprintf(&sb, "Phonotactics [%s] %q (%s): %s | IPA: /%s/ | Stress: %s\n",
		status, report.Word, report.Language, report.Syllables, report.IPA, report.Stress)
	fmt.Fprintf(&sb, "Collisions: %d | Violations: %d | Warnings: %d\n",
		len(report.Collisions), len(report.Violations), len(report.Warnings))

	maxItems := 10
	if isStructuredFirstClient(req) {
		maxItems = 5
	}
	if len(report.Collisions) > 0 {
		sb.WriteString("\nHeadword collisions:\n")
		for i, c := range report.Collisions {
			if i >= maxItems {
				fmt.Fprintf(&sb, "… plus %d more collisions in structuredContent.collisions.\n", len(report.Collisions)-i)
				break
			}
			fmt.Fprintf(&sb, "- [%s] (%s, %s, %s) %s — %s\n", c.ID, c.Language, c.Speech, c.MatchType, c.Word, c.Gloss)
		}
	}
	if len(report.Violations) > 0 {
		sb.WriteString("\nViolations:\n")
		for _, v := range report.Violations {
			if v.RuleID != "" {
				fmt.Fprintf(&sb, "- [%s] %s (rule [%s] %s)\n", v.Code, v.Message, v.RuleID, v.RuleTitle)
			} else {
				fmt.Fprintf(&sb, "- [%s] %s\n", v.Code, v.Message)
			}
		}
	}
	if len(report.Warnings) > 0 {
		sb.WriteString("\nWarnings:\n")
		for _, w := range report.Warnings {
			if w.RuleID != "" {
				fmt.Fprintf(&sb, "- [%s] %s (rule [%s] %s)\n", w.Code, w.Message, w.RuleID, w.RuleTitle)
			} else {
				fmt.Fprintf(&sb, "- [%s] %s\n", w.Code, w.Message)
			}
		}
	}

	log.Printf("[Tool Result] check_phonotactics: word=%q valid=%v collisions=%d violations=%d warnings=%d",
		report.Word, report.Valid, len(report.Collisions), len(report.Violations), len(report.Warnings))
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: sb.String()},
		},
	}, report, nil
}

func getMorphologicalParadigmHandler(ctx context.Context, req *mcp.CallToolRequest, args GetMorphologicalParadigmArgs) (*mcp.CallToolResult, *phonology.MorphologicalParadigm, error) {
	log.Printf("[Tool Call] get_morphological_paradigm: id=%q, word=%q, language=%q, speech=%q, stem=%q",
		args.ID, args.Word, args.Language, args.Speech, args.Stem)
	p, err := phonology.BuildParadigm(lexiconIndex, phonology.ParadigmOptions{
		ID:       args.ID,
		Word:     args.Word,
		Language: args.Language,
		Speech:   args.Speech,
		Stem:     args.Stem,
	})
	if err != nil {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("Error: %v", err)},
			},
			IsError: true,
		}, nil, nil
	}

	var sb strings.Builder
	if p.Found {
		fmt.Fprintf(&sb, "Morphological paradigm for [%s] %s (%s, %s)", p.ID, p.Word, p.Language, p.Speech)
	} else {
		fmt.Fprintf(&sb, "Morphological paradigm for candidate %q (%s, %s)", p.Word, p.Language, p.Speech)
	}
	if p.Stem != "" {
		fmt.Fprintf(&sb, " | stem: %s", p.Stem)
	}
	if p.VerbClass != "" {
		fmt.Fprintf(&sb, " | verb_class: %s", p.VerbClass)
	}
	sb.WriteByte('\n')

	if len(p.PredictedForms) > 0 {
		sb.WriteString("\nKey paradigm forms:\n")
		for _, pf := range p.PredictedForms {
			fmt.Fprintf(&sb, "- %s: %s (%s)\n", pf.Form, pf.Value, pf.Rule)
		}
	}
	if len(p.AttestedInflections) > 0 {
		maxAtt := len(p.AttestedInflections)
		if isStructuredFirstClient(req) && maxAtt > 8 {
			maxAtt = 8
		}
		fmt.Fprintf(&sb, "\nAttested Eldamo inflections (%d total, showing %d):\n", p.TotalAttested, maxAtt)
		for _, inf := range p.AttestedInflections[:maxAtt] {
			if inf.Source != "" {
				fmt.Fprintf(&sb, "- %s: %s [%s]\n", inf.Form, inf.Word, inf.Source)
			} else {
				fmt.Fprintf(&sb, "- %s: %s\n", inf.Form, inf.Word)
			}
		}
		if maxAtt < len(p.AttestedInflections) {
			fmt.Fprintf(&sb, "… plus %d more attested inflections in structuredContent.attested_inflections.\n", len(p.AttestedInflections)-maxAtt)
		}
	}
	for _, g := range p.Guidance {
		fmt.Fprintf(&sb, "\nNote: %s\n", g)
	}

	log.Printf("[Tool Result] get_morphological_paradigm: word=%q found=%v verb_class=%q attested=%d predicted=%d",
		p.Word, p.Found, p.VerbClass, p.TotalAttested, len(p.PredictedForms))
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: sb.String()},
		},
	}, p, nil
}

func getDerivationsHandler(ctx context.Context, req *mcp.CallToolRequest, args GetDerivationsArgs) (*mcp.CallToolResult, *GetDerivationsResult, error) {
	id := strings.TrimSpace(args.ID)
	log.Printf("[Tool Call] get_derivations: id=%q, direction=%q", id, args.Direction)
	if id == "" {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: "Error: id cannot be empty"},
			},
			IsError: true,
		}, nil, nil
	}

	dir := strings.ToLower(strings.TrimSpace(args.Direction))
	switch dir {
	case "":
		dir = "descendants"
	case "ancestors", "descendants":
	default:
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("Error: invalid direction %q (expected 'ancestors' or 'descendants')", args.Direction)},
			},
			IsError: true,
		}, nil, nil
	}

	derivs := lexiconIndex.GetDerivations(id, dir)
	if len(derivs) == 0 {
		log.Printf("[Tool Result] get_derivations: found 0 %s for word ID %q", dir, id)
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("No %s found for word ID %q.", dir, id)},
			},
		}, &GetDerivationsResult{ID: id, Direction: dir, Count: 0, Results: []*LexiconEntrySummary{}}, nil
	}

	summaries := summarizeWords(derivs)
	var sb strings.Builder
	fmt.Fprintf(&sb, "Found %d %s for word ID %q:\n", len(summaries), dir, id)
	for _, s := range summaries {
		sb.WriteString(formatSummaryLine(s))
		sb.WriteByte('\n')
	}

	log.Printf("[Tool Result] get_derivations: found %d %s for word ID %q", len(summaries), dir, id)
	out := &GetDerivationsResult{
		ID:        id,
		Direction: dir,
		Count:     len(summaries),
		Results:   summaries,
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: sb.String()},
		},
	}, out, nil
}

func getRootAnchorsHandler(ctx context.Context, req *mcp.CallToolRequest, args GetRootAnchorsArgs) (*mcp.CallToolResult, *GetRootAnchorsResult, error) {
	id := strings.TrimSpace(args.ID)
	log.Printf("[Tool Call] get_root_anchors: id=%q", id)
	if id == "" {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: "Error: id cannot be empty"},
			},
			IsError: true,
		}, nil, nil
	}

	anchors := lexiconIndex.GetRootAnchors(id)
	if len(anchors) == 0 {
		log.Printf("[Tool Result] get_root_anchors: found 0 anchors for word ID %q", id)
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("No proper-noun or place name anchors found derived from ID %q.", id)},
			},
		}, &GetRootAnchorsResult{ID: id, Count: 0, Anchors: []*LexiconEntrySummary{}}, nil
	}

	summaries := summarizeWords(anchors)
	var sb strings.Builder
	fmt.Fprintf(&sb, "Found %d character/place name anchors derived from ID %q:\n", len(summaries), id)
	for _, s := range summaries {
		sb.WriteString(formatSummaryLine(s))
		sb.WriteByte('\n')
	}

	log.Printf("[Tool Result] get_root_anchors: found %d anchors for word ID %q", len(summaries), id)
	out := &GetRootAnchorsResult{
		ID:      id,
		Count:   len(summaries),
		Anchors: summaries,
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: sb.String()},
		},
	}, out, nil
}

func getEtymologyGraphHandler(ctx context.Context, req *mcp.CallToolRequest, args GetEtymologyGraphArgs) (*mcp.CallToolResult, *GetEtymologyGraphResult, error) {
	log.Printf("[Tool Call] get_etymology_graph: ids=%v, direction=%q, max_depth=%d, format=%q",
		args.IDs, args.Direction, args.MaxDepth, args.Format)

	if len(args.IDs) == 0 {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: "Error: ids must contain at least one Eldamo page ID"},
			},
			IsError: true,
		}, nil, nil
	}

	direction := strings.ToLower(strings.TrimSpace(args.Direction))
	switch direction {
	case "", "ancestors", "descendants", "both":
		if direction == "" {
			direction = "both"
		}
	default:
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("Error: invalid direction %q (expected 'ancestors', 'descendants', or 'both')", args.Direction)},
			},
			IsError: true,
		}, nil, nil
	}

	format := strings.ToLower(strings.TrimSpace(args.Format))
	switch format {
	case "", "json", "dot", "both":
		if format == "" {
			format = "json"
		}
	default:
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("Error: invalid format %q (expected 'json', 'dot', or 'both')", args.Format)},
			},
			IsError: true,
		}, nil, nil
	}

	graph := lexiconIndex.BuildEtymologyGraph(args.IDs, direction, args.MaxDepth, index.DefaultEtymologyMaxNodes)
	if len(graph.Nodes) == 0 {
		log.Printf("[Tool Result] get_etymology_graph: no valid entries found for ids=%v", args.IDs)
		out := &GetEtymologyGraphResult{}
		if format != "dot" {
			out.Graph = graph
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("No Eldamo entries found for seed IDs %v.", args.IDs)},
			},
		}, out, nil
	}

	var dot string
	if format == "dot" || format == "both" {
		dot = graph.RenderLustrousDOT(args.Title)
	}

	var msg strings.Builder
	fmt.Fprintf(&msg, "Etymology graph: %d nodes, %d edges (direction=%s, max_depth=%d",
		len(graph.Nodes), len(graph.Edges), graph.Direction, graph.MaxDepth)
	if graph.Truncated {
		msg.WriteString(", truncated")
	}
	msg.WriteString(").")

	if isStructuredFirstClient(req) {
		// Keep content[0].text concise (< 1 KiB) for MCP 2026-07-28 clients;
		// full graph nodes/edges and DOT source live in structuredContent.
		if format != "dot" {
			maxPreview := min(len(graph.Nodes), 8)
			if maxPreview > 0 {
				msg.WriteString("\nNodes preview:\n")
				for _, n := range graph.Nodes[:maxPreview] {
					if n.Gloss != "" {
						fmt.Fprintf(&msg, "- [%s] %s (%s, %s): %s\n", n.ID, n.Word, n.Language, n.Speech, n.Gloss)
					} else {
						fmt.Fprintf(&msg, "- [%s] %s (%s, %s)\n", n.ID, n.Word, n.Language, n.Speech)
					}
				}
				if len(graph.Nodes) > maxPreview {
					fmt.Fprintf(&msg, "… plus %d more nodes in structuredContent.\n", len(graph.Nodes)-maxPreview)
				}
			}
		}
		if dot != "" {
			fmt.Fprintf(&msg, " Full semantic Graphviz DOT (%d bytes) provided in structuredContent.dot.", len(dot))
		}
	} else {
		if format == "json" {
			msg.WriteString("\n\nNodes:\n")
			for _, n := range graph.Nodes {
				if n.Gloss != "" {
					fmt.Fprintf(&msg, "- [%s] %s (%s, %s): %s\n", n.ID, n.Word, n.Language, n.Speech, n.Gloss)
				} else {
					fmt.Fprintf(&msg, "- [%s] %s (%s, %s)\n", n.ID, n.Word, n.Language, n.Speech)
				}
			}
		}
		if format == "dot" || format == "both" {
			fmt.Fprintf(&msg, "\n\n```dot\n%s```", dot)
		}
	}

	log.Printf("[Tool Result] get_etymology_graph: nodes=%d, edges=%d, format=%s",
		len(graph.Nodes), len(graph.Edges), format)

	out := &GetEtymologyGraphResult{DOT: dot}
	if format == "json" || format == "both" {
		out.Graph = graph
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: msg.String()},
		},
	}, out, nil
}

// sseLoggingMiddleware disables reverse-proxy response buffering (Cloud Run /
// GFE) for streaming endpoints such as /a2a and attaches a trace-correlated
// structured request logger to the request context.
func sseLoggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqLog := telemetry.RequestLogger(r, telemetry.WithTrustedProxyHops(trustedProxyHops))
		reqLog.Debug("http request", "method", r.Method, "user_agent", r.UserAgent())

		// Ensure Cloud Run/GFE does not buffer streaming responses (SSE / A2A).
		w.Header().Set("X-Accel-Buffering", "no")

		next.ServeHTTP(w, r.WithContext(telemetry.ContextWithLogger(r.Context(), reqLog)))
	})
}

// claimsTelemetryMiddleware enriches the request-scoped slog.Logger with the
// authenticated user's sub and client_id from oauthMiddleware claims so
// telemetry.MCPTelemetryMiddleware records user/client attribution on every
// canonical mcp_request_completed event.
func claimsTelemetryMiddleware(fallback *slog.Logger) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if claims, ok := ClaimsFromContext(ctx); ok {
				var attrs []any
				if sub, _ := claims["sub"].(string); sub != "" {
					attrs = append(attrs, "sub", sub)
				}
				if cid, _ := claims["client_id"].(string); cid != "" {
					attrs = append(attrs, "client_id", cid)
				}
				if len(attrs) > 0 {
					ctx = telemetry.ContextWithLogger(ctx, telemetry.LoggerFromContext(ctx, fallback).With(attrs...))
				}
			}
			return next(ctx, method, req)
		}
	}
}

// corsMiddleware enables Cross-Origin Resource Sharing across discovery, OAuth,
// MCP, and A2A endpoints so browser-based MCP clients (such as MCP Inspector)
// can complete preflight checks, read WWW-Authenticate challenges, and inspect
// Mcp-Session-Id headers. Override allowed origins via CORS_ALLOW_ORIGIN.
func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		allowOrigin := strings.TrimSpace(os.Getenv("CORS_ALLOW_ORIGIN"))
		if allowOrigin == "" {
			allowOrigin = "*"
		}
		w.Header().Set("Access-Control-Allow-Origin", allowOrigin)
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, HEAD, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Accept, MCP-Protocol-Version, Mcp-Session-Id, Mcp-Method, Mcp-Name, X-Mcp-Force-Sse, Last-Event-ID")
		w.Header().Set("Access-Control-Expose-Headers", "Mcp-Session-Id, WWW-Authenticate, MCP-Protocol-Version")
		w.Header().Set("Access-Control-Max-Age", "86400")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func handleOAuthDiscovery(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "*")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	baseURL := requestBaseURL(r)
	authEndpoint := strings.TrimSpace(os.Getenv("OAUTH_AUTHORIZATION_ENDPOINT"))
	if authEndpoint == "" {
		authEndpoint = "https://www.mithlond.com/mcp-auth"
	}

	// Build typed OAuth 2.1 Authorization Server Metadata (RFC 8414).
	// Note: go-sdk's oauthex.AuthServerMeta omits `omitempty` on jwks_uri, which
	// would emit `"jwks_uri":""` and fail strict Zod URL validation in TypeScript
	// MCP clients, so we marshal a dedicated typed struct omitting unset optional
	// URL fields.
	type authServerMetadata struct {
		Issuer                            string   `json:"issuer"`
		AuthorizationEndpoint             string   `json:"authorization_endpoint"`
		TokenEndpoint                     string   `json:"token_endpoint"`
		RegistrationEndpoint              string   `json:"registration_endpoint,omitempty"`
		ServiceDocumentation              string   `json:"service_documentation,omitempty"`
		ScopesSupported                   []string `json:"scopes_supported,omitempty"`
		ClientIDMetadataDocumentSupported bool     `json:"client_id_metadata_document_supported,omitempty"`
		ResponseTypesSupported            []string `json:"response_types_supported"`
		GrantTypesSupported               []string `json:"grant_types_supported,omitempty"`
		CodeChallengeMethodsSupported     []string `json:"code_challenge_methods_supported,omitempty"`
		TokenEndpointAuthMethodsSupported []string `json:"token_endpoint_auth_methods_supported,omitempty"`
	}
	metadata := authServerMetadata{
		Issuer:                baseURL,
		AuthorizationEndpoint: authEndpoint,
		TokenEndpoint:         fmt.Sprintf("%s/api/oauth/token", baseURL),
		RegistrationEndpoint:  fmt.Sprintf("%s/api/oauth/register", baseURL),
		ServiceDocumentation:  "https://github.com/ghchinoy/eldamoapi",
		ScopesSupported: []string{
			"lexicon:read", "audio:generate",
			"agent:invoke", "skill:name-generate", "skill:translate", "skill:neologism",
		},
		ClientIDMetadataDocumentSupported: true,
		ResponseTypesSupported:            []string{"code"},
		GrantTypesSupported:               []string{"authorization_code", "refresh_token"},
		CodeChallengeMethodsSupported:     []string{"S256"},
		TokenEndpointAuthMethodsSupported: []string{"none"},
	}

	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(metadata); err != nil {
		log.Printf("Error encoding discovery metadata: %v", err)
	}
}

// protectedResourceMetadataPrefix is the RFC 9728 well-known base path. Clients
// probe this path directly, and also with the resource path inserted after it
// (e.g. .../oauth-protected-resource/sse), so we serve both the exact path and
// the subtree from handleProtectedResourceMetadata.
const protectedResourceMetadataPrefix = "/.well-known/oauth-protected-resource"

// handleProtectedResourceMetadata serves RFC 9728 (OAuth 2.0 Protected Resource
// Metadata). Modern MCP clients (Gemini Spark, opencode) fetch this document to
// discover which authorization server protects the resource BEFORE they reach
// the RFC 8414 authorization-server metadata. It is public/unauthenticated per
// the "public discovery, protected protocol" principle; the /sse and /a2a
// endpoints it advertises remain JWT-gated by oauthMiddleware.
//
// Clients insert the resource path into the well-known path per RFC 9728
// (e.g. GET /.well-known/oauth-protected-resource/sse), so we derive the
// specific resource identifier from the path suffix and also answer the bare
// /.well-known/oauth-protected-resource path.
func handleProtectedResourceMetadata(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "*")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	baseURL := requestBaseURL(r)

	// Derive the specific resource identifier from any path suffix the client
	// appended (e.g. "/sse" or "/a2a"). A bare or trailing-slash path maps to
	// the base URL as the resource identifier.
	resource := baseURL
	scopes := []string{
		"lexicon:read", "audio:generate",
		"agent:invoke", "skill:name-generate", "skill:translate", "skill:neologism",
	}
	if suffix := strings.TrimPrefix(r.URL.Path, protectedResourceMetadataPrefix); suffix != "" && suffix != "/" {
		resource = baseURL + suffix
		switch {
		case suffix == "/mcp" || suffix == "/sse":
			scopes = []string{"lexicon:read", "audio:generate"}
		case suffix == a2aBasePath || strings.HasPrefix(suffix, a2aBasePath+"/"):
			scopes = []string{"agent:invoke", "skill:name-generate", "skill:translate", "skill:neologism"}
		}
	}

	// Both /mcp, /sse (MCP), and /a2a (A2A) sit behind the same oauthMiddleware
	// and are protected by the same authorization server (this host's RFC 8414
	// document), so a single PRM shape describes every resource — "one token,
	// both protocols".
	handler := sdkauth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
		Resource:               resource,
		AuthorizationServers:   []string{baseURL},
		ScopesSupported:        scopes,
		BearerMethodsSupported: []string{"header"},
		ResourceName:           "Eldamo Elvish Lexicon",
	})
	handler.ServeHTTP(w, r)
}

// createMCPServer instantiates and configures the MCP server with all tools,
// prompts, resources, resource templates, completions, and SEP-2549 cache hints.
var (
	commonSpeechAliases = []string{
		"noun", "verb", "adjective", "adverb", "pronoun",
		"preposition", "conjunction", "interjection", "prefix", "suffix",
	}
)

func mergeUniqueStrings(slices ...[]string) []any {
	seen := make(map[string]bool)
	var out []any
	for _, sl := range slices {
		for _, v := range sl {
			if v == "" || seen[v] {
				continue
			}
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// configureLanguageFilterProperty intentionally omits a flat JSON Schema enum on
// multi-language filter fields so go-sdk validation allows arbitrary comma-separated
// combinations (e.g., "s,t", "q,aq", "s,os", "quenya+neo") that index.ResolveLanguages
// validates server-side. Single-value language lists remain discoverable via
// eldamo://languages and MCP prompt/resource completions.
func configureLanguageFilterProperty(prop *jsonschema.Schema) {
	if prop == nil {
		return
	}
	prop.Enum = nil
	prop.Examples = []any{"q", "s", "q,nq", "s,ns", "s,t", "q,aq", "s,os", "quenya+neo"}
}

func buildEnquireLexiconInputSchema() *jsonschema.Schema {
	s, err := jsonschema.For[EnquireLexiconArgs](nil)
	if err != nil {
		return nil
	}
	configureLanguageFilterProperty(s.Properties["language"])
	if lexiconIndex != nil {
		if prop := s.Properties["speech"]; prop != nil {
			prop.Enum = mergeUniqueStrings(lexiconIndex.Speeches(), commonSpeechAliases)
		}
	}
	if prop := s.Properties["search_in"]; prop != nil {
		prop.Enum = []any{"all", "head", "notes"}
	}
	return s
}

func buildSemanticSearchInputSchema() *jsonschema.Schema {
	s, err := jsonschema.For[SemanticSearchArgs](nil)
	if err != nil {
		return nil
	}
	configureLanguageFilterProperty(s.Properties["language"])
	if lexiconIndex != nil {
		if prop := s.Properties["speech"]; prop != nil {
			prop.Enum = mergeUniqueStrings(lexiconIndex.Speeches(), commonSpeechAliases)
		}
	}
	return s
}

func buildGetCognatesInputSchema() *jsonschema.Schema {
	s, err := jsonschema.For[GetCognatesArgs](nil)
	if err != nil {
		return nil
	}
	configureLanguageFilterProperty(s.Properties["language"])
	return s
}

func buildSearchPhoneticRulesInputSchema() *jsonschema.Schema {
	s, err := jsonschema.For[SearchPhoneticRulesArgs](nil)
	if err != nil {
		return nil
	}
	configureLanguageFilterProperty(s.Properties["language"])
	if prop := s.Properties["context"]; prop != nil {
		prop.Enum = []any{"initial", "medial", "final", "cluster"}
	}
	return s
}

func buildCheckPhonotacticsInputSchema() *jsonschema.Schema {
	s, err := jsonschema.For[CheckPhonotacticsArgs](nil)
	if err != nil {
		return nil
	}
	if prop := s.Properties["language"]; prop != nil {
		prop.Enum = []any{"q", "nq", "quenya", "s", "ns", "sindarin"}
	}
	return s
}

func buildGetMorphologicalParadigmInputSchema() *jsonschema.Schema {
	s, err := jsonschema.For[GetMorphologicalParadigmArgs](nil)
	if err != nil {
		return nil
	}
	if prop := s.Properties["language"]; prop != nil {
		prop.Enum = []any{"q", "nq", "quenya", "s", "ns", "sindarin"}
	}
	return s
}

func buildGetDerivationsInputSchema() *jsonschema.Schema {
	s, err := jsonschema.For[GetDerivationsArgs](nil)
	if err != nil {
		return nil
	}
	if prop := s.Properties["direction"]; prop != nil {
		prop.Enum = []any{"ancestors", "descendants"}
	}
	return s
}

func buildGetEtymologyGraphInputSchema() *jsonschema.Schema {
	s, err := jsonschema.For[GetEtymologyGraphArgs](nil)
	if err != nil {
		return nil
	}
	if prop := s.Properties["direction"]; prop != nil {
		prop.Enum = []any{"ancestors", "descendants", "both"}
	}
	if prop := s.Properties["format"]; prop != nil {
		prop.Enum = []any{"json", "dot", "both"}
	}
	return s
}

func createMCPServer() *mcp.Server {
	eldamoIcons := []mcp.Icon{
		{
			Source:   eldamoIconDataURI,
			MIMEType: "image/svg+xml",
			Sizes:    []string{"any"},
		},
	}

	skillOpts := eldamoSkillOptions()
	caps := &mcp.ServerCapabilities{}
	// Explicitly disable the deprecated MCP logging capability (SEP-2577);
	// tools, prompts, resources, and completions are inferred from registrations,
	// while SEP-2640 io.modelcontextprotocol/skills is advertised explicitly.
	mcpskills.ApplyCapabilities(caps, skillOpts)

	server := mcp.NewServer(&mcp.Implementation{
		Name:        "eldamo-mcp-server",
		Title:       "Eldamo Elvish Lexicon",
		Description: "Tolkien Elvish lexicon MCP server over Paul Strack's Eldamo compilation.",
		Version:     eldamoServerVersion,
		WebsiteURL:  eldamoWebsiteURL,
		Icons:       eldamoIcons,
	}, &mcp.ServerOptions{
		Instructions: "Search Tolkien's Elvish languages (Quenya, Sindarin, Primitive Elvish, Old Noldorin) " +
			"using enquire_lexicon (returns compact ranked summaries, default 20, max 50, plus total match count) to find page IDs, " +
			"then call get_word_details(id) or read eldamo://word/{id} for complete verbatim Eldamo notes and citations. " +
			"Use get_derivations, get_root_anchors, and get_etymology_graph for lineage, or discover workflow skills via skills/list " +
			"(e.g. skill://etymology-diagram/SKILL.md, skill://neologism-builder/SKILL.md).",
		// Use mcpkit's StatelessServerLogger (LevelWarn) so stateless Streamable HTTP
		// requests do not emit ephemeral "server session connected/disconnected" INFO
		// chatter on every POST while MCPTelemetryMiddleware keeps logging at INFO.
		Logger: telemetry.StatelessServerLogger(slog.Default()),
		// KeepAlive (JSON-RPC server->client ping) is intentionally omitted:
		// StreamableHTTPHandler runs in Stateless mode, which rejects server-initiated
		// requests and causes keepalive pings on subscriptions/listen to fail every 30s.
		// Transport-level SSE heartbeats are handled by StreamKeepAlive instead.
		SchemaCache:       eldamoSchemaCache,
		Capabilities:      caps,
		SetCacheable:      setEldamoCacheablePolicy,
		CompletionHandler: eldamoCompletionHandler,
	})

	server.AddReceivingMiddleware(
		claimsTelemetryMiddleware(slog.Default()),
		telemetry.MCPTelemetryMiddleware(slog.Default()),
	)

	// Attach SEP-2640 Agent Skills (skills/list, skills/get, resources/directory/read,
	// and skill:// resources/read) from the shared compile-time embedded registry.
	if reg := eldamoSkillRegistry(); reg != nil {
		if err := reg.Attach(server); err != nil {
			log.Printf("[MCP] Failed to attach SEP-2640 skills registry: %v", err)
		}
	}

	// Register tools using type-safe AddTool helper with dataset-derived schemas
	// and explicit ToolAnnotations. In-memory lexicon tools are closed-world and
	// idempotent; TTS calls an external service.
	mcp.AddTool(server, &mcp.Tool{
		Name:        "enquire_lexicon",
		Title:       "Search Lexicon",
		Description: "Search the Eldamo Tolkien lexicon with Unicode diacritic folding and relevance ranking. Returns compact top-N summaries (default 20, max 50) plus the total match count; call get_word_details(id) or read eldamo://word/{id} for complete verbatim Eldamo notes and citations.",
		InputSchema: buildEnquireLexiconInputSchema(),
		Icons:       eldamoIcons,
		Annotations: &mcp.ToolAnnotations{
			Title:           "Search Lexicon",
			ReadOnlyHint:    true,
			DestructiveHint: boolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   boolPtr(false),
		},
	}, enquireLexiconHandler)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_word_details",
		Title:       "Word Details",
		Description: "Fetch complete details and cleaned etymology notes for a specific Eldamo entry by its unique page ID.",
		Icons:       eldamoIcons,
		Annotations: &mcp.ToolAnnotations{
			Title:           "Word Details",
			ReadOnlyHint:    true,
			DestructiveHint: boolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   boolPtr(false),
		},
	}, getWordDetailsHandler)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "batch_get_word_details",
		Title:       "Batch Word Details",
		Description: "Fetch full or field-masked Eldamo details for up to 20 page IDs in a single MCP call (reducing round-trips during neologism construction and community review).",
		Icons:       eldamoIcons,
		Annotations: &mcp.ToolAnnotations{
			Title:           "Batch Word Details",
			ReadOnlyHint:    true,
			DestructiveHint: boolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   boolPtr(false),
		},
	}, batchGetWordDetailsHandler)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_cognates",
		Title:       "Cross-Branch Cognates",
		Description: "Walk from a word ID up to its shared primitive stem(s)/root(s) and return grouped sibling reflexes across Quenya, Sindarin, Telerin, Adunaic, and earlier eras (e.g., Q. cirya¹ ↔ S. cair, Q. resta ↔ S. rîdh).",
		InputSchema: buildGetCognatesInputSchema(),
		Icons:       eldamoIcons,
		Annotations: &mcp.ToolAnnotations{
			Title:           "Cross-Branch Cognates",
			ReadOnlyHint:    true,
			DestructiveHint: boolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   boolPtr(false),
		},
	}, getCognatesHandler)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "search_phonetic_rules",
		Title:       "Phonetic Sound-Law Rules",
		Description: "Structured search over Eldamo's 520+ historical sound-change rules by source/target sound (from/to), language/era, positional context ('initial', 'medial', 'final', 'cluster'), and keywords.",
		InputSchema: buildSearchPhoneticRulesInputSchema(),
		Icons:       eldamoIcons,
		Annotations: &mcp.ToolAnnotations{
			Title:           "Phonetic Sound-Law Rules",
			ReadOnlyHint:    true,
			DestructiveHint: boolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   boolPtr(false),
		},
	}, searchPhoneticRulesHandler)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "check_phonotactics",
		Title:       "Check Elvish Phonotactics",
		Description: "Deterministic pure-Go phonotactic validator for candidate Quenya & Sindarin coinages: checks exact/diacritic-folded headword collisions, TaN-RuSeL final consonants, illegal clusters, Sindarin soft mutation / nasal-blocked exceptions, polysyllabic vowel shortening, verb gerund suffixes (-ed¹ vs -ad¹), and returns Appendix E syllables, primary stress, and canonical IPA grounded in Eldamo rule IDs.",
		InputSchema: buildCheckPhonotacticsInputSchema(),
		Icons:       eldamoIcons,
		Annotations: &mcp.ToolAnnotations{
			Title:           "Check Elvish Phonotactics",
			ReadOnlyHint:    true,
			DestructiveHint: boolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   boolPtr(false),
		},
	}, checkPhonotacticsHandler)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_morphological_paradigm",
		Title:       "Morphological Paradigm",
		Description: "Returns attested Eldamo inflections and oblique stems alongside deterministic Quenya & Sindarin paradigm forms (noun plurals, class plurals, duals, genitives, Sindarin soft mutation, and primary vs derived verb gerunds/participles) for an Eldamo page-ID or hypothetical candidate coinage.",
		InputSchema: buildGetMorphologicalParadigmInputSchema(),
		Icons:       eldamoIcons,
		Annotations: &mcp.ToolAnnotations{
			Title:           "Morphological Paradigm",
			ReadOnlyHint:    true,
			DestructiveHint: boolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   boolPtr(false),
		},
	}, getMorphologicalParadigmHandler)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_derivations",
		Title:       "Derivation Tree",
		Description: "Retrieve derivation history ('ancestors' or 'descendants') of a word by its unique page ID.",
		InputSchema: buildGetDerivationsInputSchema(),
		Icons:       eldamoIcons,
		Annotations: &mcp.ToolAnnotations{
			Title:           "Derivation Tree",
			ReadOnlyHint:    true,
			DestructiveHint: boolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   boolPtr(false),
		},
	}, getDerivationsHandler)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_root_anchors",
		Title:       "Root Anchors",
		Description: "Retrieve proper names (characters, places, etc.) recursively derived from a specific root or base word ID.",
		Icons:       eldamoIcons,
		Annotations: &mcp.ToolAnnotations{
			Title:           "Root Anchors",
			ReadOnlyHint:    true,
			DestructiveHint: boolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   boolPtr(false),
		},
	}, getRootAnchorsHandler)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_etymology_graph",
		Title:       "Etymology Lineage Graph",
		Description: "Build a multi-hop diachronic etymology DAG from one or more Eldamo page IDs, returning structured JSON and/or a semantic Graphviz DOT skeleton grouped by era and language (compatible with the bundled Mithlond theme).",
		InputSchema: buildGetEtymologyGraphInputSchema(),
		Icons:       eldamoIcons,
		Annotations: &mcp.ToolAnnotations{
			Title:           "Etymology Lineage Graph",
			ReadOnlyHint:    true,
			DestructiveHint: boolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   boolPtr(false),
		},
	}, getEtymologyGraphHandler)

	if semanticSearchEnabled() {
		mcp.AddTool(server, &mcp.Tool{
			Name:        "semantic_search_lexicon",
			Title:       "Conceptual Semantic Search",
			Description: "Conceptual and poetic meaning search over the Eldamo Tolkien lexicon using quantized 768-dim embeddings (with RRF hybrid fusion and era-tier ranking by default). Ideal for metaphorical neologism discovery (e.g. 'melancholy sunset', 'shipbuilder of the western havens', 'library catalog') where exact keyword search returns few or no hits. Use enquire_lexicon for exact Elvish forms, diacritic prefix lookup, or regex notes sweeps.",
			InputSchema: buildSemanticSearchInputSchema(),
			Icons:       eldamoIcons,
			Annotations: &mcp.ToolAnnotations{
				Title:           "Conceptual Semantic Search",
				ReadOnlyHint:    true,
				DestructiveHint: boolPtr(false),
				IdempotentHint:  true,
				OpenWorldHint:   boolPtr(false),
			},
		}, semanticSearchLexiconHandler)
	}

	if os.Getenv("ELVISH_TTS_URL") != "" {
		mcp.AddTool(server, &mcp.Tool{
			Name:        "render_elvish_audio",
			Title:       "Pronounce Elvish",
			Description: "Synthesizes pronunciation for Elvish words or phrases using Kokoro-based TTS, or computes offline Appendix E IPA, Kokoro phonemes, syllabification, and primary stress when ipa_only=true.",
			Icons:       eldamoIcons,
			Annotations: &mcp.ToolAnnotations{
				Title:           "Pronounce Elvish",
				ReadOnlyHint:    true,
				DestructiveHint: boolPtr(false),
				IdempotentHint:  true,
				OpenWorldHint:   boolPtr(true),
			},
		}, renderElvishAudioHandler)
	}

	attachFeedbackTool(server, eldamoIcons)

	// --- MCP Prompts ---
	// Register the 4 linguistic workflow prompts so any MCP client can invoke them.
	server.AddPrompt(&mcp.Prompt{
		Name:        "tolkien-translation",
		Title:       "Tolkien Elvish Translation",
		Description: "Translates English text into Quenya or Sindarin, applying morphology, case endings, and consonant mutations.",
		Arguments: []*mcp.PromptArgument{
			{Name: "text", Title: "Text to Translate", Description: "English text or phrase to translate", Required: true},
			{Name: "language", Title: "Target Language", Description: "Optional language filter ('q' for Quenya, 's' for Sindarin)"},
		},
	}, func(ctx context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		text := req.Params.Arguments["text"]
		lang := req.Params.Arguments["language"]
		promptText := skillMarkdown("tolkien-translation")
		if lang != "" {
			promptText += fmt.Sprintf("\n\nTarget Language: %s", lang)
		}
		if text != "" {
			promptText += fmt.Sprintf("\n\nText to translate: %s", text)
		}
		return &mcp.GetPromptResult{
			Description: "Tolkien Elvish Translation Workflow Prompt",
			Messages: []*mcp.PromptMessage{
				{
					Role:    "user",
					Content: &mcp.TextContent{Text: promptText},
				},
			},
		}, nil
	})

	server.AddPrompt(&mcp.Prompt{
		Name:        "tolkien-name-generator",
		Title:       "Tolkien Elvish Name Generator",
		Description: "Generates grammatically correct, historically authentic Tolkien Elvish names for characters, places, stars, or weapons.",
		Arguments: []*mcp.PromptArgument{
			{Name: "concepts", Title: "Name Concepts", Description: "Keywords or concepts for the name (e.g., 'star silver')", Required: true},
			{Name: "language", Title: "Language", Description: "Optional language filter ('q' for Quenya, 's' for Sindarin)"},
			{Name: "gender", Title: "Gender/Type", Description: "Optional gender or category (masculine, feminine, place, celestial)"},
		},
	}, func(ctx context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		concepts := req.Params.Arguments["concepts"]
		lang := req.Params.Arguments["language"]
		gender := req.Params.Arguments["gender"]
		promptText := skillMarkdown("tolkien-name-generator")
		if concepts != "" {
			promptText += fmt.Sprintf("\n\nName concept / request: %s", concepts)
		}
		if lang != "" {
			promptText += fmt.Sprintf(" (Language: %s)", lang)
		}
		if gender != "" {
			promptText += fmt.Sprintf(" (Gender/Type: %s)", gender)
		}
		return &mcp.GetPromptResult{
			Description: "Tolkien Elvish Name Generator Workflow Prompt",
			Messages: []*mcp.PromptMessage{
				{
					Role:    "user",
					Content: &mcp.TextContent{Text: promptText},
				},
			},
		}, nil
	})

	server.AddPrompt(&mcp.Prompt{
		Name:        "neologism-builder",
		Title:       "Elvish Neologism Builder",
		Description: "Guides the creation of Neo-Elvish vocabulary using two stylistic paths, the Anchorage Protocol, and a 100-point scoring matrix.",
		Arguments: []*mcp.PromptArgument{
			{Name: "concept", Title: "Concept to Coin", Description: "The modern concept or term to construct an Elvish word for (e.g., 'hover-board')", Required: true},
			{Name: "language", Title: "Language", Description: "Optional target language ('q' for Quenya, 's' for Sindarin)"},
		},
	}, func(ctx context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		concept := req.Params.Arguments["concept"]
		lang := req.Params.Arguments["language"]
		promptText := skillMarkdown("neologism-builder")
		if concept != "" {
			promptText += fmt.Sprintf("\n\nConcept to coin: %s", concept)
		}
		if lang != "" {
			promptText += fmt.Sprintf(" (Language: %s)", lang)
		}
		return &mcp.GetPromptResult{
			Description: "Elvish Neologism Builder Workflow Prompt",
			Messages: []*mcp.PromptMessage{
				{
					Role:    "user",
					Content: &mcp.TextContent{Text: promptText},
				},
			},
		}, nil
	})

	server.AddPrompt(&mcp.Prompt{
		Name:        "etymology-diagram",
		Title:       "Elvish Etymology & Morphology Diagram",
		Description: "Builds a combined diachronic etymological DAG and synchronic morphological word-formation diagram using get_etymology_graph and semantic Graphviz DOT with the bundled Mithlond theme.",
		Arguments: []*mcp.PromptArgument{
			{Name: "word", Title: "Word or Neologism", Description: "The Elvish word, name, or neologism to chart (e.g., '*sailindië', 'Saelind', 'Elendil')", Required: true},
			{Name: "language", Title: "Language", Description: "Optional target language ('q' for Quenya, 's' for Sindarin, or 'both')"},
		},
	}, func(ctx context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		word := req.Params.Arguments["word"]
		lang := req.Params.Arguments["language"]
		promptText := skillMarkdown("etymology-diagram")
		if word != "" {
			promptText += fmt.Sprintf("\n\nTarget word or neologism to diagram: %s", word)
		}
		if lang != "" {
			promptText += fmt.Sprintf(" (Language: %s)", lang)
		}
		return &mcp.GetPromptResult{
			Description: "Elvish Etymology & Morphology Diagram Workflow Prompt",
			Messages: []*mcp.PromptMessage{
				{
					Role:    "user",
					Content: &mcp.TextContent{Text: promptText},
				},
			},
		}, nil
	})

	// --- MCP Resources ---
	// Expose AgentCard and lexicon statistics as read-only MCP resources.
	server.AddResource(&mcp.Resource{
		URI:         "eldamo://agent-card",
		Name:        "AgentCard",
		Title:       "Eldamo AgentCard",
		Description: "Public AgentCard JSON describing agent capabilities and skills.",
		MIMEType:    "application/json",
	}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		baseURL := BaseURLFromContext(ctx)
		if baseURL == "" {
			baseURL = strings.TrimRight(strings.TrimSpace(os.Getenv("PUBLIC_BASE_URL")), "/")
		}
		if baseURL == "" {
			baseURL = eldamoWebsiteURL
		}
		card := buildExtendedAgentCard(baseURL)
		data, err := json.MarshalIndent(card, "", "  ")
		if err != nil {
			return nil, fmt.Errorf("failed to marshal AgentCard resource: %w", err)
		}
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{
				{
					URI:      "eldamo://agent-card",
					MIMEType: "application/json",
					Text:     string(data),
				},
			},
		}, nil
	})

	server.AddResource(&mcp.Resource{
		URI:         "eldamo://lexicon/stats",
		Name:        "LexiconStats",
		Title:       "Lexicon Statistics",
		Description: "Summary statistics for the loaded Eldamo in-memory lexicon database.",
		MIMEType:    "application/json",
	}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		stats := map[string]any{
			"total_words": len(lexiconIndex.Words),
			"keywords":    len(lexiconIndex.InvertedMap),
		}
		if manifest, err := data.GetManifest(); err == nil {
			stats["eldamo_version"] = manifest.EldamoVersion
			stats["source_tag"] = manifest.SourceTag
			stats["source_commit"] = manifest.SourceCommit
			stats["bundle_sha256"] = manifest.BundleSHA256
			stats["generated_at"] = manifest.GeneratedAt
		}
		encoded, err := json.MarshalIndent(stats, "", "  ")
		if err != nil {
			return nil, fmt.Errorf("failed to marshal lexicon stats resource: %w", err)
		}
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{
				{
					URI:      "eldamo://lexicon/stats",
					MIMEType: "application/json",
					Text:     string(encoded),
				},
			},
		}, nil
	})

	server.AddResourceTemplate(&mcp.ResourceTemplate{
		URITemplate: eldamoWordURITemplate,
		Name:        "EldamoWordEntry",
		Title:       "Eldamo Word Entry",
		Description: "Fetches a single Eldamo lexicon entry by page ID (e.g. eldamo://word/218765).",
		MIMEType:    "application/json",
		Icons:       eldamoIcons,
	}, eldamoWordResourceHandler)

	return server
}

// setEldamoCacheablePolicy sets SEP-2549 client caching hints. Because Eldamo's
// lexicon and embedded Agent Skills are compiled into the binary, word entries,
// lexicon stats, skill:// resources, and catalog lists are immutable for the
// lifetime of a deployment.
func setEldamoCacheablePolicy(_ context.Context, req mcp.Request, cacheable *mcp.Cacheable) {
	if req == nil {
		return
	}
	switch p := req.GetParams().(type) {
	case *mcp.ReadResourceParams:
		if p != nil && (mcpskills.IsSkillResourceURI(p.URI) || strings.HasPrefix(p.URI, "eldamo://")) {
			cacheable.TTLMs = eldamoResourceCacheTTLMs
			cacheable.CacheScope = "public"
			return
		}
		cacheable.TTLMs = eldamoListCacheTTLMs
		cacheable.CacheScope = "public"
	case *mcpskills.ListSkillsParams, *mcpskills.GetSkillParams, *mcpskills.ReadResourceDirectoryParams:
		cacheable.TTLMs = eldamoResourceCacheTTLMs
		cacheable.CacheScope = "public"
	default:
		cacheable.TTLMs = eldamoListCacheTTLMs
		cacheable.CacheScope = "public"
	}
}

func eldamoWordResourceHandler(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
	id := strings.TrimSpace(strings.TrimPrefix(req.Params.URI, eldamoWordResourcePrefix))
	if id == "" || lexiconIndex == nil {
		return nil, mcp.ResourceNotFoundError(req.Params.URI)
	}
	word, found := lexiconIndex.GetWord(id)
	if !found {
		return nil, mcp.ResourceNotFoundError(req.Params.URI)
	}
	data, err := json.MarshalIndent(word, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshaling word resource %q: %w", id, err)
	}
	return &mcp.ReadResourceResult{
		Contents: []*mcp.ResourceContents{
			{
				URI:      req.Params.URI,
				MIMEType: "application/json",
				Text:     string(data),
			},
		},
	}, nil
}

func eldamoCompletionHandler(_ context.Context, req *mcp.CompleteRequest) (*mcp.CompleteResult, error) {
	empty := &mcp.CompleteResult{Completion: mcp.CompletionResultDetails{Values: []string{}}}
	if req.Params == nil || req.Params.Ref == nil {
		return empty, nil
	}

	prefix := strings.ToLower(strings.TrimSpace(req.Params.Argument.Value))
	filterPrefix := func(candidates []string) *mcp.CompleteResult {
		var matches []string
		for _, c := range candidates {
			if prefix == "" || strings.HasPrefix(strings.ToLower(c), prefix) {
				matches = append(matches, c)
			}
		}
		if matches == nil {
			matches = []string{}
		}
		return &mcp.CompleteResult{
			Completion: mcp.CompletionResultDetails{Values: matches, Total: len(matches)},
		}
	}

	if req.Params.Ref.Type == "ref/prompt" {
		switch req.Params.Argument.Name {
		case "language":
			switch req.Params.Ref.Name {
			case "tolkien-translation":
				return filterPrefix([]string{"q", "s", "quenya", "sindarin"}), nil
			case "etymology-diagram":
				return filterPrefix([]string{"quenya", "sindarin", "both"}), nil
			default:
				return filterPrefix([]string{"quenya", "sindarin"}), nil
			}
		case "gender":
			if req.Params.Ref.Name == "tolkien-name-generator" {
				return filterPrefix([]string{"masculine", "feminine", "place", "celestial"}), nil
			}
		}
		return empty, nil
	}

	if req.Params.Ref.Type == "ref/resource" && req.Params.Ref.URI == eldamoWordURITemplate && req.Params.Argument.Name == "id" && lexiconIndex != nil {
		if prefix == "" {
			return empty, nil
		}
		words := lexiconIndex.SearchPrefix(prefix, "", "", "")
		const maxCompletions = 20
		var ids []string
		for _, w := range words {
			ids = append(ids, w.ID)
			if len(ids) >= maxCompletions {
				break
			}
		}
		if ids == nil {
			ids = []string{}
		}
		return &mcp.CompleteResult{
			Completion: mcp.CompletionResultDetails{
				Values:  ids,
				Total:   len(words),
				HasMore: len(words) > len(ids),
			},
		}, nil
	}

	return empty, nil
}

// runStdioMCPServer runs the Eldamo MCP server over a local stdio (or custom
// mcp.Transport) channel via mcpkit/transport.RunStdio with local bypass claims
// attached, telemetry.TransportStdio context, and all logs routed strictly to
// stderr so stdout carries pure JSON-RPC frames.
func runStdioMCPServer(ctx context.Context, t mcp.Transport) error {
	server := createMCPServer()
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			return next(context.WithValue(ctx, claimsKey, bypassClaims), method, req)
		}
	})
	return transport.RunStdio(ctx, server, &transport.StdioOptions{
		Logger:    telemetry.NewStderrLogger(),
		Transport: t,
	})
}

func main() {
	showVersion := flag.Bool("version", false, "Print server version and exit")
	stdioMode := flag.Bool("stdio", false, "Run MCP server over stdin/stdout (stdio) transport for local desktop clients (Claude Desktop, Cursor, VS Code, Claude Code)")
	flag.Parse()
	if *showVersion {
		fmt.Printf("eldamo-mcp-server %s\n", agentCardVersion)
		return
	}

	if *stdioMode {
		// Stdio transport owns stdout exclusively for JSON-RPC frames; keep
		// every diagnostic log strictly on stderr via mcpkit/telemetry.
		log.SetOutput(os.Stderr)
		slog.SetDefault(telemetry.NewStderrLogger())

		var (
			wg       sync.WaitGroup
			indexErr error
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			rawBytes, err := data.GetJSONL()
			if err != nil {
				indexErr = fmt.Errorf("failed to decompress embedded dataset: %w", err)
				return
			}
			idx, err := index.NewIndex(rawBytes)
			if err != nil {
				indexErr = fmt.Errorf("failed to initialize search index: %w", err)
				return
			}
			lexiconIndex = idx
		}()
		go func() {
			defer wg.Done()
			initVectorSearch()
		}()
		wg.Wait()
		if indexErr != nil {
			log.Fatalf("%v", indexErr)
		}

		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := runStdioMCPServer(ctx, &mcp.StdioTransport{}); err != nil && !errors.Is(err, context.Canceled) {
			log.Fatalf("stdio MCP server exited with error: %v", err)
		}
		return
	}

	logger := telemetry.NewLogger()
	slog.SetDefault(logger)

	hops, err := netsec.ParseTrustedProxyHops(os.Getenv("TRUSTED_PROXY_HOPS"))
	if err != nil {
		logger.Error("invalid TRUSTED_PROXY_HOPS configuration", "error", err)
		os.Exit(1)
	}
	trustedProxyHops = hops

	authBypass := os.Getenv("AUTH_BYPASS") == "true"
	if err := validateAuthConfig(authBypass); err != nil {
		logger.Error("invalid authentication configuration", "error", err)
		os.Exit(1)
	}

	// Run independent cold-start subsystems concurrently (Firebase/Firestore,
	// Eldamo JSONL index build, and optional vector sidecar + Vertex embedder)
	// to minimize Cloud Run cold-start latency before binding PORT.
	startupStart := time.Now()
	var (
		initWG   sync.WaitGroup
		indexErr error
	)

	if authBypass {
		logger.Warn("AUTH_BYPASS=true: skipping Firebase/Firestore initialization and disabling OAuth verification")
	} else {
		initWG.Add(1)
		go func() {
			defer initWG.Done()
			logger.Info("initializing Firebase and Firestore clients")
			initFirebase()
		}()
	}

	initWG.Add(1)
	go func() {
		defer initWG.Done()
		logger.Info("initializing Eldamo in-memory index")
		rawBytes, err := data.GetJSONL()
		if err != nil {
			indexErr = fmt.Errorf("failed to decompress embedded dataset: %w", err)
			return
		}
		idx, err := index.NewIndex(rawBytes)
		if err != nil {
			indexErr = fmt.Errorf("failed to initialize search index: %w", err)
			return
		}
		lexiconIndex = idx
	}()

	initWG.Add(1)
	go func() {
		defer initWG.Done()
		initVectorSearch()
	}()

	initWG.Wait()
	if indexErr != nil {
		log.Fatalf("%v", indexErr)
	}
	if manifest, err := data.GetManifest(); err == nil && manifest.EldamoVersion != "" {
		logger.Info("loaded Eldamo search index",
			"words", len(lexiconIndex.Words),
			"eldamo_version", manifest.EldamoVersion,
			"source_tag", manifest.SourceTag,
			"startup_ms", time.Since(startupStart).Milliseconds(),
		)
	} else {
		logger.Info("loaded Eldamo search index",
			"words", len(lexiconIndex.Words),
			"startup_ms", time.Since(startupStart).Milliseconds(),
		)
	}

	server := createMCPServer()

	// Create multiplexed handler to support both Streamable HTTP and legacy SSE transports
	handler := transport.NewMultiplexer(
		func(*http.Request) *mcp.Server { return server },
		&transport.MultiplexerOptions{
			Logger:           logger,
			TrustedProxyHops: hops,
			StreamKeepAlive:  eldamoStreamKeepAlive,
		},
	)

	limiters := netsec.DefaultRateLimiters()
	rateLimitOpts := []netsec.RateLimitOption{
		netsec.WithTrustedProxyHops(hops),
		netsec.WithOnRateLimited(func(r *http.Request, bucket, remoteIP string) {
			telemetry.RequestLogger(r,
				telemetry.WithBaseLogger(logger),
				telemetry.WithTrustedProxyHops(hops),
			).Warn("rate limit exceeded",
				"event", "rate_limited",
				"bucket", bucket,
				"remoteIP", remoteIP,
			)
		}),
	}

	// gate wraps a handler with a scope check. Claims are already verified and
	// stashed in the context by oauthMiddleware — no second JWT parse needed.
	gate := func(requiredScope string, next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			claims, ok := ClaimsFromContext(r.Context())
			if !ok || !authorizeScopes(claims, requiredScope) {
				telemetry.RequestLogger(r,
					telemetry.WithBaseLogger(logger),
					telemetry.WithTrustedProxyHops(hops),
				).Warn("insufficient scope",
					"event", "oauth_rejected",
					"reason", "insufficient_scope",
					"required_scope", requiredScope,
					"method", r.Method,
				)
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("WWW-Authenticate", fmt.Sprintf(
					`Bearer realm="Mithlond", error="insufficient_scope", scope="%s", resource_metadata="%s/.well-known/oauth-protected-resource"`,
					requiredScope,
					requestBaseURL(r),
				))
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"error":             "insufficient_scope",
					"error_description": "Token does not have required scope: " + requiredScope,
				})
				return
			}
			next.ServeHTTP(w, r)
		})
	}

	// Order: rateLimit -> maxBody -> oauthMiddleware -> gate(scope) -> transport.Multiplexer
	secureHandler := limiters.MCP.Middleware("mcp", 5, rateLimitOpts...)(
		netsec.MaxBodyBytes(netsec.DefaultMaxMCPRequestBodyBytes)(
			oauthMiddleware(gate("lexicon:read", handler)),
		),
	)

	// Support simple Liveness probe
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintln(w, "OK")
	})

	// Mount the well-known OAuth 2.1 discovery endpoint (RFC 8414)
	mux.HandleFunc("/.well-known/oauth-authorization-server", handleOAuthDiscovery)

	// Mount the RFC 9728 Protected Resource Metadata endpoint. The exact path
	// serves the base resource; the trailing-slash subtree catches the
	// resource-path-suffixed variants clients probe (e.g. .../oauth-protected-resource/sse).
	mux.HandleFunc(protectedResourceMetadataPrefix, handleProtectedResourceMetadata)
	mux.HandleFunc(protectedResourceMetadataPrefix+"/", handleProtectedResourceMetadata)

	// Mount the OAuth 2.1 authorize-callback endpoint
	mux.Handle("/api/oauth/authorize-callback",
		limiters.OAuth.Middleware("oauth", 5, rateLimitOpts...)(
			netsec.MaxBodyBytes(netsec.DefaultMaxOAuthRequestBodyBytes)(
				http.HandlerFunc(handleAuthCallback),
			),
		),
	)

	// Mount the OAuth 2.1 token endpoint
	mux.Handle("/api/oauth/token",
		limiters.OAuth.Middleware("oauth", 5, rateLimitOpts...)(
			netsec.MaxBodyBytes(netsec.DefaultMaxOAuthRequestBodyBytes)(
				http.HandlerFunc(handleTokenExchange),
			),
		),
	)

	// Mount the RFC 7591 Dynamic Client Registration endpoint. Coexists with
	// CIMD; issues public (PKCE) client_ids so DCR-only clients (e.g. Spark)
	// can self-register. Proxied by mithlond-web's /api/oauth/** Hosting rewrite.
	mux.Handle("/api/oauth/register",
		newDCRHandler(limiters.DCR, hops, logger),
	)

	// Mount the MCP handler at /mcp (canonical Streamable HTTP), /sse (legacy alias),
	// and /{$} (exact base-path probe for clients such as Gemini Spark).
	mux.Handle("/mcp", secureHandler)
	mux.Handle("/sse", secureHandler)
	mux.Handle("/{$}", secureHandler)

	// --- A2A (Agent2Agent) exposure ---
	// Public, unauthenticated AgentCard discovery document.
	mux.HandleFunc(a2asrv.WellKnownAgentCardPath, handleAgentCard)
	// Protected A2A JSON-RPC endpoint, behind the same OAuth verifier, bounded
	// rate/body guards, and X-Accel-Buffering: no middleware as MCP.
	a2aHandler := limiters.MCP.Middleware("a2a", 5, rateLimitOpts...)(
		netsec.MaxBodyBytes(netsec.DefaultMaxMCPRequestBodyBytes)(
			oauthMiddleware(sseLoggingMiddleware(newA2AHandler())),
		),
	)
	mux.Handle(a2aBasePath, a2aHandler)
	mux.Handle(a2aBasePath+"/", a2aHandler)

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	// transport.NewHTTPServer guarantees WriteTimeout: 0 (preserving long-lived
	// legacy SSE streams, MCP subscriptions/listen streams, and streaming A2A
	// LLM tasks), ReadHeaderTimeout: 10s, ReadTimeout: 30s, IdleTimeout: 120s.
	httpServer := transport.NewHTTPServer(":"+port, corsMiddleware(mux))

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)

	go func() {
		logger.Info("server listening",
			"name", "eldamo-mcp-server",
			"version", eldamoServerVersion,
			"port", port,
			"trusted_proxy_hops", hops,
			"endpoints", []string{"/mcp", "/sse", "/a2a"},
		)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Server failed: %v", err)
		}
	}()

	<-stop
	logger.Info("shutting down Eldamo server gracefully")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		log.Fatalf("Server forced to shutdown: %v", err)
	}
}
