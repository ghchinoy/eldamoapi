# 🌟 Eldamo Agent Tools 🌟

[![License](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](LICENSE)
[![GitHub release](https://img.shields.io/github/v/release/ghchinoy/eldamoapi)](https://github.com/ghchinoy/eldamoapi/releases)
[![CI](https://github.com/ghchinoy/eldamoapi/actions/workflows/ci.yml/badge.svg)](https://github.com/ghchinoy/eldamoapi/actions/workflows/ci.yml)
[![Release](https://github.com/ghchinoy/eldamoapi/actions/workflows/release.yml/badge.svg)](https://github.com/ghchinoy/eldamoapi/actions/workflows/release.yml)

A high-performance, **dual-protocol agent server** written in Go, providing AI agents with immediate, structured, linguistic access to Paul Strack's [Eldamo](http://eldamo.org/) Tolkien language lexicon compilation. A single binary speaks both:

* **MCP** (Model Context Protocol `2026-07-28`) — the **transactional** surface: stateless tool calls, prompts, resources, completions, and **SEP-2640 Agent Skills** (`skills/list`, `skills/get`, `resources/directory/read`, SHA-256 verified `skill://` files) at `/mcp` (canonical Streamable HTTP, with `/sse` and `/` aliases).
* **A2A** (Agent2Agent `1.0.0`) — the **interactional** surface: agentic *skills* (name generation, translation, neologisms) at `/a2a`.

Both protocols are mounted on the same `net/http` mux, gated by the **same OAuth 2.1 JWT layer** (mandatory S256 PKCE, atomic single-use auth codes, rotating `jti` refresh tokens, fail-closed revocation), hardened by [`github.com/ghchinoy/mcpkit`](https://github.com/ghchinoy/mcpkit) (`v0.2.4`), and read the **same in-memory lexicon** (`pfstrack/eldamo v0.8.14`, 22,674 entries) loaded once at startup. The mental model: *MCP exposes the tools; A2A exposes the agent that uses them.*

The server is designed for portability and serverless agility: it can be run locally as a native desktop service via either the prebuilt binaries or built from source, or deployed securely as a multi-user, OAuth-gated remote server on Google Cloud Run.

This repository bundles the **MCP Server** (12 tools), the **A2A agent surface**, and seven **Linguistic Agent Skills** for Tolkien linguistic tasks (translation, name generation, neologism composition & review, etymology diagramming, diachronic sound-law tracing, and semantic field mapping).

It features a secure, modern (2026-standard) **OAuth 2.1 Authentication Layer** utilizing **Client ID Metadata Documents (CIMD)**, **RFC 7591 Dynamic Client Registration (DCR)**, **Firebase Auth**, and **GCP Cloud Run**.

---

## 🚀 Quick Start (Local Dev Server)

Get a local Eldamo server running on your machine in under 30 seconds:

```bash
# 1. Clone the repository (requires Go 1.27.5+)
git clone https://github.com/ghchinoy/eldamoapi.git
cd eldamoapi

# 2. Start the server in local Auth Bypass mode (no GCP credentials required)
make run-dev
```

The server will listen on `http://127.0.0.1:8080` with `AUTH_BYPASS=true` (skipping Firebase/Firestore initialization). You can then point your local agent (e.g. OpenCode, Agent Workbench, or MCP Inspector) to `http://127.0.0.1:8080/mcp` (or the legacy `/sse` alias). For OAuth-enabled runs, copy `.env.example` to `.env` and set `JWT_SIGNING_KEY`. See the [Developer Guide](docs/DEVELOPMENT.md) for full compilation and testing workflows.


## 📖 Table of Contents
1. [Quick Start (Local Dev Server)](#-quick-start-local-dev-server)
2. [Exposed MCP Tools, Prompts & Resources](#-exposed-mcp-tools-prompts--resources)
3. [A2A Agent Surface](#-a2a-agent-surface)
4. [Linguistic Agent Skills](#-linguistic-agent-skills)
5. [One-Line Installation (Prebuilt Binary)](#-one-line-installation-prebuilt-binary)
6. [Client Configurations](#-client-configurations)
7. [System Architecture & Deployment Overview](#-system-architecture--deployment-overview)
8. [Environment Variables & Configuration](#-environment-variables--configuration)
9. [Cloud Run Deployment](#-cloud-run-deployment)
10. [Documentation Index](#-documentation-index)
11. [Contributing & Development](#-contributing--development)


## 🛠️ Exposed MCP Tools, Prompts & Resources

The server exposes specialized tools, workflow prompts, read-only resources (including a URI template), and argument completions conforming to the Model Context Protocol (`2026-07-28` / `go-sdk v1.9.1`). All read tools carry `readOnlyHint: true` annotations, SEP-2549 cache hints (`SetCacheable`), and **dual-emit results** (returning both markdown/text `content` and typed JSON `structuredContent` matching published `outputSchema`s).

### 🛠️ Tools

1. **`enquire_lexicon`** (*Title:* "Search Lexicon")
   * Performs diacritic-folded, relevance-ranked Tolkien linguistic search across prefix spellings, glosses, and notes, returning compact top-N summaries (default `20`, max `50`) plus exact `total` and `has_more` pagination metadata. Supports `include_neo`, comma-separated multi-language filters (e.g., `"q,nq"`, `"s,t"`), `search_in` (`"all"`, `"head"`, `"notes"`), and linear-time Go RE2 `regex` sweeps with `match_snippet` excerpts.
   * **Arguments:** `query`, `language`, `include_neo`, `speech`, `category`, `search_in`, `regex`, `limit`, `offset`
2. **`semantic_search_lexicon`** (*Title:* "Conceptual Semantic Search", conditional when vector sidecar & Vertex AI project are configured)
   * Pure-Go quantized `768d int8` (`ELDV v1`) conceptual & poetic meaning search with RRF (`k=60`) hybrid fusion, era-tier tiebreaker, and default non-lexical/unglossed filtering — ideal for metaphorical neologism discovery where exact keywords return zero hits.
   * **Arguments:** `query` (required), `language`, `include_neo`, `speech`, `category`, `hybrid` (default `true`), `limit` (default `10`, max `30`)
3. **`get_word_details`** (*Title:* "Word Details")
   * Fetches complete linguistic metadata and cleaned etymology notes for an entry (omitting redundant raw HTML notes).
   * **Arguments:** `id` (required page-id)
4. **`batch_get_word_details`** (*Title:* "Batch Word Details")
   * Fetches full or field-masked Eldamo details for up to 20 page IDs in a single MCP round-trip.
   * **Arguments:** `ids` (1–20 page-ids), `fields` (optional validated projection mask)
5. **`get_cognates`** (*Title:* "Cross-Branch Cognates")
   * Walks ancestor chains to shared primitive stems/roots and returns grouped sibling reflexes across Quenya, Sindarin, Telerin, Adûnaic, and earlier eras (e.g., `Q. cirya¹` ↔ `S. cair`).
   * **Arguments:** `id` (required page-id), `language` (single code or comma-separated list like `"s,ns,t,ad"`), `include_neo`, `max_per_language`
6. **`search_phonetic_rules`** (*Title:* "Phonetic Sound-Law Rules")
   * Structured search over Eldamo's 520+ historical sound-change rules by `from`/`to` sound patterns (with `{...}` phoneme-class expansion and multi-stage summary recall), `language`, positional `context` (`"initial"`, `"medial"`, `"final"`, `"cluster"`), and prose `query`.
   * **Arguments:** `from`, `to`, `language`, `include_neo`, `context`, `query`, `limit`
7. **`check_phonotactics`** (*Title:* "Check Elvish Phonotactics")
   * Deterministic pure-Go Quenya & Sindarin validator checking exact/diacritic-folded headword collisions, Quenya TaN-RuSeL finals, illegal clusters, Sindarin soft mutation & nasal-blocked exceptions, polysyllabic vowel shortening, primary-verb gerund fit (`-ed¹` vs `-ad¹`), and Appendix E syllables, primary stress, and canonical IPA grounded in verified Eldamo rule IDs.
   * **Arguments:** `word` (required), `language` (`q`/`nq`/`quenya` or `s`/`ns`/`sindarin`), `elements` (optional page-IDs or headwords)
8. **`get_morphological_paradigm`** (*Title:* "Morphological Paradigm")
   * Combines attested Eldamo inflections and oblique stems (extracted from `eldamo-data.xml`) with deterministic Quenya & Sindarin paradigm forms (noun plurals, class plurals, duals, genitives, soft mutation, and primary vs derived A-stem verb gerunds/participles) for attested IDs or unattested candidate coinages.
   * **Arguments:** `id`, `word`, `language`, `speech`, `stem`
9. **`get_derivations`** (*Title:* "Derivation Tree")
   * Explores the genealogical evolution of words (`"ancestors"` or `"descendants"`) across both diachronic derivations and compound element links.
   * **Arguments:** `id` (required page-id), `direction` (`"descendants"` or `"ancestors"`)
10. **`get_root_anchors`** (*Title:* "Root Anchors")
    * Retrieves proper names (characters, places, stars, weapons) recursively derived from a root or base word ID.
    * **Arguments:** `id` (required page-id)
11. **`get_etymology_graph`** (*Title:* "Etymology Lineage Graph")
    * Traverses a bounded multi-hop diachronic etymology DAG for one or more seed page IDs, returning structured JSON and/or a semantic Graphviz DOT skeleton compatible with the bundled Mithlond theme (`class="invoke cat-*"` for compound elements, single-row legend).
    * **Arguments:** `ids` (required list of page-ids), `direction` (`"ancestors"`, `"descendants"`, `"both"`), `max_depth`, `format` (`"json"`, `"dot"`, `"both"`), `title`
12. **`render_elvish_audio`** (*Title:* "Pronounce Elvish", conditional when `ELVISH_TTS_URL` is set)
    * Synthesizes audio pronunciation via Kokoro-based G2P/TTS (`audio:generate` scope), or computes offline, outage-proof Appendix E canonical IPA, Kokoro phonemes, syllables, and primary stress locally when `ipa_only=true` (`lexicon:read` or `audio:generate` scope).

### 📝 Prompts & Completions
Standard MCP workflow prompts sharing single-source instructions with our A2A skills and `skills/` directory, backed by an MCP `CompletionHandler` for language and word-prefix suggestions:
* **`tolkien-translation`**: Guided translation workflow prompt into Quenya or Sindarin.
* **`tolkien-name-generator`**: Guided name generation prompt with compounding rules and suffixes.
* **`neologism-builder`**: Guided neologism coining prompt with two-path choices and 100-point rubric.
* **`etymology-diagram`**: Guided etymology graph visualization prompt paired with the bundled Mithlond Graphviz theme.

### 📦 Resources & Templates
* **`eldamo://agent-card`**: Returns the JSON AgentCard metadata describing agent capabilities.
* **`eldamo://lexicon/stats`**: Returns summary JSON statistics (total words, keyword indices) plus embedded dataset provenance (`eldamo_version`, `source_tag`, `source_commit`, `bundle_sha256`, `generated_at` from `data/manifest.json`).
* **`eldamo://word/{id}`** *(ResourceTemplate)*: Fetches a single lexicon entry by page-id as structured JSON.


## 🤝 A2A Agent Surface

Alongside MCP, the server exposes an **A2A (Agent2Agent)** endpoint so other agents can delegate *tasks* (not just call tools) to the Eldamo agent. This is the **interactional** counterpart to MCP's transactional tools.

* **AgentCard (public discovery):** `GET /.well-known/agent-card.json`
* **Protocol endpoint (auth-gated):** `POST /a2a` (JSON-RPC; SSE for streaming)
* **Auth:** the **same** Bearer JWT used for MCP. A2A clients pass it as `Authorization: Bearer …`.

> **Status:** All four A2A skills are live: `name-generate` (deterministic), `neologism` (LLM, two-path), `translate` (LLM, streaming), and `echo` (diagnostic). The agent is served at `https://candir.mithlond.com/a2a`.

### Quick test with [a2acli](https://github.com/ghchinoy/a2acli)

```bash
# Discover the agent (public, no auth)
a2acli discover --service-url https://candir.mithlond.com

# Token — always set -a first so JWT_SIGNING_KEY reaches child processes
set -a; source .env; set +a

# Name generation (deterministic)
a2acli send "name star silver quenya" \
  --service-url https://candir.mithlond.com --transport jsonrpc --wait \
  --token "$(make token)"

# Translation (LLM-backed, streaming)
a2acli send "translate farewell my friend to quenya" \
  --service-url https://candir.mithlond.com --transport jsonrpc --wait \
  --token "$(make token)"

# Neologism (LLM, two artifacts)
a2acli send "neologism hover-board quenya" \
  --service-url https://candir.mithlond.com --transport jsonrpc --wait \
  --token "$(make token)"
```

Full procedures and the auth matrix are in the [Test Plan](docs/test-plan.md).


## 🧠 Linguistic Agent Skills

This repository bundles specialized linguistic agent skills within the `skills/` directory, assisting agents to approach complex, artistic, and precise Elvish linguistic tasks:

### 1. `neologism-builder`
* **TL;DR:** Guides the creation of Neo-Elvish vocabulary. Offers a choice between **Practical (Functional)** compounding and **Poetic (Metaphorical)** concepts, evaluated via a **100-point Quantitative Scoring Matrix** that balances strict phonetic constraints against acoustic iconicity and proper-noun lineage, derived in part from The Digital Tolkien Project's [arda](https://github.com/digitaltolkien/arda) pronunciation library.

### 2. `tolkien-name-generator`
* **TL;DR:** Autonomously generates grammatically and historically-based Tolkien Elvish names for people, places, stars, or weapons. Compounds linguistic roots using proper Sandhi consonant merges and applies attested suffix paradigms.

### 3. `tolkien-translation`
* **TL;DR:** Translates English phrases into Tolkien's main languages (Quenya, Sindarin, and Adûnaic). Analyzes sentence grammar, verb conjugations, adjective agreements, and case morphology, ensuring appropriate historical dialect selection.

### 4. `etymology-diagram`
* **TL;DR:** Queries `get_etymology_graph` and renders publication-grade etymology diagrams (SVG/PNG/WebP) using the bundled Apache-2.0 **Mithlond Graphviz** theme (`skills/etymology-diagram/scripts/mithlond.gvpr` + `render.sh`, supporting light and dark palettes).

### 5. `neologism-review`
* **TL;DR:** Audits community Neo-Elvish proposals side-by-side against fresh Practical/Poetic coinages on the 100-point rubric, checking phonotactics hard gates (`check_phonotactics`), suffix-class fit (`-ed¹` vs `-ad¹`), era-tier blending, and word-family completeness.

### 6. `sound-law-trace`
* **TL;DR:** Traces Primitive Elvish → Ancient Quenya / Old Sindarin → Quenya / Sindarin derivations step-by-step with verified Eldamo phonetic-rule IDs, explicitly surfacing competing historical strata (e.g., OP1/OP2 `sr > ss` vs `sr > zr > rr`, AQ `zm > mm` vs Ñoldorin `rm`) and manuscript chronologies.

### 7. `semantic-field-mapper`
* **TL;DR:** Pre-coining semantic gap & synonym explorer when a direct English headword returns zero hits — decomposes concepts into semantic clusters using `semantic_search_lexicon`, surveys existing VLDS/NQNT prior art via `include_neo=true`, and verifies cross-branch cognates before coining.

### 🧩 Agent Plugins Specification v1.0.0
This repository is packaged as a conformant **[Agent Plugin](https://agent-plugins.org)**:
- **`plugin.json`**: Root manifest declaring metadata, capabilities, and schema (`https://agent-plugins.org/schemas/1.0.0/plugin.schema.json`).
- **`mcp.json`**: MCP configuration declaring the remote Streamable HTTP endpoint (`https://candir.mithlond.com/mcp`).
- **`skills/`**: Standard directory containing `SKILL.md` workflow documents conforming to [Agent Skills](https://agentskills.io).


## 💾 One-Line Installation (Prebuilt Binary)

For users who do not wish to clone the repository or compile from source, you can install the latest prebuilt `eldamoapi` binary automatically to `/usr/local/bin`:
```bash
curl -sL https://raw.githubusercontent.com/ghchinoy/eldamoapi/main/scripts/install.sh | bash
```

The `eldamoapi` binary supports **both** local `--stdio` mode (for desktop MCP hosts like Claude Desktop, Claude Code, Cursor, and VS Code) and Streamable HTTP/SSE mode (for OpenCode, Agent Workbench, and multi-user deployments).

### Local Desktop Clients (`--stdio` mode — no port or GCP credentials needed)

#### A. Claude Desktop (`claude_desktop_config.json`)
```json
{
  "mcpServers": {
    "eldamo": {
      "command": "eldamoapi",
      "args": ["--stdio"]
    }
  }
}
```

#### B. Claude Code (CLI)
```bash
claude mcp add eldamo -- eldamoapi --stdio
```

#### C. Cursor (`.cursor/mcp.json`)
```json
{
  "mcpServers": {
    "eldamo": {
      "command": "eldamoapi",
      "args": ["--stdio"]
    }
  }
}
```

#### D. VS Code (`.vscode/mcp.json`)
```json
{
  "servers": {
    "eldamo": {
      "type": "stdio",
      "command": "eldamoapi",
      "args": ["--stdio"]
    }
  }
}
```

### Local HTTP Mode (OpenCode / Workbench / Dev Server)
Start the HTTP server locally in auth-bypass mode:
```bash
AUTH_BYPASS=true eldamoapi
```

Once running on `http://127.0.0.1:8080`, add to `~/.config/opencode/opencode.json` or workspace `opencode.json`:
```json
{
  "$schema": "https://opencode.ai/config.json",
  "skills": {
    "paths": ["skills"]
  },
  "mcp": {
    "eldamo-local": {
      "type": "remote",
      "url": "http://127.0.0.1:8080/mcp",
      "enabled": true
    }
  }
}
```


## ⚡ Client Configurations

To add your remote, secure Eldamo MCP server to your desktop agent, follow the configurations below. 

> [!NOTE]
> Detailed information regarding the OAuth 2.1 & CIMD security flow, and our Firestore-based access control, can be found in our [Architecture Documentation](docs/architecture.md).

### 1. opencode
Configure the server in your local or global `opencode.json` file:

#### Project-Specific Config (Local)
Create an **`opencode.json`** file in the root of your local workspace directory:

```json
{
  "$schema": "https://opencode.ai/config.json",
  "skills": {
    "paths": ["skills"]
  },
  "mcp": {
    "eldamo-remote": {
      "type": "remote",
      "url": "https://candir.mithlond.com/mcp",
      "enabled": true,
      "oauth": {
        "clientId": "https://www.mithlond.com/metadata.json",
        "authorizationUrl": "https://www.mithlond.com/mcp-auth",
        "tokenUrl": "https://candir.mithlond.com/api/oauth/token"
      }
    }
  }
}
```

> [!TIP]
> The `"skills": { "paths": ["skills"] }` block is **essential** to enable OpenCode to discover and load the bundle of **Linguistic Agent Skills** (like the `neologism-builder`) included in the project directory.

#### Global Config (Universal)
Add the server block to your global configuration file at **`~/.config/opencode/opencode.json`**:

```json
{
  "$schema": "https://opencode.ai/config.json",
  "mcp": {
    "eldamo-remote": {
      "type": "remote",
      "url": "https://candir.mithlond.com/mcp",
      "enabled": true,
      "oauth": {
        "clientId": "https://www.mithlond.com/metadata.json",
        "authorizationUrl": "https://www.mithlond.com/mcp-auth",
        "tokenUrl": "https://candir.mithlond.com/api/oauth/token"
      }
    }
  }
}
```

> [!IMPORTANT]
> Always quit and **restart opencode** after saving configuration changes for the remote MCP server to take effect.

---

## 🏗️ System Architecture & Deployment Overview

The Eldamo MCP Server is engineered for zero-dependency portability and stateless scale-to-zero serverless environments. 

### Key Architectural Pillars:
* **Dual-Protocol, Single Binary:** MCP (`/mcp`, `/sse`, `/`, transactional tools) and A2A (`/a2a`, interactional skills) share one `net/http` mux, one OAuth gate, and one lexicon index — no second service to deploy. See [Dual-Protocol Architecture](docs/dual-protocol-architecture.md).
* **Gzip Embed Engine (`go:embed`):** Paul Strack's Eldamo lexicon (`v0.8.14`, 22,674 entries) is preprocessed and embedded directly inside the statically compiled Go binary as a gzipped JSONL dataset (~4.5MB) alongside `data/manifest.json` provenance metadata. Run `make check-eldamo` to check for upstream releases.
* **Double-Index Search Engine:** On startup, the server decompresses the dataset in under **20ms** and constructs in-memory prefix tries, inverted keyword indexes, and derivation graphs, allowing sub-millisecond search query latencies.
* **Right-Sized Serverless Deployment:** The baseline in-memory index uses ~40–50MB RAM; Cloud Run runs with **`512Mi` RAM (`GOMEMLIMIT=440MiB`)** and 1 vCPU to provide comfortable GC headroom under 30–50× parallel MCP tool-call bursts.
* **Hardened OAuth 2.1 Gateway & Observability:** Powered by `mcpkit v0.1.1` — supports both **CIMD** and **RFC 7591 DCR** (90-day TTL), RFC 8707 `aud` validation, SSRF-safe fetches, IPv6 `/64` LRU rate limiters, locally verified HS256 JWTs with a **60-second cached Firestore revocation check** (plus immediate refresh-token revocation), and trace-correlated Cloud Logging JSON telemetry ([docs/observability.md](docs/observability.md)).

For the dual-protocol design, see [Dual-Protocol Architecture](docs/dual-protocol-architecture.md). For a deep technical dive into the OAuth/CIMD/DCR patterns, Firestore schemas, loopback-agnostic callback matching (RFC 8252), and infrastructure hardening, see the [Detailed Architecture & Design Notes](docs/architecture.md). For testing procedures, see the [Test Plan](docs/test-plan.md).


## ⚙️ Environment Variables & Configuration

Local configurations are managed in a **`.env`** file at the project root. This file is excluded from Git to protect sensitive credentials.

The backend uses the following environment variables, evaluated with fallback/precedence logic:

| Variable Name | Purpose | Fallback / Precedence Logic |
| :--- | :--- | :--- |
| `GCP_PROJECT` | Google Cloud project ID. | Sourced from `.env`; defaults to `testingproject-19c4c` during build. |
| `GCP_REGION` | Cloud Run **deployment** region (`gcloud run deploy --region`). | Sourced from `.env`; defaults to `us-central1`. Not passed to the container. |
| `SERVICE_NAME`| Cloud Run deployment name. | Sourced from `.env`; defaults to `eldamo-mcp-server`. |
| `FIREBASE_PROJECT_ID` | Project ID for Firebase Admin verification. | Matches `GCP_PROJECT`. Defaults to `testingproject-19c4c`. |
| `FIREBASE_DATABASE` | Targets specific Firestore DB instance. | Sourced from `.env`; defaults to **`mithlond-services`** (NOT `(default)`). |
| `JWT_SIGNING_KEY` | Cryptographic key to sign/verify stateless tokens. | Sourced from `.env`; **dynamically generated as a random 64-char hex string** (`openssl rand -hex 32`) on first deploy if missing. |
| `TRUSTED_PROXY_HOPS` | Number of trusted reverse-proxy hops for client IP and `X-Forwarded-Host` extraction. | Defaults to `0` locally; set to `1` in Cloud Run via `scripts/deploy.sh`. |
| `CLOUD_TRACE_PROJECT` | GCP project ID for Cloud Logging trace correlation (`X-Cloud-Trace-Context`). | Auto-set to `GCP_PROJECT` by `scripts/deploy.sh`. |
| `GEMINI_LOCATION` | Vertex AI **API location** for Gemini skills. Separate from `GCP_REGION` — newer models (gemini-3.x) require `global`; older models work with `us-central1`. | Defaults to `global`. |
| `GEMINI_TRANSLATE_MODEL` | Gemini model for the translate and neologism skills. When unset, both skills self-hide from the AgentCard and executor. | None — skills disabled if missing (overridden by `LOCAL_LLM_BASE_URL`). |


## 🚀 Cloud Run Deployment

Deployment is fully automated using our secure shell pipeline. This pipeline loads your local `.env` variables, ensures GCP resources are fully initialized, and compiles the service in-cloud.

```bash
# Execute deployment pipeline
./scripts/deploy.sh
```

For detailed deployment blueprints and IAM safety configurations, see our [Architecture Documentation](docs/architecture.md).


## 📚 Documentation Index

| Guide | Target Audience & Purpose |
| :--- | :--- |
| 🏹 **[User Guide](docs/user_guide.md)** | End-user setup guide for connecting OpenCode, Claude Desktop, Cursor, Gemini Spark, or A2A clients (`a2acli`) to the live service. |
| 🛠️ **[Developer Guide](docs/DEVELOPMENT.md)** | Local compilation, running tests (`make test`), linter rules, and GoReleaser release steps. |
| 🛡️ **[Administrator's Guide](docs/ADMIN_GUIDE.md)** | Managing authorized users, scopes, and JWT token issuance via `cmd/eldamo-admin`. |
| 💡 **[Use Cases & Exercises](docs/use_cases.md)** | Worked linguistic examples and exercises for Elvish translation and neologism creation. |
| 🏛️ **[Dual-Protocol Architecture](docs/dual-protocol-architecture.md)** | In-depth technical specification of the multiplexed MCP + A2A dual-surface architecture. |
| 🔒 **[Security & OAuth Architecture](docs/architecture.md)** | Deep dive into OAuth 2.1, CIMD/DCR discovery, PKCE, loopback redirection, `mcpkit` hardening, and Firestore schemas. |
| 📈 **[Cloud Observability](docs/observability.md)** | Structured Cloud Logging `slog` schema, log-based counter metrics, and Cloud Monitoring dashboard provisioning (`scripts/observability.sh`). |
| 🧪 **[Test Plan](docs/test-plan.md)** | Verification matrix for MCP tools, A2A skills, OAuth endpoints, and local LLM backends. |
| 🤖 **[Local LLM Servers](docs/local-llm-servers.md)** | Standing up local llama.cpp or MLX servers for offline Gemma 4 translation and neologisms. |
| 📊 **[Model Evaluation](docs/model-evaluation.md)** | Quality, latency, and cost-per-token comparisons across Gemini and local Gemma models. |
| 🎓 **[How to Build Your Own Go MCP Server](docs/how-to-create-mcp-server-go.md)** | Comprehensive tutorial on building high-performance Go MCP servers with OAuth 2.1. |
| 📝 **[Precursor Leak Resolution](docs/recursive_precursor_leak_resolution.md)** | Historical design record detailing the fix for conflated derivations in the XML pipeline. |


## 🤝 Contributing & Development

We welcome contributions to the Eldamo MCP Server and Linguistic Agent Skills! Pull requests are welcome — for major changes or architectural additions, please open an issue first to discuss your proposed changes.

Make sure to run unit tests (`make test`) and verify the linter (`golangci-lint run` — strict 0-issue bar) before submitting a PR. For local build steps, test procedures, and release workflows, see the [Developer Guide](docs/DEVELOPMENT.md).
