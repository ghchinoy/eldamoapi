package index

import (
	"fmt"
	"sort"
	"strings"
)

// Default and maximum bounds for BuildEtymologyGraph traversal.
const (
	DefaultEtymologyMaxDepth = 3
	MaxEtymologyDepth        = 6
	DefaultEtymologyMaxNodes = 60
	MaxEtymologyNodes        = 150
)

// EtymologyNode represents a single Eldamo entry inside an etymological DAG.
type EtymologyNode struct {
	ID       string `json:"id"`
	Word     string `json:"word"`
	Language string `json:"language"`
	Cluster  string `json:"cluster"`
	Speech   string `json:"speech"`
	Gloss    string `json:"gloss,omitempty"`
	Mark     string `json:"mark,omitempty"`
	IsSeed   bool   `json:"is_seed,omitempty"`
}

// EtymologyEdge represents a directed diachronic derivation edge (ancestor -> descendant).
type EtymologyEdge struct {
	From string `json:"from"`
	To   string `json:"to"`
	Kind string `json:"kind"`
}

// EtymologyGraph is a deterministic, multi-hop diachronic DAG over Eldamo entries.
type EtymologyGraph struct {
	SeedIDs   []string        `json:"seed_ids"`
	Direction string          `json:"direction"`
	MaxDepth  int             `json:"max_depth"`
	Truncated bool            `json:"truncated,omitempty"`
	Nodes     []EtymologyNode `json:"nodes"`
	Edges     []EtymologyEdge `json:"edges"`
}

// BuildEtymologyGraph traverses ancestor and/or descendant derivations starting from
// one or more Eldamo page IDs and returns a bounded, deterministically ordered DAG.
func (idx *Index) BuildEtymologyGraph(seedIDs []string, direction string, maxDepth int, maxNodes int) *EtymologyGraph {
	dir := strings.ToLower(strings.TrimSpace(direction))
	switch dir {
	case "ancestors", "descendants", "both":
	default:
		dir = "both"
	}

	if maxDepth <= 0 {
		maxDepth = DefaultEtymologyMaxDepth
	}
	if maxDepth > MaxEtymologyDepth {
		maxDepth = MaxEtymologyDepth
	}

	if maxNodes <= 0 {
		maxNodes = DefaultEtymologyMaxNodes
	}
	if maxNodes > MaxEtymologyNodes {
		maxNodes = MaxEtymologyNodes
	}

	type queueItem struct {
		id    string
		depth int
	}

	visited := make(map[string]bool)
	seedSet := make(map[string]bool)
	var validSeeds []string
	var queue []queueItem

	truncated := false
	for _, rawID := range seedIDs {
		id := strings.TrimSpace(rawID)
		if id == "" || seedSet[id] {
			continue
		}
		if _, ok := idx.Words[id]; !ok {
			continue
		}
		if len(visited) >= maxNodes {
			truncated = true
			break
		}
		seedSet[id] = true
		visited[id] = true
		validSeeds = append(validSeeds, id)
		queue = append(queue, queueItem{id: id, depth: 0})
	}

	for len(queue) > 0 {
		curr := queue[0]
		queue = queue[1:]

		if curr.depth >= maxDepth {
			continue
		}

		var neighbors []string
		if dir == "ancestors" || dir == "both" {
			neighbors = append(neighbors, idx.DerivsSource[curr.id]...)
		}
		if dir == "descendants" || dir == "both" {
			neighbors = append(neighbors, idx.DerivsTarget[curr.id]...)
		}

		for _, nextID := range neighbors {
			if _, ok := idx.Words[nextID]; !ok {
				continue
			}
			if visited[nextID] {
				continue
			}
			if len(visited) >= maxNodes {
				truncated = true
				break
			}
			visited[nextID] = true
			queue = append(queue, queueItem{id: nextID, depth: curr.depth + 1})
		}
		if truncated {
			break
		}
	}

	nodes := make([]EtymologyNode, 0, len(visited))
	for id := range visited {
		w := idx.Words[id]
		gloss := w.Gloss
		if gloss == "" {
			gloss = w.NGloss
		}
		nodes = append(nodes, EtymologyNode{
			ID:       w.ID,
			Word:     w.Word,
			Language: w.Language,
			Cluster:  classifyLanguageCluster(w.Language),
			Speech:   w.Speech,
			Gloss:    gloss,
			Mark:     w.Mark,
			IsSeed:   seedSet[w.ID],
		})
	}

	sort.Slice(nodes, func(i, j int) bool {
		pi, pj := clusterOrder(nodes[i].Cluster), clusterOrder(nodes[j].Cluster)
		if pi != pj {
			return pi < pj
		}
		if nodes[i].Language != nodes[j].Language {
			return nodes[i].Language < nodes[j].Language
		}
		if nodes[i].Word != nodes[j].Word {
			return nodes[i].Word < nodes[j].Word
		}
		return nodes[i].ID < nodes[j].ID
	})

	type edgeKey struct{ from, to string }
	seenEdges := make(map[edgeKey]bool)
	var edges []EtymologyEdge
	for childID := range visited {
		for _, ancID := range idx.DerivsSource[childID] {
			if !visited[ancID] {
				continue
			}
			k := edgeKey{from: ancID, to: childID}
			if seenEdges[k] {
				continue
			}
			seenEdges[k] = true
			edges = append(edges, EtymologyEdge{
				From: ancID,
				To:   childID,
				Kind: idx.EdgeKind(ancID, childID),
			})
		}
	}

	sort.Slice(edges, func(i, j int) bool {
		if edges[i].From != edges[j].From {
			return edges[i].From < edges[j].From
		}
		return edges[i].To < edges[j].To
	})

	return &EtymologyGraph{
		SeedIDs:   validSeeds,
		Direction: dir,
		MaxDepth:  maxDepth,
		Truncated: truncated,
		Nodes:     nodes,
		Edges:     edges,
	}
}

func classifyLanguageCluster(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "p", "mp", "ep", "np", "pad":
		return "primitive"
	case "q", "mq", "nq", "eq", "aq", "van":
		return "quenya"
	case "s", "ns", "os", "n", "en", "on", "g", "ilk":
		return "sindarin"
	default:
		return "other"
	}
}

func clusterOrder(cluster string) int {
	switch cluster {
	case "primitive":
		return 0
	case "quenya":
		return 1
	case "sindarin":
		return 2
	default:
		return 3
	}
}

// RenderLustrousDOT serializes the EtymologyGraph into a semantic Graphviz DOT
// document compatible with the bundled Mithlond Graphviz theme (mithlond.gvpr)
// and Lustrous Graphviz (zero inline hex colors or font names; uses semantic
// class attributes and era/language clusters).
func (g *EtymologyGraph) RenderLustrousDOT(title string) string {
	if strings.TrimSpace(title) == "" {
		title = "Eldamo · etymological lineage"
	}

	var b strings.Builder
	b.WriteString("// Semantic Graphviz DOT generated by eldamo-server (Mithlond / Lustrous-compatible).\n")
	b.WriteString("digraph etymology_lineage {\n")
	fmt.Fprintf(&b, "  label = %q;\n", title)
	b.WriteString("  ranksep = 0.62;\n")
	b.WriteString("  nodesep = 0.42;\n")
	b.WriteString("  newrank = true;\n\n")

	byCluster := map[string][]EtymologyNode{}
	nodeCluster := make(map[string]string, len(g.Nodes))
	for _, n := range g.Nodes {
		byCluster[n.Cluster] = append(byCluster[n.Cluster], n)
		nodeCluster[n.ID] = n.Cluster
	}

	type clusterSpec struct {
		key       string
		name      string
		label     string
		className string
		bottomLbl bool
	}

	specs := []clusterSpec{
		{key: "primitive", name: "cluster_primitive", label: "Primitive Elvish · roots & stems"},
		{key: "quenya", name: "cluster_quenya", label: "Quenya lineage", className: "cat-cobalt", bottomLbl: true},
		{key: "sindarin", name: "cluster_sindarin", label: "Sindarin lineage", className: "cat-emerald", bottomLbl: true},
		{key: "other", name: "cluster_other", label: "Other tongues", className: "muted", bottomLbl: true},
	}

	for _, spec := range specs {
		cNodes := byCluster[spec.key]
		if len(cNodes) == 0 {
			continue
		}
		fmt.Fprintf(&b, "  subgraph %s {\n", spec.name)
		fmt.Fprintf(&b, "    label = %q;\n", spec.label)
		if spec.bottomLbl {
			b.WriteString("    labelloc = b;\n")
		}
		if spec.className != "" {
			fmt.Fprintf(&b, "    class = %q;\n", spec.className)
		}
		for _, n := range cNodes {
			nodeID := dotNodeID(n.ID)
			lbl := formatDOTNodeLabel(n)
			cls := dotNodeClass(n)
			if cls != "" {
				fmt.Fprintf(&b, "    %s [label=%s, class=%q];\n", nodeID, dotQuote(lbl), cls)
			} else {
				fmt.Fprintf(&b, "    %s [label=%s];\n", nodeID, dotQuote(lbl))
			}
		}
		b.WriteString("  }\n\n")
	}

	hasElementEdge := false
	for _, e := range g.Edges {
		fromID := dotNodeID(e.From)
		toID := dotNodeID(e.To)
		var classes []string
		if e.Kind == "element" {
			hasElementEdge = true
			classes = append(classes, "invoke")
		}
		switch nodeCluster[e.To] {
		case "quenya":
			classes = append(classes, "cat-cobalt")
		case "sindarin":
			classes = append(classes, "cat-emerald")
		}
		if len(classes) > 0 {
			fmt.Fprintf(&b, "  %s -> %s [class=%q];\n", fromID, toID, strings.Join(classes, " "))
		} else {
			fmt.Fprintf(&b, "  %s -> %s;\n", fromID, toID)
		}
	}

	if len(g.Edges) > 0 {
		b.WriteString("\n  subgraph cluster_key {\n")
		b.WriteString("    label = \"Notation key\";\n")
		b.WriteString("    class = \"legend\";\n")
		b.WriteString("    node [label=\"\", width=0.22, height=0.18];\n")
		b.WriteString("    k1 -> k2 [label=\"diachronic descent\"];\n")
		if hasElementEdge {
			b.WriteString("    k2 -> k3 [style=invis];\n")
			b.WriteString("    k3 -> k4 [label=\"compound element\", class=\"invoke\"];\n")
			b.WriteString("    {rank=same; k1; k2; k3; k4;}\n")
		} else {
			b.WriteString("    {rank=same; k1; k2;}\n")
		}
		b.WriteString("  }\n")
	}

	b.WriteString("}\n")
	return b.String()
}

func dotNodeID(id string) string {
	var b strings.Builder
	b.WriteString("w_")
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteRune('_')
		}
	}
	return b.String()
}

func dotNodeClass(n EtymologyNode) string {
	if strings.EqualFold(n.Speech, "root") {
		return "terminal"
	}
	if n.IsSeed {
		return "emphasis"
	}
	return ""
}

func formatDOTNodeLabel(n EtymologyNode) string {
	head := n.Word
	if strings.EqualFold(n.Speech, "root") && !strings.HasPrefix(head, "√") {
		switch strings.ToLower(n.Language) {
		case "mp":
			head = "ᴹ√" + head
		case "ep":
			head = "ᴱ√" + head
		default:
			head = "√" + head
		}
	} else if n.Cluster == "primitive" && !strings.HasPrefix(head, "✶") && !strings.HasPrefix(head, "*") {
		head = "✶" + head
	}

	gloss := truncateRunes(strings.TrimSpace(n.Gloss), 36)
	if gloss == "" {
		return head
	}
	return head + "\n" + gloss
}

func truncateRunes(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	if max <= 1 {
		return "…"
	}
	return strings.TrimSpace(string(runes[:max-1])) + "…"
}

func dotQuote(s string) string {
	replacer := strings.NewReplacer(
		`\`, `\\`,
		`"`, `\"`,
		"\n", `\n`,
	)
	return `"` + replacer.Replace(s) + `"`
}
