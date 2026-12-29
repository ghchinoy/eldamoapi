package index

import (
	"regexp"
	"strings"
	"testing"
)

var etymologySampleJSONL = []byte(`{"id":"1","word":"SAY","language":"mp","speech":"root","gloss":"know, understand"}
{"id":"2","word":"saila","language":"q","speech":"adj","gloss":"wise","derivs":["SAY"]}
{"id":"3","word":"sael","language":"s","speech":"adj","gloss":"wise","derivs":["SAY"]}
{"id":"4","word":"IN(ID)","language":"p","speech":"root","gloss":"mind, inner thought"}
{"id":"5","word":"indō","language":"p","speech":"n","gloss":"interior reflection or mind","derivs":["IN(ID)"]}
{"id":"6","word":"indo","language":"q","speech":"n","gloss":"state of mind, inner thought","derivs":["indō"]}
{"id":"7","word":"ind","language":"s","speech":"n","gloss":"inner thought, heart","derivs":["indō"]}
{"id":"8","word":"Saelind","language":"s","speech":"fem-name","gloss":"Wise-heart","derivs":["sael","ind"]}
`)

func TestBuildEtymologyGraph_MultiSeedAndDirections(t *testing.T) {
	idx, err := NewIndex(etymologySampleJSONL)
	if err != nil {
		t.Fatalf("Failed to build index: %v", err)
	}

	// Ancestors from Saelind (8) with depth 3 should walk: 8 <- {3, 7} <- {1, 5} <- {4}
	ancGraph := idx.BuildEtymologyGraph([]string{"8"}, "ancestors", 3, 50)
	if len(ancGraph.SeedIDs) != 1 || ancGraph.SeedIDs[0] != "8" {
		t.Fatalf("Expected SeedIDs [8], got %v", ancGraph.SeedIDs)
	}
	if len(ancGraph.Nodes) != 6 {
		t.Fatalf("Expected 6 nodes in Saelind ancestor DAG, got %d: %+v", len(ancGraph.Nodes), ancGraph.Nodes)
	}
	if len(ancGraph.Edges) != 5 {
		t.Fatalf("Expected 5 directed edges in Saelind ancestor DAG, got %d: %+v", len(ancGraph.Edges), ancGraph.Edges)
	}
	if ancGraph.Truncated {
		t.Errorf("Expected Truncated=false for small DAG")
	}

	// Both directions from saila (2) and indo (6) at depth 2 should reach SAY (1), sael (3), indō (5), IN(ID) (4), ind (7)
	bothGraph := idx.BuildEtymologyGraph([]string{"2", "6"}, "both", 2, 50)
	if len(bothGraph.Nodes) != 7 {
		t.Fatalf("Expected 7 nodes for multi-seed both-direction depth 2, got %d: %+v", len(bothGraph.Nodes), bothGraph.Nodes)
	}

	// MaxNodes cap should set Truncated=true and bound node count
	capped := idx.BuildEtymologyGraph([]string{"8"}, "ancestors", 5, 3)
	if len(capped.Nodes) != 3 {
		t.Errorf("Expected capped node count 3, got %d", len(capped.Nodes))
	}
	if !capped.Truncated {
		t.Errorf("Expected Truncated=true when maxNodes cap is reached")
	}

	// MaxNodes cap must also bound oversized seed lists
	seedCapped := idx.BuildEtymologyGraph([]string{"1", "2", "3", "4", "5"}, "both", 2, 2)
	if len(seedCapped.Nodes) != 2 {
		t.Errorf("Expected seed-capped node count 2, got %d", len(seedCapped.Nodes))
	}
	if !seedCapped.Truncated {
		t.Errorf("Expected Truncated=true when seedIDs exceed maxNodes")
	}
}

func TestRenderLustrousDOT_SemanticInvariants(t *testing.T) {
	idx, err := NewIndex(etymologySampleJSONL)
	if err != nil {
		t.Fatalf("Failed to build index: %v", err)
	}

	g := idx.BuildEtymologyGraph([]string{"2", "8"}, "ancestors", 3, 50)
	dot := g.RenderLustrousDOT("Sapience · lineage")

	expectedSnippets := []string{
		`digraph etymology_lineage`,
		`label = "Sapience · lineage";`,
		`subgraph cluster_primitive`,
		`subgraph cluster_quenya`,
		`subgraph cluster_sindarin`,
		`labelloc = b;`,
		`class = "cat-cobalt";`,
		`class = "cat-emerald";`,
		`class="terminal"`,
		`class="emphasis"`,
		`ᴹ√SAY`,
		`√IN(ID)`,
		`✶indō`,
		`w_1 -> w_2 [class="cat-cobalt"];`,
		`w_3 -> w_8 [class="cat-emerald"];`,
		`subgraph cluster_key`,
	}
	for _, want := range expectedSnippets {
		if !strings.Contains(dot, want) {
			t.Errorf("Expected DOT output to contain %q, got:\n%s", want, dot)
		}
	}

	// Lustrous style law: zero inline hex colors or fontname attributes
	hexPattern := regexp.MustCompile(`#[0-9a-fA-F]{6}`)
	if hexPattern.MatchString(dot) {
		t.Errorf("Lustrous DOT must not contain inline hex colors:\n%s", dot)
	}
	if strings.Contains(strings.ToLower(dot), "fontname") {
		t.Errorf("Lustrous DOT must not contain inline fontname attributes:\n%s", dot)
	}
}

func TestBuildEtymologyGraph_TypedElementEdgesAndMithlondDOT(t *testing.T) {
	sample := []byte(`{"id":"1","word":"PEL","language":"p","speech":"root","gloss":"fence"}
{"id":"2","word":"pêl","language":"s","speech":"n","gloss":"fenced field","derivs":["PEL"],"deriv_ids":["1"]}
{"id":"3","word":"dôr","language":"s","speech":"n","gloss":"land"}
{"id":"4","word":"Pelennor","language":"s","speech":"place-name","gloss":"Fenced Land","elements":["s. pêl","s. dôr"],"element_ids":["2","3"]}
`)
	idx, err := NewIndex(sample)
	if err != nil {
		t.Fatalf("NewIndex failed: %v", err)
	}

	anchors := idx.GetRootAnchors("1")
	if len(anchors) != 1 || anchors[0].ID != "4" {
		t.Fatalf("GetRootAnchors(PEL) = %+v, want [Pelennor (4)]", anchors)
	}

	g := idx.BuildEtymologyGraph([]string{"4"}, "ancestors", 3, 20)
	if len(g.Edges) != 3 {
		t.Fatalf("expected 3 edges (1->2 diachronic, 2->4 element, 3->4 element), got %d: %+v", len(g.Edges), g.Edges)
	}
	if got := idx.EdgeKind("1", "2"); got != "diachronic" {
		t.Errorf("EdgeKind(1,2) = %q, want diachronic", got)
	}
	if got := idx.EdgeKind("2", "4"); got != "element" {
		t.Errorf("EdgeKind(2,4) = %q, want element", got)
	}

	dot := g.RenderLustrousDOT("Pelennor · lineage")
	for _, want := range []string{
		`w_1 -> w_2 [class="cat-emerald"];`,
		`w_2 -> w_4 [class="invoke cat-emerald"];`,
		`w_3 -> w_4 [class="invoke cat-emerald"];`,
		`k2 -> k3 [style=invis];`,
		`k3 -> k4 [label="compound element", class="invoke"];`,
		`{rank=same; k1; k2; k3; k4;}`,
	} {
		if !strings.Contains(dot, want) {
			t.Errorf("expected DOT to contain %q, got:\n%s", want, dot)
		}
	}
	if strings.Contains(dot, `style="dashed"`) {
		t.Errorf("Mithlond DOT element edges must use class=\"invoke\" rather than inline style=\"dashed\":\n%s", dot)
	}
}
