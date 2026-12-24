# Eldamo MCP Server: Architecture and Design Notes

This document provides an overview of the design, dataset preparation, and deployment strategy for hosting the Eldamo lexicon dataset as a secure, authenticated Model Context Protocol (MCP) Server on Google Cloud Run.


## Architecture Diagram

![Eldamo MCP Server Architecture](architecture.webp)


## 1. High-Level System Design

The system is split into three main parts:
1. **The Dataset Preparation Pipeline:** A data-ingestion pipeline that transforms Paul Strack's raw Eldamo XML lexicon into a flat, indexable gzipped JSON Lines (`eldamo.jsonl.gz`) format.
2. **The Go MCP Server:** A streamable HTTP multiplexer server written in Go that loads the lexicon, builds an in-memory search index, exposes the Model Context Protocol API over secure Server-Sent Events (SSE), and streams response results.
3. **The OAuth 2.1 & CIMD Security Gateway:** Implements a highly secure, zero-database-registration authorization layer using **Client ID Metadata Documents (CIMD)**, **Firebase Auth**, and **GCP Cloud Run / Cloud Firestore**.


## 2. Dataset Preparation & Storage Strategy

### Current Assets
- Raw data: From [`pfstrack/eldamo`](https://github.com/pfstrack/eldamo) (currently **`v0.8.14`**, commit `35c4826899`, **22,674 entries**), embedded as `data/eldamo.jsonl.gz` alongside provenance metadata in `data/manifest.json` (`eldamo_version`, `source_tag`, `source_commit`, `bundle_sha256`, `generated_at`).
- Upstream freshness & regression gate: Run `make check-eldamo` (`scripts/check-eldamo-upstream.sh`) to detect new upstream Eldamo releases, and `ELDAMO_COMPARE_BUNDLE=/path/to/candidate.jsonl.gz go test -v ./index -run TestBundle` to validate cross-version diffs and structural invariants (`index/diff.go`, `index/bundle_test.go`).

### Storage Decision: Embedded (`go:embed`)
To serve queries with the lowest possible latency and resource overhead, we use **Go Embedding (`go:embed`)** to load the preprocessed `data/eldamo.jsonl.gz` bundle and `data/manifest.json`.

#### Rationale and Tradeoffs:
- **Fast Startup (Sub-100ms):** When Cloud Run scales from zero instances to one, the Go binary decompresses and indexes the entire ~22.7k-entry lexicon in under 100ms.
- **Right-Sized RAM Footprint:** Baseline memory for the parsed words, prefix trie, inverted index, and derivation graphs is ~40–50MB. Production Cloud Run runs with **`512Mi` RAM (`GOMEMLIMIT=440MiB`) / 1 vCPU** to prevent OOM kills under 30–50× parallel MCP tool-call bursts.
- **Zero External Network Dependencies:** Unlike a GCS-fetching model, the server performs zero external storage requests on startup, eliminating cold-start network failure modes.
- **Stable Lexicon:** Given that the Eldamo lexicon is updated periodically, rebuilding and redeploying the container with `data/manifest.json` provenance is an acceptable tradeoff.


## 3. Go MCP Server Implementation Design

The Go application is built with the official [`github.com/modelcontextprotocol/go-sdk`](https://github.com/modelcontextprotocol/go-sdk) (`v1.9.1`, MCP `2026-07-28`) and hardened with [`github.com/ghchinoy/mcpkit`](https://github.com/ghchinoy/mcpkit) (`v0.1.1`) for transport multiplexing, SSRF/rate-limit protection, OAuth helpers, and Cloud Logging structured telemetry.

### In-Memory Search Index
The entire lexicon (~22,674 entries) is indexed in memory on startup (`index/`):
- **Trie (Prefix Tree) Index:** For autocompletion and prefix matching (e.g. finding words beginning with `elen-`).
- **Inverted Index:** For keyword searching across glosses, neologism glosses, and notes (normalized and tokenized).
- **Derivation & Etymology Graph:** Tracks ancestors, descendants, precursors (`Precursors`), root anchors, and bounded multi-hop BFS subgraphs (`index/etymology.go`).
- **Language Map:** Quick lookup by Elvish language dialect (`q` for Quenya, `s` for Sindarin, `t` for Telerin, etc.).

### Exposed MCP Surface
- **6 Tools** (dual-emit `content` + `structuredContent`, `readOnlyHint: true`, SEP-2549 `SetCacheable` hints):
  - `enquire_lexicon`: Primary search across prefix spellings and keyword glosses.
  - `get_word_details`: Full morphological detail, notes, precursors, and references for a page-ID.
  - `get_derivations`: Ancestor or descendant derivation trees.
  - `get_root_anchors`: Proper names (characters, places, stars, weapons) recursively derived from a root.
  - `get_etymology_graph`: Bounded multi-hop etymology subgraph across one or more seed IDs.
  - `render_elvish_audio`: Synthesizes pronunciation via a Kokoro TTS proxy (enabled when `ELVISH_TTS_URL` is set).
- **4 Prompts:** `tolkien-translation`, `tolkien-name-generator`, `neologism-builder`, `etymology-diagram`.
- **Resources & Completions:** `eldamo://agent-card`, `eldamo://lexicon/stats` (includes `data/manifest.json` provenance), `eldamo://word/{id}` (`ResourceTemplate`), and an MCP `CompletionHandler` for prompt arguments and word prefixes.

### Transport endpoints
`mcpkit/transport.NewMultiplexer` runs in stateless Streamable HTTP mode (`Stateless: true`, `PropagateRequestCancellation: true`, `StreamKeepAlive: 25s`, `WriteTimeout: 0`, `X-Accel-Buffering: no`, GET-only `X-Mcp-Force-Sse`) and is mounted at three paths:

| Path | Description |
| :--- | :--- |
| `/mcp` | Canonical Streamable HTTP MCP endpoint |
| `/sse` | Legacy alias (SSE + Streamable HTTP multiplexed) |
| `/` (exact root `/{$}`) | Convenience alias — allows clients to paste the bare domain URL |

All three require a valid Bearer JWT and share the `oauthMiddleware → claimsTelemetryMiddleware → telemetry.MCPTelemetryMiddleware → rateLimit → gate("lexicon:read")` chain.


## 4. OAuth 2.1 Security: Public Discovery + Multiple Client Onboarding Paths

The server implements the current MCP Authorization specification, which layers three RFCs to achieve both broad compatibility and zero-database convenience:

### 4.1 Public Discovery (RFC 9728 + RFC 8414)

The discovery chain a client walks before it can authenticate:

```
1. Client probes:  GET /.well-known/oauth-protected-resource[/<path>]
                   → RFC 9728 Protected Resource Metadata (PRM)
                   → declares which authorization_server protects this resource

2. Client fetches: GET /.well-known/oauth-authorization-server
                   → RFC 8414 Authorization Server Metadata
                   → provides token_endpoint, registration_endpoint, etc.

3. 401 challenge on /sse or /:
   WWW-Authenticate: Bearer resource_metadata="https://candir.mithlond.com/.well-known/oauth-protected-resource"
```

Both discovery endpoints are **public/unauthenticated** and support `OPTIONS` CORS preflight. The PRM responds to bare and path-suffixed probes (`/.well-known/oauth-protected-resource/mcp`, `.../sse`, `.../a2a`) that RFC 9728 clients send to identify the resource they are accessing.

### 4.2 Client Onboarding: CIMD and DCR (pluggable front doors)

Client identity acquisition is a **pluggable front door** — two mechanisms are accepted, both converging on the same `authorization_code + PKCE` core:

| Mechanism | client_id shape | How it works | Typical client |
| :--- | :--- | :--- | :--- |
| **CIMD** (Client ID Metadata Document) | HTTPS URL (e.g. `https://www.mithlond.com/metadata.json`) | Server fetches the URL via `mcpkit/netsec.SafeHTTPClient()` (IANA special-use SSRF blocking, 64 KiB `MaxCIMDResponseBytes`), reads `redirect_uris` and `client_name` dynamically. Trust via DNS ownership. | opencode, CIMD-aware agents |
| **DCR** (RFC 7591 Dynamic Client Registration) | Opaque string (prefix `mcp-client-`) | Client POSTs `redirect_uris` to `POST /api/oauth/register` (rate-limited via bounded IPv6 `/64` LRU); server issues a `client_id` and persists to Firestore `registered_clients` with a 90-day TTL (`expires_at`). | Gemini Spark, most standard OAuth clients |

The authorization-server metadata advertises both:
```json
{
  "registration_endpoint": "https://candir.mithlond.com/api/oauth/register",
  "client_id_metadata_document_supported": true
}
```

`resolveClient()` in `oauth.go` dispatches by `client_id` shape at the authorize step: URL → CIMD fetch; opaque → Firestore lookup. Redirect validation uses `mcpkit/authutil.ClientAllowsRedirectURI` (exact HTTPS match, or RFC 8252 port-agnostic `http` loopback matching). Token requests enforce PKCE S256 and RFC 8707 `resource` / `aud` matching (`authutil.MatchesAnyResource`).

### 4.3 Firebase Web Authentication SPA (`mithlond-web`)

- Firebase Hosting hosts `public/mcp-auth.html`, the user consent SPA, at `https://www.mithlond.com/mcp-auth`.
- Firebase Hosting reverse-proxies `/api/oauth/**` to Cloud Run — this covers `/api/oauth/authorize-callback`, `/api/oauth/token`, and `/api/oauth/register`, eliminating CORS issues.
- The SPA handles both CIMD client_ids (URL-shaped, displays hostname) and DCR client_ids (opaque string, displays "Registered Application") in its consent UI.

### 4.4 Granular Authorization & Scope Gating
Beyond authentication, the server implements scope-based authorization:
- **`authorized_users` Collection:** Stores user-specific records in Firestore including `active` status, `roles`, `scopes`, and `token_version`.
- **JWT Embedding:** `handleTokenExchange` embeds the user's `sub`, `client_id`, `scopes`, `roles`, `aud`, `type`, and `token_version` into JWT claims.
- **MCP Transport Gating:** `gate("lexicon:read", handler)` validates the `lexicon:read` scope from request-context claims on `/mcp`, `/sse`, and `/`.
- **A2A Scope Gating:** `claimsInterceptor` enforces `agent:invoke` on `/a2a`, and `eldamoAgentExecutor` enforces per-skill scopes (`skill:name-generate`, `skill:translate`, `skill:neologism`).

### 4.5 Signed Access Tokens (JWT) & Bounded Revocation Cache
- `authorization_code + PKCE S256` and `refresh_token` exchanges at `/api/oauth/token` issue HMAC-SHA256 signed JWTs.
- `oauthMiddleware` validates the JWT signature, expiration, `type == "access"`, and RFC 8707 `aud` **locally** on every request, paired with a **60-second in-memory Firestore revocation cache** (`validateUserRevocation`) so active calls stay fast while `eldamo-admin revoke` / `deactivate` / `revoke-scope` takes effect within ≤60 seconds.
- Refresh token exchanges validate `active` and `token_version` against Firestore immediately, blocking revoked users from minting fresh access tokens.
- Invalid bearer tokens are logged with the `Authorization` header redacted.
- One token works for **both** MCP (`/mcp`, `/sse`, `/`) and A2A (`/a2a`) — "one token, both protocols".

### 4.6 Firestore Collections

| Collection | Purpose | Notes |
| :--- | :--- | :--- |
| `authorized_users` | User authorization records (`active`, `scopes`, `roles`, `token_version`) | Managed via `eldamo-admin` CLI |
| `mcp_auth_codes` | Transient 5-minute PKCE auth codes | 5-min TTL policy on `expires_at`; single-use, deleted on exchange |
| `registered_clients` | DCR-registered clients (`client_id` → `redirect_uris`, metadata) | Written by `/api/oauth/register`; 90-day TTL on `expires_at` |
| `a2a_tasks` | A2A task state, history, and artifacts | 7-day TTL on `expiresAt` + composite index (`user` ASC, `updatedAt` DESC) |
| `access_requests` | Pending access requests from `mithlond-web` `/mcp-auth` | Reviewed/approved via `eldamo-admin requests` |

All five collections live in the **`mithlond-services`** Firestore database (not `(default)`).


## 5. Administrative Tooling Pattern

We implement administrative operations (adding/granting/revoking users and approving access requests) via a private, compiled CLI utility (`eldamo-admin`) rather than exposed API endpoints.
- **Why?** Exposing admin functions via HTTP endpoints increases the attack surface significantly. By using a private binary that reads credentials from the local environment, we ensure that only operators with direct infrastructure access can modify user permissions.

## 6. Deployment Blueprint, Hardening & Observability

* **IAM Least-Privilege Role Binding:** `scripts/deploy.sh` ensures a dedicated service account `eldamo-mcp-runner` bound only to **`roles/datastore.user`** (Firestore auth/DCR/taskstore state) and **`roles/aiplatform.user`** (Vertex AI Gemini for A2A `translate`/`neologism` skills).
* **Network & Abuse Protections (`mcpkit/netsec`):** Bounded 4,096-entry IPv6 `/64` LRU rate limiters across DCR, OAuth, MCP, and A2A routes (`TRUSTED_PROXY_HOPS=1` on Cloud Run), `MaxBodyBytes` request caps, 64 KiB `MaxCIMDResponseBytes`, and IANA special-use SSRF blocking on all outbound fetches.
* **Auto-Purging TTL Policies:** Firestore TTL policies automatically purge expired documents from `mcp_auth_codes` (5 min), `registered_clients` (90 days), and `a2a_tasks` (7 days).
* **Containerization & Memory Budget:** Google Cloud Build runs a multi-stage `golang:1.27-alpine` build producing a statically linked binary on **`gcr.io/distroless/static-debian12:nonroot`**, deployed to Cloud Run with **`512Mi` RAM (`GOMEMLIMIT=440MiB`)**, `1 vCPU`, `--max-instances 1`, `--session-affinity`, and `--timeout 3600`.
* **Cloud Observability:** Structured Cloud Logging JSON (`mcpkit/telemetry`) with `X-Cloud-Trace-Context` correlation (`CLOUD_TRACE_PROJECT`), 4 low-cardinality counter metrics, and a 3-row Cloud Monitoring dashboard provisioned via `scripts/observability.sh`. See [docs/observability.md](observability.md).
