---
name: sound-law-trace
description: Step-by-step diachronic derivation tracer for Tolkien's Elvish languages (Primitive Elvish → Ancient Quenya / Old Sindarin → Quenya / Sindarin) that cites Eldamo phonetic-rule IDs and explicitly surfaces competing historical strata and manuscript chronologies (OP1, OP2, Ety, PE17, PE19, VT42).
---

# 🔬 Diachronic Sound-Law Tracer (`sound-law-trace`)

Use this skill when a user asks *how* an Elvish word or neologism evolved from its Primitive Elvish root, *why* a consonant cluster or vowel shifted, or *which* historical stratum applies when Tolkien revised a sound law across decades.

---

## 1. Grounding Protocol (Never Hallucinate a Rule)

Always anchor every sound-change step to verified Eldamo entries using Candir's tools:

1. **Locate the word and its root lineage:**
   * Call `enquire_lexicon(query, language)` to resolve the target word and root IDs.
   * Call `get_derivations(id, direction="ancestors")` and `get_word_details(id)` (or `batch_get_word_details(ids=[...], fields=["word","language","gloss","from","rule","notes_cleaned","refs"])`) to gather verbatim manuscript notes and precursors (`p.`, `mp.`, `aq.`, `os.`, `on.`).
2. **Pull cross-branch cognates for triangulation:**
   * Call `get_cognates(id, language="q,s,t,ad")` to verify whether a sound law behaved identically or diverged across Quenya, Sindarin, Telerin, and Adûnaic (e.g., `√KIR` → `p. kiryā` → `Q. cirya¹` vs `S. cair`).
3. **Query the exact Eldamo phonetic-rule entries:**
   * Call `search_phonetic_rules(from="...", to="...", language="q,aq")` or `language="s,os"` to fetch verified `phonetic-rule` page IDs.
   * Remember: `from` / `to` expand Eldamo `{...}` phoneme classes cleanly (e.g., `from="zr"` matches `{zð}r`) AND surface multi-stage rules noted in rule summaries (e.g., `from="sr"` surfaces both `[sr] became [ss]` and `[z] and [ð] assimilated to following [r], [l]`). Use `query` for broader prose-note sweeps.
   * Fetch full manuscript citations via `get_word_details(rule_id)` or `batch_get_word_details` on the matched rule IDs.
4. **Sanity-check the final reflex:**
   * Call `check_phonotactics(word, language, elements=[...])` (and optionally `get_morphological_paradigm(id=...)`) to confirm the modern reflex obeys Classical Quenya or Sindarin phonotactics and produces the expected Appendix E stress/IPA.

---

## 2. Surfacing Competing Historical Strata

Tolkien revised Elvish historical phonology repeatedly between the 1910s and 1970s. **Never flatten competing strata into a single pretended consensus.** Explicitly flag and compare strata whenever Eldamo notes diverge:

| Cluster / Law | Competing Strata | Eldamo Anchors & Manuscripts |
| :--- | :--- | :--- |
| **Quenya medial `[sr]`** | **Voiceless assimilation:** `sr > sř > ss` (OP1/OP2) vs **Voiced stage:** `sr > zr > rr` (`[z]` assimilated to `[r]`) | `1606156545` (`[sr] became [ss]`, OP1/OP2: PE19/49, PE19/91) vs `1472480589` (`[z] and [ð] assimilated to following [r], [l]`) |
| **Quenya medial `[sm]` / `[zm]`** | **Ancient Quenya assimilation:** `sm > zm > mm` (e.g. `AQ. lammo`) vs **Ñoldorin / re-formed `[rm]`:** `z > r` (`larmo` analogical/dialectal preservation) | `10156157` (`[z] assimilated to following [m], [n]`, OP1/OP2) vs `3534004155` (`[z] became [r]`) |
| **Quenya `[θ]` (`þ`)** | **Vanyarin / archaic:** retained `[θ]` (`þúlë`) vs **Third Age Exilic Ñoldorin:** merged `[θ] > [s]` (`súlë`, Shibboleth of Fëanor) | `3491983963` (`[θ] became [s]`, PM/331–333) |
| **Sindarin compound lenition** | **Standard soft mutation** after vowels/liquids (`cair + dant → *círdhant`) vs **nasal-blocked restopping** when the second element derives from primitive `mb-/nd-/ŋg-` (`mor + √NDOR → Mordor`, `cair + √NDŪ → *círdúnad`) | `3345651089` (`soft mutation`) & `1590520649` (`{rl}{bdg} → {rl}{vðɣ}`) vs `3123278727` (`voiced spirants restopped after nasals`) |
| **Conception Chronology** | **Tier 1 (Late, 1950s–1970s):** *LotR*, *PE17*, *PE19*, *VT42*, *WJ*, *PM* · **Tier 2 (Middle, 1930s):** *Etymologies* (`Ety/`) · **Tier 3 (Early, 1910s–1920s):** *QL*, *GL*, *BoLT* | Always label each citation's era tier when reconciling an `Ety/` root with a `PE17`/`PE19` update. |

---

## 3. Standard Output Format

Present every derivation trace as a **chronological stage table** followed by a brief **Competing Strata & Citations** note:

| Stage | Era / Lang | Form | Sound Law Applied | Eldamo Rule ID | Manuscript Citation |
| :--- | :--- | :--- | :--- | :--- | :--- |
| 1 | Primitive (`p`) | `*kiryā` (< `√KIR`) | Base stem + noun suffix `-yā` | — | PE17/157 |
| 2 | Old Sindarin (`os`) | `*kairyā` → `*cair` | Final vowel apocope & `i`-epenthesis | `813787869` | PE17/147 |
| 3 | Sindarin (`s`) | `cair` (pl. `cîr`, compound `cír-`) | Polysyllabic `ai > ī` before compound boundary | `71909447` | PE17/147, LotR/1038 |

### Competing Strata & Citations
* Summarize any alternate dialectal or chronological outcomes (e.g., *OP1 vs OP2*, *Vanyarin vs Exilic Ñoldorin*, *Ety vs PE19*).
* If visualizing the derivation, hand off directly to **`etymology-diagram`** via `get_etymology_graph(ids=[...], direction="ancestors", format="dot")`.
