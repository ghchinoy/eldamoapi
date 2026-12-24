package index

import (
	"testing"
)

var sampleJSONL = []byte(`{"id":"101","word":"elen","language":"q","speech":"noun","gloss":"star","category":"primary"}
{"id":"102","word":"elendil","language":"q","speech":"noun","gloss":"star-lover","category":"primary","refs":["101"]}
{"id":"103","word":"silme","language":"q","speech":"noun","gloss":"starlight","notes_cleaned":"light of the silmaril star","category":"neo"}
{"id":"104","word":"ala","language":"s","speech":"verb","gloss":"grow","category":"primary"}
{"id":"105","word":"Elendil","language":"q","speech":"masc-name","gloss":"Elendil","category":"primary","refs":["102"]}
`)

func TestTriePrefixSearch(t *testing.T) {
	idx, err := NewIndex(sampleJSONL)
	if err != nil {
		t.Fatalf("Failed to build index: %v", err)
	}

	// 1. Test exact prefix search
	matches := idx.SearchPrefix("elen", "", "", "")
	if len(matches) != 3 {
		t.Errorf("Expected 3 prefix matches for 'elen', got %d", len(matches))
	}

	// 2. Test casing insensitivity
	matches = idx.SearchPrefix("ELEN", "", "", "")
	if len(matches) != 3 {
		t.Errorf("Expected casing insensitivity to match 3, got %d", len(matches))
	}

	// 3. Test filtering by language
	matches = idx.SearchPrefix("elen", "q", "", "")
	if len(matches) != 3 {
		t.Errorf("Expected 3 matching 'q' language, got %d", len(matches))
	}
	matches = idx.SearchPrefix("elen", "s", "", "")
	if len(matches) != 0 {
		t.Errorf("Expected 0 matching 's' language, got %d", len(matches))
	}

	// 4. Test exact match prefix 'elend'
	matches = idx.SearchPrefix("elend", "", "", "")
	if len(matches) != 2 {
		t.Errorf("Expected 2 matches for 'elend', got %d", len(matches))
	}
}

func TestInvertedKeywordSearch(t *testing.T) {
	idx, err := NewIndex(sampleJSONL)
	if err != nil {
		t.Fatalf("Failed to build index: %v", err)
	}

	// 1. Match in gloss
	matches := idx.SearchKeyword("grow", "", "", "")
	if len(matches) != 1 || matches[0].Word != "ala" {
		t.Errorf("Expected 'grow' to match 'ala', got %v", matches)
	}

	// 2. Multi-word intersection
	matches = idx.SearchKeyword("star lover", "", "", "")
	if len(matches) != 1 || matches[0].Word != "elendil" {
		t.Errorf("Expected 'star lover' to intersect match 'elendil', got %v", matches)
	}

	// 3. Match in cleaned notes
	matches = idx.SearchKeyword("silmaril", "", "", "")
	if len(matches) != 1 || matches[0].Word != "silme" {
		t.Errorf("Expected 'silmaril' in notes to match 'silme', got %v", matches)
	}

	// 4. Filtering on category
	matches = idx.SearchKeyword("star", "", "", "neo")
	if len(matches) != 1 || matches[0].Word != "silme" {
		t.Errorf("Expected 'star' category 'neo' filter to match 'silme', got %v", matches)
	}
}

func TestDerivations(t *testing.T) {
	idx, err := NewIndex(sampleJSONL)
	if err != nil {
		t.Fatalf("Failed to build index: %v", err)
	}

	// 102 (elendil) refs 101 (elen). That means 101 is the ancestor of 102, and 102 is the descendant of 101.
	ancestors := idx.GetDerivations("102", "ancestors")
	if len(ancestors) != 1 || ancestors[0].ID != "101" {
		t.Errorf("Expected ancestor of '102' to be '101', got %v", ancestors)
	}

	descendants := idx.GetDerivations("101", "descendants")
	if len(descendants) != 1 || descendants[0].ID != "102" {
		t.Errorf("Expected descendant of '101' to be '102', got %v", descendants)
	}
}

func TestGetRootAnchors(t *testing.T) {
	idx, err := NewIndex(sampleJSONL)
	if err != nil {
		t.Fatalf("Failed to build index: %v", err)
	}

	// 105 (Elendil, masc-name) is recursively derived from 101 (elen).
	anchors := idx.GetRootAnchors("101")
	if len(anchors) != 1 || anchors[0].ID != "105" {
		t.Errorf("Expected root anchor of '101' to be '105', got %v", anchors)
	}
}

func TestDerivations_WordFormResolutionAndDisambiguation(t *testing.T) {
	eldamoLike := []byte(`{"id":"1","word":"SAY","language":"mp","speech":"root","gloss":"know, understand"}
{"id":"2","word":"saila","language":"q","speech":"adj","gloss":"wise","derivs":["SAY"],"refs":["saila"]}
{"id":"3","word":"sael","language":"s","speech":"adj","gloss":"wise","derivs":["SAY"],"refs":["Sael","hael"]}
{"id":"4","word":"Saelind","language":"s","speech":"fem-name","gloss":"Wise-heart","derivs":["sael"]}
{"id":"5","word":"BEL","language":"pad","speech":"root","gloss":"friend (Adunaic)"}
{"id":"6","word":"BEL","language":"p","speech":"root","gloss":"strong (Elvish)"}
{"id":"7","word":"bêl-","language":"ad","speech":"vb","gloss":"to befriend","derivs":["BEL"]}
{"id":"8","word":"bel-","language":"q","speech":"vb","gloss":"be strong","derivs":["BEL"]}
{"id":"9","word":"en","language":"p","speech":"adv","gloss":"yonder"}
{"id":"10","word":"en","language":"q","speech":"adv","gloss":"look","derivs":["en"]}
`)

	idx, err := NewIndex(eldamoLike)
	if err != nil {
		t.Fatalf("Failed to build index: %v", err)
	}

	// 1. Word-form derivs resolve to canonical ancestor IDs (and in the right direction)
	anc := idx.GetDerivations("2", "ancestors")
	if len(anc) != 1 || anc[0].ID != "1" {
		t.Fatalf("Expected saila (2) ancestor to be SAY (1), got %+v", anc)
	}
	desc := idx.GetDerivations("1", "descendants")
	if len(desc) != 2 {
		t.Fatalf("Expected SAY (1) to have 2 direct descendants (saila, sael), got %d", len(desc))
	}

	// 2. Recursive root anchors work through resolved word-form chains (SAY -> sael -> Saelind)
	anchors := idx.GetRootAnchors("1")
	if len(anchors) != 1 || anchors[0].ID != "4" {
		t.Fatalf("Expected SAY (1) root anchor to be Saelind (4), got %+v", anchors)
	}

	// 3. Language-era disambiguation: ad -> pad BEL (5), q -> p BEL (6)
	adAnc := idx.GetDerivations("7", "ancestors")
	if len(adAnc) != 1 || adAnc[0].ID != "5" {
		t.Errorf("Expected Adûnaic bêl- (7) to resolve to pad BEL (5), got %+v", adAnc)
	}
	qAnc := idx.GetDerivations("8", "ancestors")
	if len(qAnc) != 1 || qAnc[0].ID != "6" {
		t.Errorf("Expected Quenya bel- (8) to resolve to p BEL (6), got %+v", qAnc)
	}

	// 4. Never self-loop on homonymous word forms: en(q, 10) -> en(p, 9)
	enAnc := idx.GetDerivations("10", "ancestors")
	if len(enAnc) != 1 || enAnc[0].ID != "9" {
		t.Errorf("Expected Quenya en (10) to resolve to p en (9) without self-loop, got %+v", enAnc)
	}
}
