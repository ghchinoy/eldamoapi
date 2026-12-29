# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/)
and [Common Changelog](https://common-changelog.org/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.4.0] - 2026-12-28

_Major lexicon, phonology, semantic search, and authoring ergonomics milestone (12 MCP tools, 7 embedded SEP-2640 skills, pure-Go quantized vector search, and Gemini Helium A2A cutover)._

### Added
- **Pure-Go Semantic Search (`semantic_search_lexicon`):** Added a zero-dependency, `CGO_ENABLED=0` quantized `768d int8` vector index (`ELDV v1`, 12.72 MB gzipped sidecar, ~16.9 MB RAM, 97.5% Recall@20) with RRF (`k=60`) hybrid fusion, era-tier ranking, default non-lexical/unglossed filtering, Vertex AI `gemini-embedding-2-preview:embedContent` client with 512-entry LRU cache, `cmd/eldamo-export-vectors`, and SHA-256-verified Cloud Run deployment wiring (`[eldamo-server-81d.5]`, `[eldamo-server-ib1]`, `[eldamo-server-k12.9]`, `[eldamo-server-fwf]`).
- **Deterministic Phonology & Phonotactics (`check_phonotactics`):** Added `internal/phonology/` aligned with Digital Tolkien's `arda` Appendix E prosody oracle (40-word corpus) and `pronouncing-elvish` canonical/Kokoro IPA rules (30 golden vectors), exposing exact/diacritic-folded collision checks, Quenya TaN-RuSeL finals, illegal cluster detection, Sindarin soft mutation & nasal-blocked exceptions (`Mordor`, `*círdúnad`), polysyllabic vowel shortening, and primary-verb gerund checks grounded in 31 verified Eldamo rule IDs (`[eldamo-server-k12.1]`).
- **Offline `ipa_only` Mode on `render_elvish_audio`:** Added `ipa_only: true` to compute canonical Appendix E IPA, Kokoro phonemes, syllables, and primary stress locally without contacting the remote TTS service — keeping pronunciation checks working during TTS outages and with `lexicon:read` tokens (`[eldamo-server-k12.6]`).
- **Morphological Paradigm & XML Inflections (`get_morphological_paradigm`):** Extracted 8,235 deduplicated `<ref><inflect>` entries across 2,584 Eldamo `v0.8.14` words in `cmd/eldamo-build-bundle`, and added `get_morphological_paradigm` combining attested Eldamo inflections & oblique stems with deterministic Quenya/Sindarin plurals, class plurals, soft mutation, and verb-class gerund/participle paradigms (`[eldamo-server-k12.7]`).
- **Cross-Branch Cognates, Batch Details, and Phonetic Rules:** Added `get_cognates` (shared-ancestor sibling reflex lookup across Q/S/T/Ad), `batch_get_word_details` (up to 20 IDs with validated `fields` projection mask), and `search_phonetic_rules` (structured lookup over Eldamo's 521 `phonetic-rule` entries with `{...}` phoneme-class expansion and multi-stage summary recall) (`[eldamo-server-k12.3]`, `[eldamo-server-k12.4]`, `[eldamo-server-k12.5]`, `[eldamo-server-k12.10]`).
- **Lexicon Search Ergonomics:** Added `include_neo`, comma-separated multi-language filtering (`"q,nq"`, `"s,t"`, `"q,aq"`), `search_in` (`all`/`head`/`notes`), linear-time Go RE2 `regex` sweeps with `match_snippet` excerpts, and `offset`/`has_more` pagination on `enquire_lexicon` (`[eldamo-server-81d.1]`, `[eldamo-server-81d.2]`).
- **Three New Embedded Agent Skills:** Authored `skills/neologism-review/SKILL.md`, `skills/sound-law-trace/SKILL.md`, and `skills/semantic-field-mapper/SKILL.md` (bringing the SEP-2640 embedded registry to 7 skills) (`[eldamo-server-k12.2]`, `[eldamo-server-k12.8]`).
- **Structured XML Derivation & Element Graph Pipeline:** Added standalone 2-pass `cmd/eldamo-build-bundle` preserving `<element>`, `<ref><deriv>`, `<ref><element>`, and nested precursor aliases while maintaining the Declarative Precursor Shield — expanding linked words from ~3,100 to 17,942 with 30,314 typed `diachronic`/`element` edges (`[eldamo-server-81d.4]`).
- **Repeatable A2A Model Evaluation CLI:** Added `cmd/eldamo-evaluate` (`make eval-models`), `docs/model-evaluation.md`, and `docs/vector-search-spike.md` for benchmarking Gemini/local LLMs and pure-Go vector engines (`[eldamo-server-u9b]`).
- **CI & Tooling:** Added GitHub Actions PR CI workflow (`ci.yml`) running `go test -race` and `golangci-lint` v2 on Go 1.27.

### Changed
- **A2A LLM Cutover:** Migrated A2A `translate` and `neologism` skills from `gemini-3.1-flash-lite` to `gemini-helium` (`GEMINI_LOCATION=global`) with per-skill `ThinkingConfig` (`MINIMAL` for `translate`, `LOW` for `neologism`), `GEMINI_THINKING_LEVEL` override, and accurate `thought_tokens` billing telemetry (`[eldamo-server-0zg]`).
- **MCP Payload Efficiency:** Added `enquire_lexicon` `limit` control (default 20, max 50) and protocol-aware concise text summaries for MCP `2026-07-28` structured-first clients to eliminate `DUAL_EMIT_OVERHEAD`.
- **Mithlond DOT Rendering:** Updated `get_etymology_graph` DOT output to emit semantic `class="invoke cat-*"` edges for compound elements and a single-row horizontal legend (`[eldamo-server-81d.6]`, `[eldamo-server-81d.7]`).

### Fixed
- **Multi-Language JSON Schema Validation:** Relaxed the closed `language` JSON Schema enum on `enquire_lexicon`, `semantic_search_lexicon`, `get_cognates`, and `search_phonetic_rules` to `type: "string"` with `examples` so arbitrary comma-separated filters (e.g., `"s,ns,t,ad"`, `"q,aq"`) pass strict MCP client/server schema validation (`[eldamo-server-k12.11]`).
- **Phonetic Rule Matching Precision:** Expanded `{...}` phoneme classes in `search_phonetic_rules` to eliminate substring false positives inside character classes (e.g., `zm` matching `{bdglrzmŋ}₁ɣ`) while surfacing multi-stage developments (`sr > zr > rr`) (`[eldamo-server-k12.10]`).
- **Distroless Sidecar Permissions:** Set explicit `0644` permissions on `/data/eldamo-vectors.bin.gz` in the container image so Cloud Run's distroless `nonroot` user can load the vector index at startup.
- **OAuth CORS, Metadata, and Installer Hardening:** Fixed OAuth/MCP CORS and metadata discovery polish and hardened `scripts/install.sh`.

## [0.3.0] - 2026-12-27

### Added
- **SEP-2640 Agent Skills:** Exposed compile-time embedded `skills/` via `skills/list`, `skills/get`, `resources/directory/read`, and SHA-256-verified `skill://` resources, plus the bundled Apache-2.0 Mithlond Graphviz theme (`etymology-diagram`).
- **Ranked Diacritic-Folded Search & Etymology Graph:** Added diacritic folding, relevance ranking, and `get_etymology_graph` multi-hop DAG traversal.
- **OAuth 2.1 & A2A Hardening:** Added mandatory S256 PKCE, atomic single-use auth codes, rotating `jti` refresh tokens, fail-closed user revocation, and per-user A2A task isolation via `github.com/ghchinoy/mcpkit`.

### Changed
- **Slim MCP Tool Payloads:** Transitioned list tools to compact summaries with on-demand verbatim notes via `get_word_details` and `eldamo://word/{id}`.

## [0.2.0] - 2026-07-31

### Added
- **Agent Plugins Spec v1.0.0:** Added `plugin.json`, `mcp.json`, and `skills/` layout compliance alongside MCP `2026-07-28` Streamable HTTP (`/mcp`) and A2A `1.0.0` (`/a2a`) dual-protocol support.

## [0.1.0] - 2026-06-19

_Initial release._

### Added
- **Eldamo MCP Server:** Initial Go-native MCP server over Paul Strack's Eldamo lexicon with OAuth 2.1 CIMD authentication, `eldamo-admin` CLI, Cloud Run deployment, and GoReleaser binary distribution.

[Unreleased]: https://github.com/ghchinoy/eldamoapi/compare/v0.4.0...HEAD
[0.4.0]: https://github.com/ghchinoy/eldamoapi/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/ghchinoy/eldamoapi/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/ghchinoy/eldamoapi/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/ghchinoy/eldamoapi/releases/tag/v0.1.0
