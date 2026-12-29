package index_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/ghchinoy/eldamoapi/data"
	"github.com/ghchinoy/eldamoapi/index"
)

// goldenWordIDs are canonical Eldamo page-IDs referenced in documentation,
// linguistic use cases, and precursor-shield verification.
var goldenWordIDs = []string{
	"444171573",  // S. calar ((portable) lamp)
	"207957919",  // S. calardan (lampwright)
	"2071154627", // P. LIK (root)
	"1286590257", // P. WIR (root -> Vairë)
	"4063999805", // Q. calma (lamp)
	"1319998893", // Q. elen (star)
}

func loadEmbeddedBundle(t *testing.T) ([]byte, *index.Index) {
	t.Helper()
	raw, err := data.GetJSONL()
	if err != nil {
		t.Fatalf("data.GetJSONL() failed: %v", err)
	}
	idx, err := index.NewIndex(raw)
	if err != nil {
		t.Fatalf("index.NewIndex() failed: %v", err)
	}
	return raw, idx
}

func TestEmbeddedBundleInvariants(t *testing.T) {
	raw, idx := loadEmbeddedBundle(t)

	// 1. Validate every raw JSONL line for duplicate/empty IDs and empty words.
	reader := bufio.NewReader(bytes.NewReader(raw))
	seenIDs := make(map[string]struct{}, len(idx.Words))
	rowCount := 0
	for {
		line, err := reader.ReadBytes('\n')
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("reading JSONL line %d: %v", rowCount+1, err)
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		rowCount++

		var w index.FlatWord
		if err := json.Unmarshal(line, &w); err != nil {
			t.Fatalf("invalid JSON on line %d: %v", rowCount, err)
		}
		if strings.TrimSpace(w.ID) == "" {
			t.Fatalf("empty page-id on line %d (word=%q)", rowCount, w.Word)
		}
		if strings.TrimSpace(w.Word) == "" {
			t.Fatalf("empty word on line %d (id=%q)", rowCount, w.ID)
		}
		if _, dup := seenIDs[w.ID]; dup {
			t.Fatalf("duplicate page-id %q on line %d", w.ID, rowCount)
		}
		seenIDs[w.ID] = struct{}{}
	}

	// 2. Sanity floors on corpus size and index structures.
	if rowCount < 22000 {
		t.Errorf("expected at least 22000 lexicon rows, got %d", rowCount)
	}
	if len(idx.Words) != rowCount {
		t.Errorf("len(idx.Words)=%d does not match JSONL row count=%d", len(idx.Words), rowCount)
	}
	if len(idx.InvertedMap) < 10000 {
		t.Errorf("expected at least 10000 inverted-index tokens, got %d", len(idx.InvertedMap))
	}

	// 3. Language, speech, and precursor coverage floors.
	langCounts := make(map[string]int)
	speechCounts := make(map[string]int)
	withPrecursors := 0
	for _, w := range idx.Words {
		langCounts[w.Language]++
		speechCounts[w.Speech]++
		if len(w.Precursors) > 0 {
			withPrecursors++
		}
	}

	minLangs := map[string]int{
		"q":  3000,
		"nq": 2500,
		"s":  2000,
		"ns": 1000,
		"p":  1500,
		"g":  1000,
	}
	for lang, floor := range minLangs {
		if langCounts[lang] < floor {
			t.Errorf("language %q count=%d below floor %d", lang, langCounts[lang], floor)
		}
	}

	for _, speech := range []string{"n", "adj", "vb", "root", "masc-name", "place-name", "proper-name"} {
		if speechCounts[speech] == 0 {
			t.Errorf("expected non-zero entries for speech %q", speech)
		}
	}

	if withPrecursors < 7000 {
		t.Errorf("expected at least 7000 words with precursors, got %d", withPrecursors)
	}

	// 4. Derivation & compound-element graph integrity: populated and free of self-loops.
	if len(idx.DerivsSource) < 15000 {
		t.Errorf("expected at least 15000 words with ancestor derivations/elements, got %d", len(idx.DerivsSource))
	}
	for id, ancestors := range idx.DerivsSource {
		if slices.Contains(ancestors, id) {
			t.Errorf("self-loop detected in DerivsSource for word ID %q", id)
		}
	}
	for id, descendants := range idx.DerivsTarget {
		if slices.Contains(descendants, id) {
			t.Errorf("self-loop detected in DerivsTarget for word ID %q", id)
		}
	}
}

// TestEmbeddedBundlePrecursorShield guards against the recursive precursor leak
// resolved in commit a6604ca (docs/recursive_precursor_leak_resolution.md).
func TestEmbeddedBundlePrecursorShield(t *testing.T) {
	_, idx := loadEmbeddedBundle(t)

	calar, found := idx.GetWord("444171573")
	if !found {
		t.Fatal("golden word 444171573 (S. calar) not found")
	}
	if calar.Word != "calar" || calar.Language != "s" {
		t.Fatalf("unexpected entry for 444171573: word=%q lang=%q", calar.Word, calar.Language)
	}
	if !slices.Contains(calar.Derivs, "KAL") {
		t.Errorf("expected S. calar derivs to contain \"KAL\", got %v", calar.Derivs)
	}
	if slices.Contains(calar.Derivs, "DṆTṆ") {
		t.Errorf("precursor leak regression: S. calar derivs contains Gnomish root \"DṆTṆ\": %v", calar.Derivs)
	}
	if !slices.Contains(calar.Precursors, "g. dant") {
		t.Errorf("expected S. calar precursors to contain \"g. dant\", got %v", calar.Precursors)
	}
}

func TestEmbeddedBundleGoldenQueries(t *testing.T) {
	_, idx := loadEmbeddedBundle(t)

	// 1. All golden page IDs resolve cleanly.
	for _, id := range goldenWordIDs {
		if _, ok := idx.GetWord(id); !ok {
			t.Errorf("golden word ID %q missing from embedded bundle", id)
		}
	}

	// 2. Keyword search finds Q. elen ("star").
	starMatches := idx.SearchKeyword("star", "q", "", "")
	foundElen := false
	for _, w := range starMatches {
		if w.ID == "1319998893" && w.Word == "elen" {
			foundElen = true
			break
		}
	}
	if !foundElen {
		t.Errorf("SearchKeyword(\"star\", \"q\") did not return Q. elen (1319998893)")
	}

	// 3. Prefix search finds Q. elend- words.
	prefixMatches := idx.SearchPrefix("elend", "q", "", "")
	if len(prefixMatches) == 0 {
		t.Errorf("SearchPrefix(\"elend\", \"q\") returned 0 matches")
	}

	// 4. Ancestor derivation for S. calar resolves P. KAL root.
	ancestors := idx.GetDerivations("444171573", "ancestors")
	foundKAL := false
	for _, a := range ancestors {
		if a.Word == "KAL" && a.Language == "p" {
			foundKAL = true
			break
		}
	}
	if !foundKAL {
		t.Errorf("GetDerivations(\"444171573\", \"ancestors\") did not resolve P. KAL root (got %d ancestors)", len(ancestors))
	}

	// 5. Descendants for P. LIK (2071154627) and root anchors for P. WIR (1286590257 -> Vairë).
	likDescs := idx.GetDerivations("2071154627", "descendants")
	if len(likDescs) == 0 {
		t.Errorf("GetDerivations(\"2071154627\", \"descendants\") returned 0 descendants")
	}
	anchors := idx.GetRootAnchors("1286590257")
	if len(anchors) == 0 {
		t.Errorf("GetRootAnchors(\"1286590257\") returned 0 anchors")
	}
}

// TestEmbeddedBundleRootAnchorsAndStructuredLineage verifies that structured
// <element> and <ref><deriv> edges from eldamo-data.xml populate canonical root
// anchors and multi-hop etymology graphs (eldamo-server-81d.4).
func TestEmbeddedBundleRootAnchorsAndStructuredLineage(t *testing.T) {
	_, idx := loadEmbeddedBundle(t)

	assertAnchor := func(rootID, rootLabel, wantID, wantWord string) {
		t.Helper()
		anchors := idx.GetRootAnchors(rootID)
		if len(anchors) == 0 {
			t.Fatalf("GetRootAnchors(%s %s) returned 0 anchors", rootLabel, rootID)
		}
		for _, a := range anchors {
			if a.ID == wantID {
				return
			}
		}
		t.Errorf("GetRootAnchors(%s %s) returned %d anchors but missed expected %s (%s)",
			rootLabel, rootID, len(anchors), wantWord, wantID)
	}

	// Major roots tested in the 2026-12-28 Opencode review.
	assertAnchor("721831795", "√MBAR", "3798316169", "Eldamar")
	assertAnchor("1642382925", "√PEL", "2700594319", "Pelennor")
	assertAnchor("1642382925", "√PEL", "363270689", "Pelargir")
	assertAnchor("2828293081", "ᴹ√KEM", "1938325883", "Kementári")
	assertAnchor("2828293081", "ᴹ√KEM", "1006418195", "Cemendur")
	assertAnchor("1501200451", "√KIR", "197607911", "Círdan")
	assertAnchor("1501200451", "√KIR", "1230401935", "Ciryatan")

	// √RED has structured descendants (even though it has no attested proper names).
	if descs := idx.GetDerivations("3812309983", "descendants"); len(descs) == 0 {
		t.Errorf("GetDerivations(√RED 3812309983, descendants) returned 0 entries")
	}

	// Nested <ref><deriv> ancestors for peler (via nested mp. PEL(ES) -> p. PEL) and carrëa.
	pelerAnc := idx.GetDerivations("2790153967", "ancestors")
	foundPEL := false
	for _, a := range pelerAnc {
		if a.ID == "1642382925" {
			foundPEL = true
			break
		}
	}
	if !foundPEL {
		t.Errorf("GetDerivations(peler 2790153967, ancestors) did not include √PEL (1642382925); got %d ancestors", len(pelerAnc))
	}

	carreaAnc := idx.GetDerivations("3002688151", "ancestors")
	if len(carreaAnc) == 0 {
		t.Errorf("GetDerivations(carrëa 3002688151, ancestors) returned 0 entries")
	}

	// Multi-seed etymology graph over previously-unlinked entries must produce
	// both diachronic and compound-element edges.
	seeds := []string{
		"1006418195", // Q. Cemendur
		"162356279",  // NQ. cemendur
		"491409011",  // Q. aranië
		"948571127",  // NQ. hyerundurië
		"2790153967", // MQ. peler
		"3002688151", // Q. carrëa
		"4002467419", // Q. larmo
	}
	graph := idx.BuildEtymologyGraph(seeds, "ancestors", 2, 60)
	if len(graph.Edges) < 10 {
		t.Errorf("expected rich ancestor edges across 7 seeds, got only %d edges (%d nodes)", len(graph.Edges), len(graph.Nodes))
	}
	var hasDiachronic, hasElement bool
	for _, e := range graph.Edges {
		switch e.Kind {
		case "diachronic":
			hasDiachronic = true
		case "element":
			hasElement = true
		}
	}
	if !hasDiachronic || !hasElement {
		t.Errorf("expected both diachronic and element edge kinds, got diachronic=%v element=%v", hasDiachronic, hasElement)
	}

	// Phase 2 (P1): strict "quenya" hides NQ. cemendur, while include_neo=true and "q,nq" surface both.
	strictLangs, unk := idx.ResolveLanguages("quenya", false)
	if len(unk) != 0 {
		t.Fatalf("unexpected unknown langs: %v", unk)
	}
	strictHits, err := idx.SearchWithOptions("cemendur", index.SearchOptions{Languages: strictLangs})
	if err != nil {
		t.Fatalf("strict cemendur search error: %v", err)
	}
	for _, m := range strictHits {
		if m.Word.Language == "nq" {
			t.Errorf("strict quenya search unexpectedly returned nq entry %s", m.Word.ID)
		}
	}

	neoLangs, unk := idx.ResolveLanguages("quenya", true)
	if len(unk) != 0 {
		t.Fatalf("unexpected unknown langs: %v", unk)
	}
	neoHits, err := idx.SearchWithOptions("cemendur", index.SearchOptions{Languages: neoLangs})
	if err != nil {
		t.Fatalf("include_neo cemendur search error: %v", err)
	}
	var foundQ, foundNQ bool
	for _, m := range neoHits {
		if m.Word.ID == "1006418195" {
			foundQ = true
		}
		if m.Word.ID == "162356279" {
			foundNQ = true
		}
	}
	if !foundQ || !foundNQ {
		t.Errorf("include_neo cemendur search expected both Q. Cemendur (1006418195) and NQ. cemendur (162356279), got foundQ=%v foundNQ=%v", foundQ, foundNQ)
	}

	// Phase 3 (P2): RE2 regex notes search surfaces buried prose mentions with snippets.
	srHits, err := idx.SearchWithOptions(`\[sr\]`, index.SearchOptions{SearchIn: "notes", Regex: true})
	if err != nil {
		t.Fatalf("regex notes search for \\[sr\\] error: %v", err)
	}
	if len(srHits) == 0 || srHits[0].MatchSnippet == "" {
		t.Errorf("expected regex notes search for \\[sr\\] to return matches with snippet, got %d hits", len(srHits))
	}
}

func TestCompareBundles(t *testing.T) {
	oldJSONL := []byte(`{"id":"1","word":"elen","language":"q","speech":"n","gloss":"star"}
{"id":"2","word":"elendil","language":"q","speech":"masc-name","gloss":"star-lover","derivs":["elen"]}
{"id":"3","word":"oldword","language":"s","speech":"n","gloss":"deprecated"}
`)
	newJSONL := []byte(`{"id":"1","word":"elen","language":"q","speech":"n","gloss":"star, fixed star"}
{"id":"2","word":"elendil","language":"q","speech":"masc-name","gloss":"star-lover","derivs":["elen"]}
{"id":"4","word":"silme","language":"q","speech":"n","gloss":"starlight","derivs":["elen"]}
`)

	oldIdx, err := index.NewIndex(oldJSONL)
	if err != nil {
		t.Fatalf("old NewIndex failed: %v", err)
	}
	newIdx, err := index.NewIndex(newJSONL)
	if err != nil {
		t.Fatalf("new NewIndex failed: %v", err)
	}

	diff := index.CompareBundles(oldIdx, newIdx)
	if diff.OldWordCount != 3 || diff.NewWordCount != 3 || diff.WordCountDelta != 0 {
		t.Errorf("unexpected counts: %+v", diff)
	}
	if !slices.Equal(diff.AddedIDs, []string{"4"}) {
		t.Errorf("expected AddedIDs=[4], got %v", diff.AddedIDs)
	}
	if !slices.Equal(diff.RemovedIDs, []string{"3"}) {
		t.Errorf("expected RemovedIDs=[3], got %v", diff.RemovedIDs)
	}
	if !slices.Equal(diff.ModifiedWordIDs, []string{"1"}) {
		t.Errorf("expected ModifiedWordIDs=[1], got %v", diff.ModifiedWordIDs)
	}
	if diff.LanguageDeltas["q"] != 1 || diff.LanguageDeltas["s"] != -1 {
		t.Errorf("unexpected LanguageDeltas: %v", diff.LanguageDeltas)
	}
	if diff.DerivEdgeDelta != 1 {
		t.Errorf("expected DerivEdgeDelta=1, got %d", diff.DerivEdgeDelta)
	}

	// Removal ratio is 1/3 (0.333): fails at 0.05, passes at 0.50 when golden IDs remain.
	if err := diff.ValidateUpgrade(0.05, []string{"1", "2"}); err == nil {
		t.Error("expected ValidateUpgrade to reject 33% removal ratio with 5% limit")
	}
	if err := diff.ValidateUpgrade(0.50, []string{"1", "2"}); err != nil {
		t.Errorf("expected ValidateUpgrade to accept 33%% removal ratio with 50%% limit, got: %v", err)
	}
	if err := diff.ValidateUpgrade(0.50, []string{"1", "3"}); err == nil {
		t.Error("expected ValidateUpgrade to reject missing required golden ID \"3\"")
	}
}

// TestBundleDiffAgainstPrevious compares the currently embedded bundle against
// a previous Eldamo bundle file when ELDAMO_COMPARE_BUNDLE is set, e.g.:
//
//	ELDAMO_COMPARE_BUNDLE=/tmp/eldamo-0.8.13.jsonl.gz go test -v ./index -run TestBundleDiffAgainstPrevious
func TestBundleDiffAgainstPrevious(t *testing.T) {
	prevPath := strings.TrimSpace(os.Getenv("ELDAMO_COMPARE_BUNDLE"))
	if prevPath == "" {
		t.Skip("set ELDAMO_COMPARE_BUNDLE=/path/to/previous.jsonl.gz to run cross-version bundle diff")
	}

	oldIdx, err := index.LoadBundleFile(prevPath)
	if err != nil {
		t.Fatalf("LoadBundleFile(%q) failed: %v", prevPath, err)
	}
	_, newIdx := loadEmbeddedBundle(t)

	diff := index.CompareBundles(oldIdx, newIdx)
	t.Logf("\n%s", diff.Summary())

	if err := diff.ValidateUpgrade(0.05, goldenWordIDs); err != nil {
		t.Fatalf("cross-version upgrade validation failed: %v", err)
	}
}

func TestEmbeddedBundleMatchesManifest(t *testing.T) {
	_, idx := loadEmbeddedBundle(t)

	manifest, err := data.GetManifest()
	if err != nil {
		t.Fatalf("data.GetManifest() failed: %v", err)
	}
	if manifest.EldamoVersion == "" || manifest.SourceTag == "" || manifest.SourceCommit == "" {
		t.Fatalf("manifest missing required provenance fields: %+v", manifest)
	}
	if gotSHA := data.BundleSHA256(); gotSHA != manifest.BundleSHA256 {
		t.Errorf("manifest bundle_sha256=%q does not match embedded eldamo.jsonl.gz sha256=%q", manifest.BundleSHA256, gotSHA)
	}
	if len(idx.Words) != manifest.WordCount {
		t.Errorf("manifest word_count=%d does not match loaded index word count=%d", manifest.WordCount, len(idx.Words))
	}
}
