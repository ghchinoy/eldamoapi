package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"flag"
	"fmt"
	"html"
	"io"
	"log"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ghchinoy/eldamoapi/data"
	"github.com/ghchinoy/eldamoapi/index"
)

// xmlWord mirrors a <word> element in Paul Strack's eldamo-data.xml.
// NestedWords acts as a Declarative Precursor Shield so nested earlier-era
// <word> elements never leak their <deriv>, <element>, or <ref> children into
// the enclosing canonical entry.
type xmlWord struct {
	XMLName     xml.Name     `xml:"word"`
	Cat         string       `xml:"cat,attr"`
	Created     string       `xml:"created,attr"`
	From        string       `xml:"from,attr"`
	Gloss       string       `xml:"gloss,attr"`
	L           string       `xml:"l,attr"`
	Mark        string       `xml:"mark,attr"`
	NeoVersion  string       `xml:"neo-version,attr"`
	Ngloss      string       `xml:"ngloss,attr"`
	Order       string       `xml:"order,attr"`
	Orthography string       `xml:"orthography,attr"`
	PageID      string       `xml:"page-id,attr"`
	PhoneCol    string       `xml:"phone-col,attr"`
	PhoneRow    string       `xml:"phone-row,attr"`
	RuleAttr    string       `xml:"rule,attr"`
	Speech      string       `xml:"speech,attr"`
	Stem        string       `xml:"stem,attr"`
	Tengwar     string       `xml:"tengwar,attr"`
	V           string       `xml:"v,attr"`
	Vetted      string       `xml:"vetted,attr"`
	Notes       string       `xml:"notes"`
	Refs        []xmlRef     `xml:"ref"`
	Derivs      []xmlLink    `xml:"deriv"`
	Elements    []xmlLink    `xml:"element"`
	NestedWords []xmlWord    `xml:"word"`
}

type xmlRef struct {
	V        string       `xml:"v,attr"`
	Source   string       `xml:"source,attr"`
	Derivs   []xmlLink    `xml:"deriv"`
	Elements []xmlLink    `xml:"element"`
	Inflects []xmlInflect `xml:"inflect"`
}

type xmlInflect struct {
	Form    string `xml:"form,attr"`
	Variant string `xml:"variant,attr"`
	V       string `xml:"v,attr"`
	Source  string `xml:"source,attr"`
}

type xmlLink struct {
	L      string `xml:"l,attr"`
	V      string `xml:"v,attr"`
	Source string `xml:"source,attr"`
}

var (
	selfClosingRegex       = regexp.MustCompile(`(?i)<a\s+[^>]*v="([^"]+)"[^>]*/>`)
	selfClosingSingleRegex = regexp.MustCompile(`(?i)<a\s+[^>]*v='([^']+)'[^>]*/>`)
	containerTagRegex      = regexp.MustCompile(`(?i)<a\s+[^>]*v="([^"]+)"[^>]*>\s*</a>`)
	htmlTagRegex           = regexp.MustCompile(`(?i)</?(p|i|b|a|ul|li|span|div|br|em|strong|ol|h[1-6]|table|tr|td|th|thead|tbody|blockquote|code|pre|img|hr)[^>]*>`)
	customTagRegex         = regexp.MustCompile(`<([a-zA-Z0-9_\-]+)>`)
	anyTagRegex            = regexp.MustCompile(`<[^>]+>`)
	whitespaceRegex        = regexp.MustCompile(`\s+`)
)

func cleanHTML(text string) string {
	if text == "" {
		return ""
	}
	text = html.UnescapeString(text)
	text = selfClosingRegex.ReplaceAllString(text, "$1")
	text = selfClosingSingleRegex.ReplaceAllString(text, "$1")
	text = containerTagRegex.ReplaceAllString(text, "$1")
	text = htmlTagRegex.ReplaceAllString(text, "")
	text = customTagRegex.ReplaceAllString(text, "[$1]")
	text = anyTagRegex.ReplaceAllString(text, "")
	text = whitespaceRegex.ReplaceAllString(text, " ")
	return strings.TrimSpace(text)
}

func stripTrailingSuperscripts(s string) string {
	return strings.TrimRight(s, "⁰¹²³⁴⁵⁶⁷⁸⁹")
}

type lvKey struct {
	lang string
	word string
}

type resolverIndex struct {
	byLV       map[lvKey][]string
	byRef      map[string]string
	nestedByLV map[lvKey][]string
	nestedRef  map[string]string
	wordsByID  map[string]xmlWord
}

func newResolverIndex(words []xmlWord) *resolverIndex {
	ri := &resolverIndex{
		byLV:       make(map[lvKey][]string, len(words)*2),
		byRef:      make(map[string]string, len(words)*3),
		nestedByLV: make(map[lvKey][]string, len(words)),
		nestedRef:  make(map[string]string, len(words)*2),
		wordsByID:  make(map[string]xmlWord, len(words)),
	}
	addLV := func(tbl map[lvKey][]string, lang, word, pid string) {
		l := strings.ToLower(strings.TrimSpace(lang))
		w := strings.TrimSpace(word)
		if l == "" || w == "" || pid == "" {
			return
		}
		k := lvKey{lang: l, word: w}
		tbl[k] = appendUniqueStr(tbl[k], pid)
		if stripped := stripTrailingSuperscripts(w); stripped != "" && stripped != w {
			sk := lvKey{lang: l, word: stripped}
			tbl[sk] = appendUniqueStr(tbl[sk], pid)
		}
	}

	var indexNested func(topPID string, sub xmlWord)
	indexNested = func(topPID string, sub xmlWord) {
		addLV(ri.nestedByLV, sub.L, sub.V, topPID)
		for _, r := range sub.Refs {
			if src := strings.TrimSpace(r.Source); src != "" {
				if _, exists := ri.nestedRef[src]; !exists {
					ri.nestedRef[src] = topPID
				}
			}
		}
		for _, child := range sub.NestedWords {
			indexNested(topPID, child)
		}
	}

	for _, w := range words {
		if w.PageID == "" {
			continue
		}
		ri.wordsByID[w.PageID] = w
		addLV(ri.byLV, w.L, w.V, w.PageID)
		for _, r := range w.Refs {
			if src := strings.TrimSpace(r.Source); src != "" {
				if _, exists := ri.byRef[src]; !exists {
					ri.byRef[src] = w.PageID
				}
			}
		}
		for _, nw := range w.NestedWords {
			indexNested(w.PageID, nw)
		}
	}
	return ri
}

func (ri *resolverIndex) resolveLV(lang, word, selfID string) string {
	l := strings.ToLower(strings.TrimSpace(lang))
	w := strings.TrimSpace(word)
	if l == "" || w == "" {
		return ""
	}
	stripped := stripTrailingSuperscripts(w)
	for _, tbl := range []map[lvKey][]string{ri.byLV, ri.nestedByLV} {
		for _, cand := range tbl[lvKey{lang: l, word: w}] {
			if cand != selfID {
				return cand
			}
		}
		if stripped != "" && stripped != w {
			for _, cand := range tbl[lvKey{lang: l, word: stripped}] {
				if cand != selfID {
					return cand
				}
			}
		}
	}
	return ""
}

func (ri *resolverIndex) resolveRefSource(source, selfID string) string {
	src := strings.TrimSpace(source)
	if src == "" {
		return ""
	}
	if pid := ri.byRef[src]; pid != "" && pid != selfID {
		return pid
	}
	if pid := ri.nestedRef[src]; pid != "" && pid != selfID {
		return pid
	}
	return ""
}

func (ri *resolverIndex) formatLabel(id, fallbackLang, fallbackWord string) string {
	if w, ok := ri.wordsByID[id]; ok {
		if w.L != "" {
			return fmt.Sprintf("%s. %s", w.L, w.V)
		}
		return w.V
	}
	if fallbackLang != "" && fallbackWord != "" {
		return fmt.Sprintf("%s. %s", fallbackLang, fallbackWord)
	}
	return fallbackWord
}

func appendUniqueStr(slice []string, val string) []string {
	if val == "" {
		return slice
	}
	for _, s := range slice {
		if s == val {
			return slice
		}
	}
	return append(slice, val)
}

// parseEldamoXML decodes top-level <word> entries and the <word-data version="...">
// attribute from r without flattening nested precursor <word> elements.
func parseEldamoXML(r io.Reader) (string, []xmlWord, error) {
	decoder := xml.NewDecoder(r)
	var version string
	var words []xmlWord

	for {
		tok, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", nil, fmt.Errorf("read XML token: %w", err)
		}
		start, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch start.Name.Local {
		case "word-data":
			for _, attr := range start.Attr {
				if attr.Name.Local == "version" {
					version = strings.TrimSpace(attr.Value)
				}
			}
		case "word":
			var w xmlWord
			if err := decoder.DecodeElement(&w, &start); err != nil {
				return "", nil, fmt.Errorf("decode <word>: %w", err)
			}
			words = append(words, w)
		}
	}
	return version, words, nil
}

// convertWords performs the 2-pass conversion from decoded XML words to FlatWord
// records with resolved DerivIDs, Elements, and ElementIDs.
func convertWords(words []xmlWord) []index.FlatWord {
	ri := newResolverIndex(words)
	out := make([]index.FlatWord, 0, len(words))

	for _, xw := range words {
		flat := index.FlatWord{
			ID:          xw.PageID,
			Word:        xw.V,
			Language:    xw.L,
			Speech:      xw.Speech,
			Gloss:       xw.Gloss,
			NGloss:      xw.Ngloss,
			Orthography: xw.Orthography,
			Stem:        xw.Stem,
			Tengwar:     xw.Tengwar,
			Category:    xw.Cat,
			Created:     xw.Created,
			From:        xw.From,
			Mark:        xw.Mark,
			NeoVersion:  xw.NeoVersion,
			Rule:        xw.RuleAttr,
			Vetted:      xw.Vetted,
			Notes:       strings.TrimSpace(xw.Notes),
		}
		if flat.Notes != "" {
			flat.NotesCleaned = cleanHTML(flat.Notes)
		}
		if xw.Order != "" {
			if val, err := strconv.Atoi(xw.Order); err == nil {
				flat.Order = val
			}
		}
		if xw.PhoneCol != "" {
			if val, err := strconv.Atoi(xw.PhoneCol); err == nil {
				flat.PhoneCol = val
			}
		}
		if xw.PhoneRow != "" {
			if val, err := strconv.Atoi(xw.PhoneRow); err == nil {
				flat.PhoneRow = val
			}
		}

		if len(xw.Refs) > 0 {
			flat.Refs = make([]string, len(xw.Refs))
			for i, ref := range xw.Refs {
				flat.Refs[i] = ref.V
			}
		}

		// 1. Direct top-level <deriv l="..." v="..."/> (preserves exact human-readable form in Derivs).
		for _, d := range xw.Derivs {
			if d.V != "" {
				flat.Derivs = appendUniqueStr(flat.Derivs, d.V)
			}
			if aid := ri.resolveLV(d.L, d.V, xw.PageID); aid != "" {
				flat.DerivIDs = appendUniqueStr(flat.DerivIDs, aid)
			}
		}

		// 2. Direct top-level <element l="..." v="..."/> (compound components).
		for _, e := range xw.Elements {
			aid := ri.resolveLV(e.L, e.V, xw.PageID)
			if aid != "" {
				flat.ElementIDs = appendUniqueStr(flat.ElementIDs, aid)
				flat.Elements = appendUniqueStr(flat.Elements, ri.formatLabel(aid, e.L, e.V))
			} else if e.V != "" {
				flat.Elements = appendUniqueStr(flat.Elements, ri.formatLabel("", e.L, e.V))
			}
		}

		// 3. Nested <ref><deriv source="..."/>, <ref><element source="..."/>, and <ref><inflect form="..."/>
		//    (strictly within this word's own <ref> tags; nested precursor <word>s remain shielded).
		type inflectKey struct {
			form string
			word string
		}
		seenInflects := make(map[inflectKey]bool)
		for _, ref := range xw.Refs {
			for _, rd := range ref.Derivs {
				aid := ri.resolveRefSource(rd.Source, xw.PageID)
				if aid == "" && rd.L != "" {
					aid = ri.resolveLV(rd.L, rd.V, xw.PageID)
				}
				if aid != "" {
					flat.DerivIDs = appendUniqueStr(flat.DerivIDs, aid)
					if w, ok := ri.wordsByID[aid]; ok && w.V != "" {
						flat.Derivs = appendUniqueStr(flat.Derivs, w.V)
					}
				}
			}
			for _, re := range ref.Elements {
				aid := ri.resolveRefSource(re.Source, xw.PageID)
				if aid == "" && re.L != "" {
					aid = ri.resolveLV(re.L, re.V, xw.PageID)
				}
				if aid != "" {
					flat.ElementIDs = appendUniqueStr(flat.ElementIDs, aid)
					flat.Elements = appendUniqueStr(flat.Elements, ri.formatLabel(aid, re.L, re.V))
				}
			}
			for _, inf := range ref.Inflects {
				form := strings.TrimSpace(inf.Form)
				word := strings.TrimSpace(ref.V)
				if form == "" || form == "?" || word == "" {
					continue
				}
				k := inflectKey{form: strings.ToLower(form), word: strings.ToLower(word)}
				if seenInflects[k] {
					continue
				}
				seenInflects[k] = true
				flat.Inflections = append(flat.Inflections, index.Inflection{
					Form:    form,
					Word:    word,
					Source:  strings.TrimSpace(ref.Source),
					Variant: strings.TrimSpace(inf.Variant),
				})
			}
		}

		// 4. Precursors from nested <word> elements (Declarative Shield preserved).
		if len(xw.NestedWords) > 0 {
			flat.Precursors = make([]string, len(xw.NestedWords))
			for i, nw := range xw.NestedWords {
				lang := nw.L
				if lang == "" {
					lang = "?"
				}
				flat.Precursors[i] = fmt.Sprintf("%s. %s", lang, nw.V)
			}
		}

		out = append(out, flat)
	}
	return out
}

func main() {
	xmlPath := flag.String("xml", "../../eldamo-app/data/eldamo-data.xml", "Path to eldamo-data.xml")
	outPath := flag.String("out", "", "Optional path to write uncompressed eldamo.jsonl")
	gzPath := flag.String("gz", "data/eldamo.jsonl.gz", "Path to write gzipped eldamo.jsonl.gz")
	manifestPath := flag.String("manifest", "", "Optional path to update data/manifest.json")
	sourceTag := flag.String("source-tag", "", "Optional source_tag override for manifest.json")
	sourceCommit := flag.String("source-commit", "", "Optional source_commit override for manifest.json")
	flag.Parse()

	xmlFile, err := os.Open(*xmlPath)
	if err != nil {
		log.Fatalf("open XML %q: %v", *xmlPath, err)
	}
	defer func() { _ = xmlFile.Close() }()

	version, words, err := parseEldamoXML(xmlFile)
	if err != nil {
		log.Fatalf("parse XML %q: %v", *xmlPath, err)
	}
	flatWords := convertWords(words)

	var jsonlBuf bytes.Buffer
	enc := json.NewEncoder(&jsonlBuf)
	enc.SetEscapeHTML(false)
	for i := range flatWords {
		if err := enc.Encode(&flatWords[i]); err != nil {
			log.Fatalf("encode JSONL row %d: %v", i, err)
		}
	}

	if *outPath != "" {
		if err := os.WriteFile(*outPath, jsonlBuf.Bytes(), 0o600); err != nil {
			log.Fatalf("write %q: %v", *outPath, err)
		}
	}

	var gzBuf bytes.Buffer
	gw, err := gzip.NewWriterLevel(&gzBuf, gzip.BestCompression)
	if err != nil {
		log.Fatalf("create gzip writer: %v", err)
	}
	gw.ModTime = time.Time{} // deterministic gzip output (like gzip -n)
	if _, err := gw.Write(jsonlBuf.Bytes()); err != nil {
		log.Fatalf("gzip write: %v", err)
	}
	if err := gw.Close(); err != nil {
		log.Fatalf("gzip close: %v", err)
	}

	if err := os.WriteFile(*gzPath, gzBuf.Bytes(), 0o600); err != nil {
		log.Fatalf("write %q: %v", *gzPath, err)
	}

	sum := sha256.Sum256(gzBuf.Bytes())
	shaHex := hex.EncodeToString(sum[:])

	withDerivIDs, withElemIDs := 0, 0
	for _, fw := range flatWords {
		if len(fw.DerivIDs) > 0 {
			withDerivIDs++
		}
		if len(fw.ElementIDs) > 0 {
			withElemIDs++
		}
	}
	fmt.Printf("Built %s from %s (version=%s, words=%d, deriv_ids=%d, element_ids=%d, sha256=%s, size=%d bytes)\n",
		*gzPath, *xmlPath, version, len(flatWords), withDerivIDs, withElemIDs, shaHex, gzBuf.Len())

	if *manifestPath != "" {
		var m data.Manifest
		if existing, err := os.ReadFile(*manifestPath); err == nil {
			_ = json.Unmarshal(existing, &m)
		}
		if version != "" {
			m.EldamoVersion = version
		}
		if m.SourceRepo == "" {
			m.SourceRepo = "https://github.com/pfstrack/eldamo"
		}
		if *sourceTag != "" {
			m.SourceTag = *sourceTag
		} else if m.SourceTag == "" && version != "" {
			m.SourceTag = "v" + version
		}
		if *sourceCommit != "" {
			m.SourceCommit = *sourceCommit
		}
		m.WordCount = len(flatWords)
		m.BundleSHA256 = shaHex
		m.GeneratedAt = time.Now().UTC().Format(time.RFC3339)

		mBytes, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			log.Fatalf("marshal manifest: %v", err)
		}
		mBytes = append(mBytes, '\n')
		if err := os.WriteFile(*manifestPath, mBytes, 0o600); err != nil {
			log.Fatalf("write manifest %q: %v", *manifestPath, err)
		}
		fmt.Printf("Updated %s\n", *manifestPath)
	}
}
