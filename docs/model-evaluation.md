# Model Evaluation: Comparing LLM Backends for translate/neologism

This is a **living document**, not a pass/fail test plan — see
[test-plan.md §3](test-plan.md#3-local-llm-backend-testing-gemma-4-via-llamacpp--mlx_lmserver)
for functional/regression verification of the local backend plumbing. This
doc tracks *response quality vs. cost/latency* across:

- **Backends:** Vertex AI Gemini (hosted), llama.cpp (local GGUF), mlx_lm.server (local MLX)
- **Model variants:** stock Gemma 4 (E2B/E4B/12B) vs. this project's fine-tuned `eldamo-gemma` checkpoints, across quantization levels (`q4_0`, `q4_k_m`, etc.)

The goal, per `eldamo-server-hk1` (Gemma 4 epic): decide whether a hosted
Gemma 4 deployment (`eldamo-server-3k0`, Phase 5, currently backlog) is
worth the infrastructure cost, by comparing it against what local inference
already provides.

---

## Why a separate doc from test-plan.md

| | test-plan.md | this doc |
| :--- | :--- | :--- |
| Question answered | "Does it work?" | "Which is *better*, and by how much?" |
| Output | PASS / FAIL | Quality notes, tokens, latency, $ cost |
| Cadence | Run on every relevant change | Run periodically / when comparing new variants |
| Blocking? | Yes — CI gate | No — informational, drives decisions |

## Reading usage from server logs (Phase 2 — live)

`eldamo-server-9zq` (Phase 2) is complete. Every translate/neologism call
now emits a structured `[Usage]` log line on the server's stderr — readable
from Cloud Run logs, `go run .` stdout, or any log drain:

```
[Usage] skill=translate user="bypass-user" status=ok backend=llama.cpp model=eldamo-gemma prompt_tokens=1225 completion_tokens=26 total_tokens=1251 latency=1.131s cost_usd=0.000000
```

Fields:

| Field | Description |
| :--- | :--- |
| `skill` | `translate` or `neologism` |
| `user` | JWT `sub` claim (or `bypass-user` in AUTH_BYPASS mode) |
| `status` | `ok` or `error` |
| `backend` | Matches `LOCAL_LLM_RUNTIME` (e.g. `llama.cpp`, `mlx`) or `vertex-gemini` |
| `model` | Model identifier passed to the backend |
| `prompt_tokens` / `completion_tokens` / `total_tokens` | From the backend's `usage` response field |
| `latency` | Wall-clock stream duration |
| `cost_usd` | Estimated USD from `skills.EstimateCostUSD` — `0` for local backends; computed from a $/1M-token table in `internal/skills/usage.go:knownPricing` (billing `completion_tokens + thought_tokens` at the output rate) |
| `thought_tokens` | Reasoning tokens reported by `ThoughtsTokenCount` on thinking-capable models |
| `err=` | Present on `status=error` only — the backend error message |

## Running Automated Evaluations (`cmd/eldamo-evaluate`)

Use the standalone `cmd/eldamo-evaluate` CLI (epic `eldamo-server-u9b`) to run
the canonical fixed prompt set (`cmd/eldamo-evaluate/prompts.json`) and emit
Markdown summary and detail tables ready to paste into this document:

```bash
# 1. Self-contained local Vertex AI matrix shoot-out (spawns ephemeral AUTH_BYPASS servers):
set -a; source .env; set +a
make eval-models EVAL_MATRIX="gemini-3.5-flash-lite,gemini-4-hydrogen:MINIMAL,gemini-helium:AUTO"

# Or invoke directly with JSON transcript export for qualitative phonology review:
go run ./cmd/eldamo-evaluate \
  --matrix "gemini-helium:AUTO,gemini-helium:LOW" \
  --out /tmp/eval.json

# 2. Evaluate a running local server (llama.cpp / mlx_lm.server) or live Cloud Run:
go run ./cmd/eldamo-evaluate \
  --url http://127.0.0.1:8099 \
  --label tuned-mlx \
  --server-log /tmp/eldamo-server.log

# 3. Spot-check live Cloud Run with a minted JWT:
export MITHLOND_ACCESS_TOKEN=$(go run ./cmd/eldamo-admin token test-uid --raw)
go run ./cmd/eldamo-evaluate \
  --url https://candir.mithlond.com \
  --token-env MITHLOND_ACCESS_TOKEN \
  --label live-helium
```

Matrix entries accept `model[:thinking_level]`, where `:AUTO` (or omitting the
level) exercises the server's built-in per-skill `ThinkingConfig` defaults
(`MINIMAL` for `translate`, `LOW` for `neologism` on Helium/Hydrogen models),
while `:MINIMAL`, `:LOW`, `:MEDIUM`, `:HIGH`, or `:NONE` overrides
`GEMINI_THINKING_LEVEL` for that cell.

---

## Fixed prompt set

Use the same prompts across every backend/model comparison run so results
are apples-to-apples. Extend this list as needed, but keep it stable once a
comparison series has started.

**Translate:**
1. `translate to quenya: a star shines`
2. `translate to sindarin: the grey havens`
3. `translate farewell my friend to quenya`

**Neologism:**
1. `neologism starlight quenya`
2. `coin a word for artificial intelligence sindarin`
3. `invent: blockchain in quenya`

---

## Model / backend inventory

Fill in with what's actually available on the test machine. Example
(replace with your own paths/hardware):

| Label | Backend | Runtime | Format | Path | Notes |
| :--- | :--- | :--- | :--- | :--- | :--- |
| `gemini-flash-lite` | Vertex AI | cloud | — | `GEMINI_TRANSLATE_MODEL=gemini-3.1-flash-lite` | Legacy baseline (deprecating 3.x) |
| `gemini-3.5-flash-lite` | Vertex AI | cloud | — | `GEMINI_TRANSLATE_MODEL=gemini-3.5-flash-lite` | Fast 3.5 Lite ($0.54 in / $4.50 out per 1M) |
| `gemini-4-hydrogen` | Vertex AI | cloud | — | `GEMINI_TRANSLATE_MODEL=gemini-4-hydrogen` | Gemini 4 fast tier ($1.50 in / $7.50 out per 1M; requires `ThinkingConfig`) |
| `gemini-helium` | Vertex AI | cloud | — | `GEMINI_TRANSLATE_MODEL=gemini-helium` | Preferred fast Gemini 4 tier ($1.50 in / $7.50 out per 1M; requires `ThinkingConfig`) |
| `stock-e2b-gguf` | llama.cpp | local | GGUF | `~/projects/gemma/gemma-4-E2B-it-Q4_K_M.gguf` | Stock Gemma 4, smallest |
| `stock-e4b-gguf` | llama.cpp | local | GGUF | `~/projects/gemma/gemma-4-E4B-it-Q4_K_M.gguf` | Stock Gemma 4 |
| `tuned-gguf-q4km` | llama.cpp | local | GGUF | `~/projects/eldamo-tune/models/eldamo-gemma-q4_k_m.gguf` | Fine-tuned, most compressed |
| `tuned-gguf-12b` | llama.cpp | local | GGUF | `~/projects/eldamo-tune/models/eldamo-gemma-12b-q4_0.gguf` | Fine-tuned, largest |
| `stock-e4b-mlx` | mlx_lm.server | local | MLX | `~/projects/gemma/mlx-gemma-4-e4b` | Stock Gemma 4, Apple Silicon |
| `tuned-mlx` | mlx_lm.server | local | MLX | `~/projects/eldamo-tune/models/mlx` | Fine-tuned, Apple Silicon |

---

## Results log

One row per (prompt, model) run. `enable_thinking` only applies to
mlx_lm.server; note it explicitly since it drastically affects latency (see
[local-llm-servers.md Gotcha 2](local-llm-servers.md#gotcha-2-reasoning-mode-can-silently-eat-your-entire-token-budget)).

| Date | Prompt | Model label | `enable_thinking` | Prompt tokens | Completion tokens | Latency | $ cost | Quality notes |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| | | | | | | | | |

**Quality notes should cover, at minimum:**
- Did it follow the skill's required output format (e.g. `PracticalDelim`/`PoeticDelim` section headers for neologism)?
- Linguistic correctness (as far as assessable) — did it use/acknowledge the lexicon context provided in the prompt?
- Any hallucination, refusal, or off-task chatter?

---

## 2026-12-28 Hosted Gemini Shoot-Out (`eldamo-server-0zg`)

Evaluated on Vertex AI (`location=global`, `google.golang.org/genai v1.85.0`) against the fixed prompt set (`t1`, `t2`, `t3`, `n1`, `n2`; note `n3` `"invent: blockchain in quenya"` routed to `name-generate` due to keyword-prefix routing — tracked separately).

### Part 1 — Default Unconstrained Thinking (Current `a2a.go` Behavior, 5 prompts)

| Model | Avg Latency | Translate Range | Neologism Range | Avg Output Tokens | Avg Thinking Tokens | 5-Call Est. Cost |
| :--- | ---: | ---: | ---: | ---: | ---: | ---: |
| `gemini-3.1-flash-lite` *(prod baseline)* | 2,740 ms | 1.6–2.8 s | 3.5–3.9 s | 574 | 0 | $0.00215 |
| `gemini-3.5-flash-lite` | 3,626 ms | 1.8–2.2 s | 4.5–7.5 s | 775 | 0 | $0.02285 |
| `gemini-4-hydrogen` *(unspecified thinking)* | **55,080 ms** | 8.6–13.1 s | **82.2–162.3 s** | 1,198 | **6,904** *(up to 22,499)* | **$0.31883** |
| `gemini-helium` *(unspecified thinking)* | **52,338 ms** | 10.7–15.3 s | **83.4–139.7 s** | 1,673 | **7,523** *(up to 20,767)* | **$0.35987** |

> **Key Finding 1:** Deploying `gemini-4-hydrogen` or `gemini-helium` **without** setting `genai.ThinkingConfig` is unacceptable for interactive A2A — unconstrained reasoning burns 8K–22K thought tokens on `neologism`, pushing single calls to 82–162 s and ~$0.19/call.

### Part 2 — Controlled `ThinkingLevel` (`MINIMAL` vs `LOW`, 4 prompts: `t1`, `t2`, `n1`, `n2`)

| Configuration | Avg Latency | Translate (`t1`/`t2`) | Neologism (`n1`/`n2`) | Avg Output | Avg Thinking | 4-Call Est. Cost | 2-Path Delimiters | Quality Notes |
| :--- | ---: | ---: | ---: | ---: | ---: | ---: | :---: | :--- |
| `gemini-3.1-flash-lite` *(default)* | 2,470 ms | 1.3 s / 1.7 s | 3.3 s / 3.6 s | 554 | 0 | $0.00173 | 2/2 | Solid baseline; deprecating 3.x family |
| `gemini-3.5-flash-lite` *(default)* | **2,765 ms** | **0.9 s / 2.0 s** | **3.5 s / 4.6 s** | 581 | 0 | **$0.01502** | 2/2 | Fastest & cheapest modern option; minor LaTeX leak (`$\rightarrow$`) and unsmoothed `Curuind` hiatus |
| `gemini-4-hydrogen` (`MINIMAL`) | 4,921 ms | 1.8 s / 3.2 s | 6.1 s / 8.6 s | 542 | 0 | $0.02896 | 2/2 | Strong Sindarin mutations (`i Lynd Vith`), clean roots, zero thinking overhead |
| `gemini-4-hydrogen` (`LOW`) | 9,098 ms | 4.0 s / 3.5 s | 11.6 s / 17.3 s | 627 | 793 | $0.05529 | 2/2 | Good grammar breakdown, slower than `helium (LOW)` |
| `gemini-helium` (`MINIMAL`) | 5,659 ms | 1.9 s / 2.5 s | 6.7 s / 11.6 s | 890 | 0 | $0.03940 | 2/2 | Richer Tolkien grounding (`él`/`elen` poetic distinction, warns on `gûl` sorcery connotations); slightly verbose |
| **`gemini-helium` (`LOW`)** | 7,415 ms | 2.1 s / 3.2 s | 10.6 s / 13.8 s | 706 | 579 | $0.05125 | 2/2 | **Best linguistic quality:** tighter output than `MINIMAL`, authentic Sindarin glide phonology (`curu + ind → Curwind`), exact diachronic chains (`√EL → *ēlē → él`), Tier 1 classification, zero formatting glitches |

### Engineering Takeaways & Decision Record (2026-12-28)
- **Decision:** Cut over production A2A LLM skills (`translate`, `neologism`) from deprecating `gemini-3.1-flash-lite` to **`gemini-helium`** (`GEMINI_LOCATION=global`) with per-skill `ThinkingConfig` defaults (**`MINIMAL`** for `translate` ~2 s, **`LOW`** for `neologism` ~11–13 s), overridable via `GEMINI_THINKING_LEVEL`.
- **Billing & telemetry parity:** Wired `resp.UsageMetadata.ThoughtsTokenCount` into `skills.Usage.ThoughtTokens` so `EstimateCostUSD` bills response + reasoning tokens at the output rate and `a2a_skill_completed` logs `thought_tokens` for future regression monitoring.
- **Pricing table:** Added `gemini-3.5-flash-lite`, `gemini-4-hydrogen`, and `gemini-helium` to `internal/skills/usage.go:knownPricing` and fixed stale `GEMINI_MODEL=gemini-2.5-flash` in `.env.example`.
- **Repeatable re-evaluation:** Re-run `make eval-models` (`cmd/eldamo-evaluate`, `eldamo-server-u9b`) whenever a new Gemini or Gemma release ships, compare latency, `thought_tokens`, 2-path artifact compliance, and Sindarin/Quenya phonology against the `2026-12-28` baseline above, and append a dated section here.

---

## Known findings so far

_(Update as comparisons accumulate. Seed entries from Phase 3 validation
testing — timing was incidental to plumbing verification, not a rigorous
benchmark, so treat as directional only.)_

- **`enable_thinking` matters enormously for mlx_lm.server latency.** With
  reasoning left on, a `tuned-mlx` translate call against the full
  `SKILL.md` system instruction took multiple minutes and sometimes
  exhausted the token budget before producing any answer (empty response).
  With `--chat-template-args '{"enable_thinking": false}'`, the same request
  completed in seconds. **Recommendation: always disable thinking mode for
  these skills** unless specifically evaluating reasoning-trace quality.
- **llama.cpp GGUF inference was fast and reliable** for the tuned
  `q4_k_m` checkpoint even with reasoning-style output present in some
  responses — no token-budget exhaustion observed in initial smoke testing
  (default 512-token llama-server budget was not hit, unlike mlx_lm.server's
  same default).

---

## Next steps

- [x] Phase 2 (`eldamo-server-9zq`) done — `a2a_skill_completed` structured usage records emitted per call with backend/model/tokens/thought_tokens/latency/cost.
- [x] Automated evaluation harness (`eldamo-server-u9b`) done — `cmd/eldamo-evaluate` + `make eval-models`.
- [ ] Populate the local Gemma 4 model inventory and run `eldamo-evaluate --url` against local MLX/llama.cpp checkpoints.
- [ ] Once enough local data exists, revisit `eldamo-server-3k0` (Phase 5, hosted Gemma) — is hosting worth it vs. local MLX/llama.cpp for this workload?
