---
name: semantic-field-mapper
description: Pre-coining semantic gap & synonym explorer for Tolkien's Elvish languages when a direct English headword returns zero hits (e.g., shipwreck, farm, agriculture, livestock). Maps adjacent semantic clusters, surveys existing VLDS/NQNT Neo-Elvish prior art, and determines whether to adopt attested/community vocabulary or proceed to neologism-builder.
---

# 🗺️ Pre-Coining Semantic Field Mapper (`semantic-field-mapper`)

Run this skill **before coining a new word** whenever a direct English gloss lookup returns `0` matches or ambiguous results (e.g., `"shipwreck"`, `"farm"`, `"agriculture"`, `"livestock"`, `"library catalog"`, `"observatory"`). Its purpose is to map the surrounding conceptual neighborhood in Eldamo and check whether an attested Tolkien word or established community neologism (VLDS / NQNT) already covers the need.

---

## 1. Four-Pass Discovery Workflow

### Pass 1: Conceptual & Metaphorical Search (`semantic_search_lexicon`)
* Call `semantic_search_lexicon(query="<concept or poetic description>", language="q,nq")` and `language="s,ns"` (hybrid RRF + era-tier ranking is enabled by default).
* Decompose modern compound concepts into 3–5 adjacent semantic facets and search each:
  * *Example ("farm / agriculture"):* `"sown field"`, `"plough and harvest"`, `"fence enclosure"`, `"homestead"`, `"farmer / tiller"`, `"pasture and herd"`.
  * *Example ("shipwreck"):* `"broken ship"`, `"sinking vessel"`, `"storm-shattered hull"`, `"shoal / reef"`, `"castaway"`.

### Pass 2: Explicit Neo-Elvish Prior-Art Survey (`include_neo=true`)
* Remember: `enquire_lexicon(query, language="q")` and `language="s"` filter **strictly** to Tolkien's late-period corpus and hide Neo-Elvish (`nq`, `ns`) entries.
* Always run `enquire_lexicon(query, language="q", include_neo=true)` and `language="s", include_neo=true` (or omit `language`) across the top synonyms to catch established community coinages (e.g., `NQ. cemendur` "farmer", `NS. redhor` "farmer", `NQ. ciryasta`, `S. sant` "field, garden", `Q. resta` "sown field", `S. pêl` "fenced field").
* Check the `vetted`, `mark`, and `neo_version` fields via `batch_get_word_details(ids=[...], fields=["word","language","speech","gloss","ngloss","mark","vetted","neo_version","elements","notes_cleaned"])` to distinguish **Tolkien-attested** vs **VLDS/NQNT-vetted Neo-Elvish** vs **unvetted/deprecated** proposals.

### Pass 3: Eldamo Taxonomy & Cross-Branch Triangulation
* Note the `category` codes (`PW_*`, `AN_*`, `PL_*`, `SO_*`, `AR_*`, etc.) returned by top hits and query `enquire_lexicon(query="", category="<code>", language="q,nq")` (or `s,ns`) to inspect the entire semantic shelf in Eldamo.
* For promising roots or stems that exist in only one branch (e.g., `Q. resta` or `Q. cirya¹`), call `get_cognates(id, language="q,nq,s,ns,t,ad")` to find attested or reconstructible sister-language reflexes (`S. rîdh`, `S. cair`).

### Pass 4: Collision & Gap Verdict
* Before recommending a fresh coinage, verify whether any candidate gloss or headword already collides via `check_phonotactics(word, language)`.
* Issue a clear verdict:
  1. **Adopt Attested:** An attested Tolkien word already covers the target meaning cleanly (cite ID & gloss).
  2. **Adopt Existing Neo-Elvish (VLDS/NQNT):** A vetted community neologism already exists — prefer adopting it over duplicating the lexicon unless its phonetic/era pedigree is flawed.
  3. **Confirmed Gap → Hand off to `neologism-builder`:** List the top 3–5 verified Tier-1/Tier-2 building-block roots and elements (with page IDs) to seed the Practical & Poetic Paths.

---

## 2. Standard Output Format

### A. Adjacent Semantic Clusters
Group discovered vocabulary by facet (e.g., *Field / Enclosure*, *Cultivation / Tilling*, *Homestead / Dwelling*, *Agent / Farmer*):

| Cluster | Attested Tolkien Forms (ID, Lang, Gloss) | Existing Neo-Elvish Prior Art (VLDS / NQNT) | Shared Root(s) |
| :--- | :--- | :--- | :--- |
| **Sown / Fenced Field** | `[3409017825]` Q. `resta` ("sown field"), `[2458071225]` S. `pêl` ("fenced field") | — | `√RED`, `√PEL` |
| **Farmer / Tiller** | `[1006418195]` Q. `Cemendur` (masc. name) | `[162356279]` NQ. `cemendur` ("farmer") | `√KEM`, `√NDUR` |

### B. Gap Verdict & Recommended Next Step
* **Verdict:** *Adopt Attested* / *Adopt Existing Neo-Elvish* / *Proceed to `neologism-builder`*
* **Seed Elements for Coining (if gap confirmed):** Bullet list of verified Eldamo page IDs, era tiers, and cognate pairs ready for `neologism-builder` or `neologism-review`.
