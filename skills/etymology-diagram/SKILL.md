---
name: etymology-diagram
description: Build combined diachronic etymological DAG and synchronic morphological word-formation diagrams for Tolkien Elvish words, names, and neologisms using Eldamo MCP tools and semantic Graphviz DOT with the bundled Mithlond theme. Use when visualizing how Quenya or Sindarin words descend from Primitive Elvish roots and compose via compounding or affixation.
---

# Etymology & Word-Formation Diagram

This skill creates **diachronic etymological DAGs** fused with **synchronic morphological word-formation trees** for attested Elvish words, generated names, and Neo-Elvish neologisms.

* **Diachronic layer (historical descent):** Primitive Elvish roots & stems (`√`, `✶`) evolving through documented sound shifts into Quenya and Sindarin forms.
* **Synchronic layer (morphological formation):** How attested stems and affixes combine via compounding, elision, mutation, and affixation into the target word or neologism.
* Because compounding merges multiple ancestral lineages into a single resultant form, the combined visualization is a **Directed Acyclic Graph (DAG)** rather than a strict tree.

---

## 1. Recommended Default Tools

Use this default tool stack unless the user explicitly asks for an alternative renderer (e.g., Mermaid or plain ASCII):

### A. Eldamo MCP Tools (Lexicon & Verified Lineage Backbone)

| Order | Tool | Purpose |
| :--- | :--- | :--- |
| **1** | `enquire_lexicon` | Locate candidate roots, stems, affixes, and attested compounds and capture their unique Eldamo page IDs. |
| **2** | `get_etymology_graph` *(primary default)* | Pass one or more seed page IDs with `direction: "ancestors"` (or `"both"`) and `format: "both"` (or `"dot"`) to obtain the server-verified diachronic graph and a ready-to-extend semantic DOT skeleton. |
| **3** | `get_word_details` | Read `notes_cleaned`, sound-shift commentary, and manuscript citations (PE17, VT41, MR, WJ, Ety) for accurate edge labels. |
| **4** | `get_root_anchors` | Retrieve attested proper-name descendants (e.g., *Saelind*, *Elendil*) to include as dashed structural parallels (`async`). |

### B. Local Visual Renderer (Default Styling Engine)

| Priority | Tool / Command | When to Use |
| :--- | :--- | :--- |
| **Default** | **Bundled Mithlond theme** (`scripts/render.sh --layout dot <file>.dot`) | Preferred whenever Graphviz (`gvpr`, `dot`) is installed locally. Bundled in `skills/etymology-diagram/scripts/` (`mithlond.gvpr` + `render.sh`). Produces light ("Mithlond Day") and dark ("Mithlond Night") `.webp` (or `--format svg\|png\|pdf`) diagrams with macOS bash 3.2 compatibility. |
| **Fallback 1** | Plain Graphviz (`dot -Tsvg` / `dot -Tpng`) | When `dot` is installed locally without `gvpr` or `cwebp`. |
| **Fallback 2** | Raw semantic `.dot` (plus optional Mermaid `flowchart TD`) | Headless / remote environments with no local Graphviz binary. Always emit valid semantic `.dot` using the `class="..."` grammar below so it renders cleanly downstream with `mithlond.gvpr` (or any compatible semantic Graphviz theme) without edits. |

---

## 2. Semantic DOT Visual Grammar (Mithlond Contract)

Never hardcode inline hex colors or `fontname` attributes. Express meaning purely through `class="..."` attributes so `mithlond.gvpr` (and compatible semantic Graphviz themes) styles both light and dark themes automatically:

### Era & Language Clusters
| Cluster | Class | Label Position | Role |
| :--- | :--- | :--- | :--- |
| `cluster_primitive` | *(neutral)* | Top (`labelloc = t`, default) | Primitive Elvish roots (`√`, `ᴹ√`, `ᴱ√`), primitive stems (`✶`), and ancestral suffixes |
| `cluster_quenya` | `cat-cobalt` | Bottom (`labelloc = b`) | Quenya & Neo-Quenya reflexes, stems, affixes, and resultant coinages |
| `cluster_sindarin` | `cat-emerald` | Bottom (`labelloc = b`) | Sindarin, Noldorin & Neo-Sindarin reflexes, stems, attested models, and coinages |
| `cluster_other` | `muted` | Bottom (`labelloc = b`) | Optional Adûnaic, Telerin, or other non-Q/S cognates when relevant |
| `cluster_key` | `legend` | Top (frameless) | Compact bottom notation key centered beneath both branches |

> **Layout rule:** Set `labelloc = b;` on child language clusters (`cluster_quenya`, `cluster_sindarin`) so incoming diachronic arrows descending from `cluster_primitive` never cross cluster title text.

### Node Classes
* **`terminal`**: Primitive roots (`√SAN`, `ᴹ√SAY`, `√IN(ID)`).
* *(default / untagged)*: Attested component words, affixes, primitive stems, and attested compounds (e.g., `Saelind`).
* **`badge`**: Reconstructed intermediate compound stems that are not independently attested (e.g., `*sailind- · wise-mind`). Do not combine `badge` with the enclosing cluster's `cat-*` class or the pill border will blend into the cluster tint.
* **`emphasis`**: Queried attested focus word(s) when diagramming an existing Eldamo entry rather than a new neologism.
* **`primary`**: Resultant neologism(s) only — **at most 1–2 per diagram** (e.g., one Neo-Quenya and one Neo-Sindarin cognate).
* **`muted`**: Conceptual kin or alternative historical etymologies (e.g., `✶im-dō`).

### Edge Classes (Never Rely on Colour Alone)
* **Solid line** *(default + `cat-cobalt` / `cat-emerald`)*: **Diachronic descent** across historical stages. Label concise sound laws where illuminating (e.g., `ai > ae`, `apocope`, `*-lā`).
* **Double line (`invoke`)**: **Synchronic morphological formation** (compounding, elision, mutation, affixation). Label concise morphophonemic rules (e.g., `elides -a`, `lenition`, `affix`).
* **Dashed line (`async`, `constraint=false`)**: **Attested structural model / cross-branch analogy** (e.g., attested S. `Saelind` justifying ᴺQ. `*sailind-`).
* **Dotted muted line (`weak muted`)**: Secondary conceptual kin or competing manuscript etymology.

---

## 3. Five-Step Workflow

1. **Resolve Seed IDs:** Run `enquire_lexicon` for every constituent root, stem, affix, and attested parallel.
2. **Generate Verified Backbone:** Call `get_etymology_graph` with `ids: [...]`, `direction: "ancestors"` (or `"both"`), and `format: "both"` to obtain the verified Primitive → Quenya/Sindarin diachronic DOT skeleton.
3. **Layer Synchronic Morphology (for Compounds & Neologisms):**
   * Merge the skeleton's nodes and diachronic edges into a clean `.dot` file with `newrank = true`.
   * Align matching chronological tiers with `{rank=same; ...}`.
   * Add intermediate stems (`badge`), resultant neologisms (`primary`), `invoke` composition edges, and any `async` attested-model links from `get_root_anchors`.
   * Attach a frameless `cluster_key` (`class = "legend"`) anchored symmetrically beneath the bottom outcomes (`q_neo -> k1 [style=invis]; s_neo -> k6 [style=invis];`).
4. **Render Light & Dark Outputs:**
   ```sh
   skills/etymology-diagram/scripts/render.sh --layout dot <name>-lineage.dot
   ```
   Pass `--format svg`, `--format png`, or `--theme light|dark` as needed.
5. **Visually Inspect Both Themes:** Open both `<name>-lineage-light.webp` and `<name>-lineage-dark.webp` before presenting the diagram. Verify zero edge/label collisions, clean Unicode diacritics (`✶`, `√`, `ē`, `ō`, `ë`), readable cluster titles, and centered legend alignment.

---

## 4. Minimal Reusable Template

```dot
digraph example_lineage {
  label = "Concept · etymological lineage & word formation";
  ranksep = 0.65;
  nodesep = 0.45;
  newrank = true;

  subgraph cluster_primitive {
    label = "Primitive Elvish · roots & stems";
    r_a   [label="ᴹ√ROOT1\ngloss", class="terminal"];
    r_b   [label="√ROOT2\ngloss",  class="terminal"];
    p_suf [label="✶-suf\nabstract suffix"];
  }

  subgraph cluster_quenya {
    label = "Quenya lineage";
    labelloc = b;
    class = "cat-cobalt";

    q_a    [label="wordA\ngloss"];
    q_b    [label="wordB\ngloss"];
    q_suf  [label="-suf\nabstract state"];
    q_stem [label="*stem- · gloss", class="badge"];
    q_neo  [label="*neologism\nconcept · Neo-Quenya", class="primary"];
  }

  // Diachronic descent
  r_a   -> q_a   [class="cat-cobalt"];
  r_b   -> q_b   [class="cat-cobalt"];
  p_suf -> q_suf [class="cat-cobalt"];

  // Synchronic word formation
  q_a    -> q_stem [class="invoke cat-cobalt"];
  q_b    -> q_stem [class="invoke cat-cobalt"];
  q_stem -> q_neo  [class="invoke cat-cobalt"];
  q_suf  -> q_neo  [label=" affix", class="invoke cat-cobalt"];

  subgraph cluster_key {
    label = "Notation key";
    class = "legend";
    node [label="", width=0.22, height=0.18];
    k1 -> k2 [label="diachronic descent"];
    k2 -> k3 [style=invis];
    k3 -> k4 [label="morphological formation", class="invoke"];
    {rank=same; k1; k2; k3; k4;}
  }

  q_neo -> k1 [style=invis];
}
```

---

## 5. Composing with Other Eldamo Skills

* **With `neologism-builder`:** After scoring a Practical or Poetic neologism, invoke this skill to chart the winning coinage alongside its Quenya/Sindarin cognate and attested root anchors.
* **With `tolkien-name-generator`:** Chart multi-element proper names (e.g., *Elendil*, *Galadriel*, or a newly coined character/place name) showing consonant mutations (`lenition`, `nasal sandhi`) on `invoke` edges.
* **With `tolkien-translation`:** Visualize the etymological pedigree of key poetic or philosophical vocabulary in a translated passage.
