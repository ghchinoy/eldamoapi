# Pure-Go Vector Search Spike & Baseline (`eldamo-server-ib1` / `eldamo-server-81d.3`)

- **Date:** 2026-12-28
- **Dataset:** Eldamo `v0.8.14` (`22,674` top-level canonical entries; **100.00%** matched against `~/projects/eldamo-app/dist/eldamo.db`'s `35,944` `gemini-embedding-2` 768-dim vectors)
- **Host:** `darwin/arm64` (Apple Silicon, 10 CPUs), Go `1.27.5`, `CGO_ENABLED=0`
- **Verdict:** **GO on `768d int8` flat binary sidecar (`ELDV v1`, `eldamo-vectors.bin.gz`) + 10-line 4×-unrolled pure-Go dot-product loop + bounded min-heap** with **conditional tool registration** (`semantic_search_lexicon`). **NO-GO** on `256d MRL` (~50% recall drop), **NO-GO** on `github.com/viterin/vek` (zero ARM64 NEON, 2.56× slower than unrolled Go per `eldamo-app-e6d`), and **NO-GO** on baking `163 MB` `eldamo.db` into Cloud Run container filesystem via `modernc.org/sqlite/vec`.

---

## 1. Empirical Format & Engine Benchmark (`eldamo-server-ib1.2`)

All five pure-Go flat representations were built from the exact `22,674` `v0.8.14` vectors extracted from `eldamo-app/dist/eldamo.db`'s packed `word_vectors_vector_chunks00` BLOBs (`106.6 ms` raw SQLite read), serialized with `gzip.BestCompression`, cold-loaded from gzip, and benchmarked across **16 live Vertex AI `gemini-embedding-2-preview` queries** (3 reps × 16 = 48 timed scans per mode, `k=20`, bounded min-heap):

| Format / Engine (`CGO_ENABLED=0`) | Extra Deps | Raw Size | Gzip Size | Go Heap RAM | Cold Load | 1T p50 / p95 | 8T Par p50 / p95 | Recall@10 | Recall@20 | Top-1 Match |
| :--- | :---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `768d float32` *(ground truth)* | 0 | 69.84 MB | 64.77 MB | 66.60 MB | 405.7 ms | 5.15 / 5.33 ms | 1.05 / 1.49 ms | 100.0% | 100.0% | 100% |
| `768d float16` *(disk f16 → f32 RAM)* | 0 | 35.01 MB | 32.17 MB | 66.60 MB | 211.9 ms | 5.28 / 5.75 ms | 1.07 / 1.41 ms | 99.4% | 99.4% | 100% |
| **`768d int8` *(symmetric scalar quant)*** 🏆 | **0** | **17.69 MB** | **12.72 MB** | **16.87 MB** | **105.4 ms** | **3.46 / 3.59 ms** | **0.74 / 0.86 ms** | **96.9%** | **97.5%** | **94%** |
| `256d MRL float32` *(truncated)* | 0 | 23.40 MB | 21.59 MB | 22.32 MB | 134.1 ms | 1.39 / 1.41 ms | 0.33 / 0.38 ms | 49.4% ❌ | 53.8% ❌ | 44% |
| `256d MRL int8` *(truncated + quant)* | 0 | 6.08 MB | 4.37 MB | 5.80 MB | 36.0 ms | 1.14 / 1.18 ms | 0.29 / 0.32 ms | 50.6% ❌ | 53.4% ❌ | 38% |
| `modernc.org/sqlite/vec` *(ref: `eldamo-app-7yd`)* | SQLite+vec (`+2.4 MB` bin) | 163.3 MB (`eldamo.db`) | 115.0 MB (`zip`) | ~0 MB *(OS page cache)* | 1.9 ms | 40.0 ms *(35.9k rows)* | — | 100.0% | 100.0% | 100% |

### Key Engineering Findings
1. **`768d int8` wins on every Cloud Run axis:** **5.1× smaller compressed** (`12.72 MB` vs `64.77 MB`), **4× less Go heap** (`16.87 MB` vs `66.60 MB`), **105 ms** cold-load, **faster than `float32`** (`0.74 ms` parallel / `3.46 ms` single-thread due to 4× higher CPU cache density), with **97.5% Recall@20** and **96.9% Recall@10** against exact `float32`.
2. **`256d MRL` truncation degrades recall sharply (~50%):** Because `eldamo-app` generated embeddings at `outputDimensionality=768` (already down from native 3072d), slicing to 256 dims loses nearly half of the top-20 neighbors and elevates grammar/phoneme noise (`q.syntax`, `nan.conceptual development`). Do **not** truncate below 768d.
3. **Zero third-party vector library needed:** Sister spike `eldamo-app-e6d` proved `github.com/viterin/vek v0.4.3` has zero ARM64 NEON assembly (2.56× slower than a 10-line 4×-unrolled Go loop on Apple Silicon) and no `int8` kernel anyway. A 10-line 4×-unrolled pure-Go `dotInt8Unrolled()` + bounded min-heap runs in **<1 ms** parallel with zero dependencies and portable performance across `linux/amd64` (Cloud Run) and `darwin/arm64` (local stdio).
4. **Why `eldamo-vectors.bin.gz` beats `modernc.org/sqlite/vec` for Candir (while `modernc.org/sqlite/vec` wins for `eldamo-app`):** `eldamo-app` already ships `163 MB` `eldamo.db` on the user's desktop disk, so `modernc.org/sqlite/vec` (`eldamo-app-1pp`) is a drop-in zero-RAM win there. Candir already holds `eldamo.jsonl.gz` (`4.88 MB`) in memory inside a distroless Cloud Run container; adding a `12.72 MB` gzipped sidecar (`16.87 MB` RAM) keeps the container lean (~30 MB total) vs. baking `163 MB` of redundant SQLite data into the container filesystem.

---

## 2. Live Vertex AI Conceptual Recall & Qualitative Analysis

Tested live against Vertex AI `us-central1` (`16` queries across neologism concepts, poetic descriptions, and direct lexicon lookups):

- **CRITICAL Vertex AI Model ID & Endpoint Finding:**
  - `gemini-embedding-2` returns **HTTP 404** on Vertex AI (`us-central1` and `global`).
  - `gemini-embedding-001` (`:predict`) returns HTTP 200, **but lives in an orthogonal vector space** (`cosine = -0.0810` against `Q. elen` in `eldamo.db`).
  - **`gemini-embedding-2-preview` via `:embedContent`** (`{"content":{"parts":[{"text":"..."}]},"outputDimensionality":768}`) returns **HTTP 200** in the **exact matching vector space** (`cosine = +0.6126` against `Q. elen`), whereas `:predict` returns HTTP 400 `FAILED_PRECONDITION`.
  - **Measured query latency:** **280.4 ms mean** across 16 sequential calls (**116–225 ms** warm; first cold call `1,201 ms`).

### Selected Qualitative Results (Keyword vs. `768d int8` Semantic vs. RRF Hybrid)

| Query | Deterministic `enquire_lexicon` | `768d int8` Semantic Top-3 | Takeaway |
| :--- | :--- | :--- | :--- |
| `"melancholy sunset"` | *(0 hits)* | `at.uso` (*dusk*), `p.ṇdūnē` (*sunset*), `p.yuyuñal` (*twilight*), `nq.luitë` (*melancholic*) | Instant conceptual root discovery where keyword returns nothing |
| `"library catalog"` | *(0 hits)* | `nq.parmasson` (*librarian*), `ns.partham` (*library*), `nq.parmassë` (*literature, library*) | Nails Neo-Elvish prior art without guessing `"book"`/`"parma"` |
| `"silver starlight on water"` | *(0 hits)* | `p.ñgillē` (*silver glint*), `s.silivren penna míriel`, `t.telpe` (*silver*), `q.silmë` (*starlight*) | Poetic synthesis in one call |
| `"fenced borderland fortress"` | *(0 hits)* | `q.yonwa` (*fence, border*), `s.ost` (*fortress*), `mp.OTH`, `n.Garthoren` (*Fenced Fort*) | Surfaces exact semantic cluster |
| `"shipbuilder of the western havens"` | *(0 hits)* | `p.kiryaktō`, `q.ciryatan`, `s.círdan`, `q.Ciryatan`, `s.Círdan` | 5/5 canonical Tolkien matches |
| `"hidden valley of refuge"` | *(0 hits)* | `q.Nurtalë Valinóreva`, `nq.sótë` (*refuge*), `s.im³` (*valley*), `s.Tumladen` | Finds Gondolin's hidden valley + refuge root |
| `"ancient song of farewell"` | *(0 hits)* | `q.Namárië` (*Farewell*), `q.namárië! nai hiruvalyë Valimar`, `q.vanwa` (*gone, departed*) | Exact canonical text hit |
| `"artificial intelligence"` | *(0 hits)* | `mp.ai` (*possibility*), `p.ai` (*supposing*), `s.ai²` ⚠️ | **Gotcha:** short Elvish headword `ai` collides lexically with `"AI"` |
| `"sword"` *(direct lookup)* | `p.MAK`, `q.macil`, `s.megil` | `mq.yelka` (*sword?*), `g.aith²`, `g.ectha` ⚠️ | **Gotcha:** pure cosine lacks era-tier boost; **RRF Hybrid** lifts `s.megil` (#1) and `q.macil` (#3) back to the top! |

### Lessons for Production Scoring
1. **Apply a gentle era-tier tiebreaker / re-rank boost** (or RRF fusion with `enquire_lexicon`) so Late Quenya/Sindarin/Primitive entries (`q`, `s`, `p`, `nq`, `ns`) aren't buried under Early/Gnomish (`g`, `eq`) synonyms on common concepts.
2. **Exclude non-lexical entries (`phonetic-rule`, `phoneme`, `grammar`) by default** unless `speech` is explicitly specified — removes stray grammar/phonetics noise from conceptual queries.

---

## 3. Proposed Binary Sidecar Format (`ELDV v1`, `eldamo-server-ib1.1`)

File: `eldamo-vectors.bin.gz` (gzip `BestCompression`, deterministic `ModTime = 0`).

```
Header (16 bytes fixed + variable JSON metadata):
  [0..3]   Magic:    "ELDV" (4 bytes ASCII)
  [4..5]   Version:  uint16 LE = 1
  [6]      Quant:    uint8 (0 = float32, 1 = float16, 2 = int8 symmetric per-vector)
  [7]      Reserved: uint8 = 0
  [8..9]   Dims:     uint16 LE (768)
  [10..13] Count:    uint32 LE (22,674)
  [14..15] MetaLen:  uint16 LE
  [16..]   MetaJSON: UTF-8 JSON:
           {
             "eldamo_version": "0.8.14",
             "dataset_sha256": "<sha256 of eldamo.jsonl.gz>",
             "embedding_model": "gemini-embedding-2-preview",
             "output_dimensionality": 768
           }

Payload (little-endian, contiguous for cache-friendly loading):
  [Count] uint64   page_ids (sorted ascending)
  [Count] float32  scales   (present when Quant == 2; scale_i = maxAbs_i / 127.0)
  [Count * Dims]   int8     (unit-normalized, symmetrically quantized to [-127, 127])
```

**Startup Fail-Fast Contract:** When `ELDAMO_VECTORS_PATH` is configured, Candir verifies `Magic == "ELDV"`, `Version == 1`, `Meta.EldamoVersion == manifest.EldamoVersion`, and `Meta.EmbeddingModel == configuredEmbedModel` (logged clearly; fails startup or disables semantic tool cleanly on mismatch so orthogonal vector spaces can never silently return garbage).

---

## 4. Shared Incremental Export & Cloud Run Build/Deploy Pipeline (`eldamo-server-ib1.3`)

- **Zero duplicated embedding cost:** `~/projects/eldamo-app`'s `make sync-db` already computes incremental `gemini-embedding-2` vectors and publishes `dist/eldamo.db` to `ghchinoy/eldamo-app` release tag `dataset-latest`.
- **67–107 ms Exporter (`cmd/eldamo-export-vectors` or step inside `eldamo-app`):**
  1. Reads `word_vectors_rowids` + `word_vectors_vector_chunks00` directly as raw BLOBs (no `vec0` cursor needed).
  2. Intersects on Candir's `22,674` top-level `page_id`s from `data/eldamo.jsonl.gz` (trimming 37% of nested precursor rows automatically).
  3. L2-normalizes, quantizes to `768d int8`, writes `eldamo-vectors.bin.gz` (`12.72 MB`) + `eldamo-vectors.bin.gz.sha256`, and uploads to GCS (`gs://<bucket>/eldamo-vectors-v0.8.14.bin.gz`) or GitHub Release `dataset-latest`.
- **Zero Git bloat & Pure-Go `CGO_ENABLED=0` preserved:**
  - `eldamo-vectors.bin.gz` is **never committed to Git**.
  - Local `go build .` and GoReleaser 6-platform binaries stay 100% unchanged and self-hide semantic search when `ELDAMO_VECTORS_PATH` is unset.
  - Cloud Run `Dockerfile` adds an optional `ARG VECTORS_URL` + `ARG VECTORS_SHA256` stage (or `scripts/deploy.sh` downloads into a `.dockerignore`-unignored build cache) baking `/data/eldamo-vectors.bin.gz` (`+12.7 MB` image layer, `+16.9 MB` RAM — fits comfortably inside default 512 MiB Cloud Run with **no tier bump**).

---

## 5. Conditional MCP Tool Contract, RRF Hybrid & Cost Budget (`eldamo-server-ib1.5`)

### Recommended API Shape: Dedicated `semantic_search_lexicon` Tool (Conditionally Registered)
Prefer a **dedicated `semantic_search_lexicon` tool** over overloading `enquire_lexicon` with a `mode` parameter:
1. **Clean conditional self-hiding:** Mirrors `render_elvish_audio` (`ELVISH_TTS_URL`) and A2A `translate`/`neologism` (`GEMINI_TRANSLATE_MODEL`). Offline/GoReleaser servers simply omit `semantic_search_lexicon` from `tools/list` without mutating `enquire_lexicon`'s schema.
2. **Clear LLM tool selection:** Keeps `enquire_lexicon` strictly deterministic (<1 ms, $0, exact diacritic/regex/pagination) while `semantic_search_lexicon` clearly advertises *conceptual & poetic meaning discovery* (`"melancholy sunset"`, `"shipbuilder of the western havens"`).
3. **Parameters:** `query` (required), `language` (supports `q,nq` & aliases), `include_neo` (bool), `speech` (optional; defaults to excluding `phonetic-rule`/`phoneme`/`grammar` unless requested), `hybrid` (bool, default `true` — fuses keyword + semantic via RRF `k=60` with gentle era-tier tiebreaker), `limit` (default `10`, max `30`).
4. **Output:** Reuses `LexiconEntrySummary` (plus optional `similarity` float32 score) with MCP `2026-07-28` concise text summary (`<= 1 KiB`) + full `structuredContent`.

### Runtime Latency, Caching & Cost Budget
- **Query Embedding Call:** Vertex AI `gemini-embedding-2-preview:embedContent` (`us-central1`, reusing `eldamo-mcp-runner` SA's existing `roles/aiplatform.user`), `5s` per-call timeout.
- **Bounded In-Memory LRU Query Cache:** Cache last `512` normalized query strings → `768d` unit vectors (`~1.5 MB` RAM) so repeated agent retries/refinements execute in **`<1 ms`** and `$0`.
- **Telemetry:** Emit structured `slog` fields `embedding_ms`, `scan_ms`, `cache_hit`, `hybrid`, `result_count` on `semantic_search_lexicon` calls.
- **Cost:** `gemini-embedding-2` pricing (~$0.15 / 1M input tokens; avg query ~5 tokens) ≈ **$0.00075 per 1,000 uncached queries** (~$0.00000075/query — effectively free at Candir's traffic levels).

---

## 6. Readiness for Phase 4b (`eldamo-server-81d.5`)

All spike questions (`ib1.1`, `ib1.2`, `ib1.3`, `ib1.5`) are answered with empirical measurements. When ready to implement **`eldamo-server-81d.5`**, the concrete build order is:
1. Add `index/vectors.go` (`ELDV v1` reader/writer, `768d int8` 4×-unrolled dot product + min-heap, manifest validation, RRF hybrid helper) + unit tests.
2. Add `cmd/eldamo-export-vectors` (reads `eldamo.db` chunks + `data/eldamo.jsonl.gz` → emits `eldamo-vectors.bin.gz` + SHA-256).
3. Wire conditional `semantic_search_lexicon` tool + Vertex AI `:embedContent` client + 512-entry LRU cache in `main.go`.
4. Upload `eldamo-vectors-v0.8.14.bin.gz` to GCS (or GitHub Release) and wire optional fetch + SHA-256 check in `Dockerfile` / `scripts/deploy.sh`.
