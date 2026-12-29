---
name: neologism-review
description: Use when auditing, critiquing, or comparing community-submitted Elvish neologisms (e.g., Discord/VLDS proposals) alongside fresh coinages. Reverse-engineers elements, checks collisions, validates mutations/suffix-classes/era-tiers, expands missing word-family counterparts, and scores all candidates side-by-side on the 100-point rubric.
---

# Neologism Review & Community Critique

Use this workflow when reviewing one or more proposed Neo-Quenya or Neo-Sindarin coinages (such as Discord / Vinyë Lambengolmor submissions) and comparing them fairly against freshly coined Practical & Poetic alternatives.

---

## 1. Reverse-Engineer & Verify Every Submission

For each submitted candidate:

1. **Headword Collision & Prior-Art Check:**
   - Call `enquire_lexicon` with `include_neo: true` (or `language: "q,nq"` / `"s,ns"`, or omit `language` for cross-era checks) to verify whether the exact or diacritic-folded word already exists in Eldamo (including VLDS / NQNT neologisms!).
   - If the concept has no direct English headword hit, call `semantic_search_lexicon` (if available) to survey adjacent semantic fields and existing Neo-Elvish prior art before judging novelty.
2. **Deconstruct Elements & Fetch Verbatim Notes:**
   - Identify each proposed root, stem, prefix, or suffix and retrieve its full notes via `get_word_details(id)`.
   - Verify ancestral lineage and attested proper-name models via `get_derivations(id, direction="ancestors")` and `get_root_anchors(root_id)`.
3. **Verify Phonological Sound Laws in Notes:**
   - When a submission triggers a subtle cluster change (e.g. `sr > ss` vs `zr > rr`, `nm > nw`, `sm/zm > mm` vs Ñ. `rm`, Sindarin nasal-blocked mutations), verify the exact rule using `enquire_lexicon(query=..., search_in="notes", regex=true)`.

---

## 2. Structural & Historical Audit Checklist

Audit every submission against these five common failure modes:

### A. Phonotactics & Hard-Gate Violations
* Run **`check_phonotactics(word, language, elements=[...])`** on every submission first to catch exact/diacritic-folded lexicon collisions, rule violations, and mutation/shortening warnings with Eldamo rule citations.
* **Quenya:** Word-final consonant must obey *TaN-RuSeL* (`t, n, r, s, l`); flag illegal medial clusters (`*rmb`, `*ryr`); check vowel shortening in final compound elements (`már` → `-mar`).
* **Sindarin:** Verify soft mutation (lenition) at compound boundaries (`p/t/c → b/d/g`, `b/d/g → v/dh/Ø`, `m/s → v/h`, e.g., `cirdant` → `*círdhant`), noting attested nasal-blocked exceptions (e.g., *Mordor* < `mor-ndor`, `*círdúnad`). Check pre-tonic/cluster & polysyllabic vowel shortening (`cair` → `cír-`, `pêl` → `pel-`, `rîdh` → `-ridh`, `î` → `í`).

### B. Suffix-Class & Paradigm Fit
* **Sindarin verb gerunds:** Primary consonant-stem verbs take **`-ed¹`** (e.g. `rag-` → `*raged`, `cirragad` → **`*círraged`**), while derived `-a-` verbs take **`-ad`** (`ortha-` → `orthad`). Flag cross-class mismatches!
* **Semantic precision of suffixes:** Distinguish augmentative/place suffixes (e.g. Quenya `-on²`) from collective/abstract suffixes (e.g. `-sta¹`, `-ië`, `-lë`) and agentive suffixes (`-tar`, `-tur`, `-no`, `-or`, `-ron`).

### C. Era-Tier Blending
* Classify every constituent element by historical tier:
  * **Tier 1:** Late Conception (1950s–1970s, *LotR*, *PE17*, *PE19*, *VT42*, *WJ*).
  * **Tier 2:** Middle Conception (1930s *The Etymologies*, `mq`/`n`/`mp`).
  * **Tier 3:** Early Conception (1910s–1920s, `eq`/`g`/`ep`) — flag with `⚠️` if blended uncritically with Tier 1 roots when a Tier 1/2 alternative exists.

### D. Word-Family Completeness
* When a community submission is only a **verb** (e.g. `cirruxa-`, `luttumba-`) or an **adjective**, do not dismiss it for lacking a noun — proactively derive and score the missing **noun / verb / adjective** counterparts (e.g. `cirruxa-` → `*ciryaruxië`, `luttumba-` → `*luttumbalë`) so the author sees how well the stem scales into a full paradigm.

### E. Pronunciation / "Voice Test"
* When `render_elvish_audio` is available, run candidate finalists through it (passing `language: "quenya"` or `"sindarin"`) to verify stress placement, syllable balance, and acoustic iconicity. Use **`ipa_only: true`** (or `check_phonotactics`) whenever WAV synthesis isn't needed or the remote TTS service is unavailable.

---

## 3. Side-by-Side 100-Point Rubric Table

Score **all community submissions** alongside **1–2 fresh Practical / Poetic picks** (using the exact 100-point rubric from `neologism-builder`: 30 Phonotactics Hard Gate + 25 Era Pedigree + 20 Anchorage + 15 Morphological/Acoustic Resonance + 10 Community Resonance):

| Candidate | Lang / POS | Proposed Elements | Era Tier | Fixes Needed | Phon (30) | Pedigree (25) | Anchor (20) | Morph (15) | Comm (10) | **Total** | Grade |
| :--- | :--- | :--- | :---: | :--- | ---: | ---: | ---: | ---: | ---: | ---: | :---: |
| *submission 1* | `nq` / `n` | `...` | T1 | None / mutation fix | 30 | 25 | 20 | 13 | 9 | **97** | **S** |
| *fresh pick* | `ns` / `n` | `...` | T1 | — | 30 | 25 | 20 | 14 | 8 | **97** | **S** |

Always clearly distinguish:
* **Verdict per submission:** *Accept as-is*, *Accept with minor phonological repair* (state the exact repaired form), or *Reject (hard-gate violation / collision / Tier-3 clash)*.
* **Recommended winner(s):** Top Quenya and Sindarin pick(s) plus their complete noun/verb/adjective word family.

---

## 4. Diagram Handoff

Once the winning candidate(s) and top community contenders are selected, hand off seamlessly to the **`etymology-diagram`** skill:
1. Call `get_etymology_graph(ids=[...], direction="ancestors", max_depth=3, format="dot")` using the verified root/element page IDs to obtain the Mithlond semantic DOT backbone (`class="invoke cat-*"` for compound elements, solid edges for diachronic descent).
2. Layer the reviewed/winning neologism (`class="primary"`) and attested proper-name anchors from `get_root_anchors` (`class="async"`) on top of the verified backbone.
