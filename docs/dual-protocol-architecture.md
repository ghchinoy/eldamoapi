# Dual-Protocol Architecture: MCP (Transactional) + A2A (Interactional)

This document describes how the Eldamo server exposes **two complementary agent
protocols from a single Go binary**, sharing one OAuth 2.1 security layer and one
in-memory lexicon index:

| Protocol | Nature | Surface | Who calls it |
| :--- | :--- | :--- | :--- |
| **MCP** (Model Context Protocol) | **Transactional** — stateless request/response tool calls, prompts, resources, completions | `/mcp` (canonical Streamable HTTP), `/sse` (legacy alias), `/` (root alias) | An LLM that wants raw lexicon *tools* (search, lookups, derivations, etymology graphs, TTS) |
| **A2A** (Agent2Agent) | **Interactional** — agentic *skills*, optionally streaming/long-running | `/a2a` (JSON-RPC) | Another agent that wants the Eldamo agent to *do a task* (generate a name, translate a phrase, coin a neologism) |

The mental model: **MCP exposes tools; A2A exposes an agent that uses those
tools.** Both read the same lexicon; both are gated by the same JWT verifier.

![Dual-protocol architecture](dual-protocol-architecture.webp)

> Source: [`dual-protocol-architecture.dot`](dual-protocol-architecture.dot) ·
> regenerate with the [diagram workflow](#6-regenerating-diagrams).
> For the OAuth 2.1 / CIMD / DCR / Firestore flow in depth, see
> [`architecture.md`](architecture.md). For structured telemetry and dashboards,
> see [`observability.md`](observability.md).

---

## 1. Design principles

1. **One binary, one mux, one OAuth layer.** Both protocol handlers are mounted
   on the same `http.ServeMux` in `main.go`, each wrapped by the *same*
   `oauthMiddleware`. There is no second service to deploy, no duplicated auth,
   and the ~4.5 MB embedded lexicon is decompressed and indexed **once**.
2. **Shared core, thin protocol adapters.** The business logic lives in the
   `index` package (`index.Index`). MCP tool handlers and the A2A
   `AgentExecutor` are both thin adapters over the same `lexiconIndex` global.
3. **Pure `net/http`.** Both the MCP Go SDK and `a2a-go` return plain
   `http.Handler`s, so they compose with the existing middleware chain without a
   web framework.
4. **Public discovery, protected protocol.** Discovery documents
   (`/.well-known/*`) are unauthenticated; the protocol endpoints they advertise
   require a Bearer JWT. The discovery chain follows RFC 9728 → RFC 8414: clients
   first probe `/.well-known/oauth-protected-resource` (PRM), which points to the
   authorization server at `/.well-known/oauth-authorization-server`.
5. **Deterministic-first skills.** A2A skills start as pure-Go logic over the
   lexicon (no LLM dependency). LLM-backed skills (e.g. free translation) are an
   opt-in fast-follow, not a baseline requirement.

---

## 2. Component map

| Concern | File / symbol |
| :--- | :--- |
| Server bootstrap, mux, routes | `main.go` → `main()` |
| MCP server, 6 tools, 4 prompts, resources, completions | `main.go` (`mcp.NewServer`, `mcp.AddTool`, `AddPrompt`, `AddResource`, `AddResourceTemplate`) |
| MCP transport multiplexer | `main.go` → `mcpkit/transport.NewMultiplexer` (Streamable HTTP + SSE fallback) |
| RFC 9728 Protected Resource Metadata | `main.go` → `handleProtectedResourceMetadata` |
| RFC 8414 Authorization Server Metadata | `main.go` → `handleOAuthDiscovery` |
| A2A executor & skill routing | `a2a.go` → `eldamoAgentExecutor`, `claimsInterceptor` |
| A2A AgentCard & Extended Card | `a2a.go` → `buildAgentCard`, `buildExtendedAgentCard`, `handleAgentCard` |
| A2A JSON-RPC handler & task store | `a2a.go` → `newA2AHandler`, `taskstore_firestore.go` → `FirestoreTaskStore` |
| Linguistic skill implementations & usage | `internal/skills/` (`name_generate.go`, `translate.go`, `neologism.go`, `usage.go`), `skill_embed.go` |
| Local OpenAI-compatible LLM backend | `llm_local.go` (llama.cpp / `mlx_lm.server` streaming client) |
| Shared security gate & revocation cache | `oauth.go` → `oauthMiddleware`, `user.go` → `validateUserRevocation` |
| Client identity resolution (CIMD + DCR) | `oauth.go` → `resolveClient`, `FetchAndValidateCIMD`, `getRegisteredClient` |
| RFC 7591 Dynamic Client Registration | `oauth.go` → `handleClientRegistration` |
| OAuth token exchange / callback | `oauth.go` → `handleTokenExchange`, `handleAuthCallback` |
| Security, rate limit, & telemetry kit | `github.com/ghchinoy/mcpkit` (`transport`, `netsec`, `telemetry`, `authutil`) |
| Lexicon index, etymology graph & bundle diff | `index/` (`index.go`, `etymology.go`, `diff.go`), `data/manifest.json` |
| Admin / token CLI | `cmd/eldamo-admin` |

### Routes

| Path | Auth | Purpose |
| :--- | :--- | :--- |
| `GET /healthz` | none | Liveness probe |
| `GET / OPTIONS /.well-known/oauth-authorization-server` | none | RFC 8414 — OAuth authorization server metadata (+ CORS) |
| `GET / OPTIONS /.well-known/oauth-protected-resource` | none | RFC 9728 — Protected Resource Metadata (bare, + CORS) |
| `GET / OPTIONS /.well-known/oauth-protected-resource/*` | none | RFC 9728 — path-suffixed variants (e.g. `/mcp`, `/sse`, `/a2a`) |
| `GET / OPTIONS /.well-known/agent-card.json` | none | A2A AgentCard discovery (+ CORS) |
| `POST / OPTIONS /api/oauth/register` | none (rate-limited) | RFC 7591 DCR — register a public client, receive `client_id` |
| `POST /api/oauth/authorize-callback` | Firebase ID token | Consent-SPA callback → issues 5-min auth code |
| `POST /api/oauth/token` | PKCE / refresh | Token exchange (issues access + refresh JWTs) |
| `* /mcp` | Bearer JWT | **MCP** (transactional, canonical Streamable HTTP endpoint) |
| `* /sse` | Bearer JWT | **MCP** (legacy alias — SSE + Streamable HTTP multiplexed) |
| `* /` (exact root `/{$}`) | Bearer JWT | **MCP** — convenience alias for base-URL probes |
| `* /a2a`, `/a2a/` | Bearer JWT | **A2A** (interactional JSON-RPC + SSE streaming) |

---

## 3. Security model

A2A reuses the MCP security stack rather than introducing a parallel one.

### 3.1 Shared verifier

`oauthMiddleware` (`oauth.go`) wraps **both** MCP (`/mcp`, `/sse`, `/`) and A2A (`/a2a`). It:

- accepts `AUTH_BYPASS=true` for local dev;
- extracts the token from `Authorization: Bearer …` (A2A clients map
  `ServiceParams["authorization"]` → this header) with a `?token=` query
  fallback for SSE;
- validates the HMAC-SHA256 signature, expiration, `type == "access"`, and
  RFC 8707 `aud` locally, then checks user `active` status and `token_version`
  via a bounded 60-second in-memory Firestore revocation cache (`validateUserRevocation`);
- stashes verified claims (`sub`, `client_id`, `scopes`) and `baseURL` into
  the request `context` for downstream scope gating and `mcpkit/telemetry`.

This means a single JWT issued by the OAuth flow — or by
`eldamo-admin token <uid>` / `make token` — works for **both** protocols.

### 3.2 AgentCard advertises the requirement

The A2A AgentCard (`buildAgentCard`) and authenticated Extended AgentCard
(`buildExtendedAgentCard`) declare the JSON-RPC interface, skills, and an
`OAuth2SecurityScheme` (`mithlond-oauth`, authorizationCode + PKCE) pointing at
`https://www.mithlond.com/mcp-auth` and `/api/oauth/token`, so spec-compliant
A2A clients discover and satisfy the auth requirement automatically.

### 3.3 Per-skill scope gating

The `gate()` / `authorizeScopes` helpers and the scope vocabulary
(`lexicon:read`, `agent:invoke`, `skill:name-generate`, `skill:translate`,
`skill:neologism`, `audio:generate`) govern both protocols:

1. `oauthMiddleware` stashes the validated `jwt.MapClaims` into the request
   `context` (used by MCP `gate("lexicon:read")` and telemetry).
2. `claimsInterceptor` (an `a2asrv.CallInterceptor` registered via
   `WithCallInterceptors`) reads those claims, populates `a2asrv.User`, and
   enforces the coarse `agent:invoke` scope before any skill executes.
3. `eldamoAgentExecutor` checks per-skill scopes (`skill:name-generate`,
   `skill:translate`, `skill:neologism`) before invoking each skill.

### 3.4 Client auth ergonomics

Client identity acquisition is a **pluggable front door**: two onboarding mechanisms
converge on the same `authorization_code + PKCE` core and produce the same JWT.

- **CIMD clients** (opencode) set `client_id` to the HTTPS URL of a hosted metadata
  document (`https://www.mithlond.com/metadata.json`). The server fetches it via an
  SSRF-safe client to read `redirect_uris`. No pre-registration needed.

- **DCR clients** (Gemini Spark, most standard OAuth clients) POST their metadata to
  `POST /api/oauth/register` and receive an opaque `client_id` (prefix `mcp-client-`).
  Spark shows this as "automatic registration" in its Connected Apps UI. No client
  secret is issued — public/PKCE clients only.

- **Pre-registered / manual clients** (admin-issued tokens, A2A via `a2acli`) obtain
  a JWT out-of-band via `make token` and pass `--token`. Use `set -a; source .env; set +a`
  so `JWT_SIGNING_KEY` is inherited by child processes; plain `source .env` only sets a
  shell variable and the fallback dev key will be rejected by Cloud Run.

---

## 4. The interactional layer (A2A) in detail

### 4.1 AgentExecutor

The single interface an implementer satisfies is `a2asrv.AgentExecutor`
(`Execute` / `Cancel`), using Go 1.23+ iterators (`iter.Seq2[a2a.Event, error]`)
to *yield* events. `eldamoAgentExecutor` (`a2a.go`) routes inbound prompts by
keyword/prefix to `name-generate`, `neologism`, or `translate`, falling back to
the stateless `echo` diagnostic reply when no skill keyword matches.

### 4.2 Skills

A2A `AgentSkill`s are **declarative metadata** advertised in the AgentCard; the
SDK does not dispatch by skill — routing is the executor's job. Three Go skill
executors map directly onto A2A skills:

| Go skill executor (`internal/skills/`) | A2A skill ID | Execution model |
| :--- | :--- | :--- |
| `internal/skills/name_generate.go` | `name-generate` | Deterministic Go over the lexicon; no LLM dependency |
| `internal/skills/neologism.go` | `neologism` | LLM-backed (streaming, two artifacts: Practical + Poetic Path) |
| `internal/skills/translate.go` | `translate` | LLM-backed (streaming) |

`neologism` and `translate` self-hide on the public AgentCard when no LLM
backend is configured, while `name-generate` and `echo` are always visible.
LLM backend is selected at startup via env vars — see
[DEVELOPMENT.md](DEVELOPMENT.md) for the precedence rules (`LOCAL_LLM_BASE_URL`
takes priority over `GEMINI_TRANSLATE_MODEL`).

### 4.3 Transport choice: JSON-RPC

`/a2a` uses `a2asrv.NewJSONRPCHandler` — a single POST endpoint that namespaces
cleanly under a path prefix and uses SSE for streaming methods (`X-Accel-Buffering: no`
defeats Cloud Run/GFE buffering). REST was avoided because its internal
`/v1/...` routes want a root mount; gRPC was avoided because it needs a
separate listener and cannot serve the well-known card.

### 4.4 Task store

In production (when `firestoreClient != nil`), `/a2a` uses the **Firestore-backed
`FirestoreTaskStore`** (`taskstore_firestore.go`, `a2a_tasks` collection in
`mithlond-services`, 7-day TTL on `expiresAt`, optimistic concurrency control,
and per-user `List` isolation). When running locally without Firestore
credentials (`AUTH_BYPASS=true`), it falls back to the SDK's in-memory store.

---

## 5. Phased roadmap

Tracked as `bd` issues under the **A2A exposure** epic (`bd list`).

| Phase | Goal | Status |
| :--- | :--- | :--- |
| **1. Wiring spike** | Mount A2A JSON-RPC + AgentCard behind `oauthMiddleware`; echo executor; verify with `a2acli` | ✅ Done |
| **2. Claims + scope gating** | Stash claims in context; `CallInterceptor` for `User`/scopes; wire MCP `gate()` | ✅ Done |
| **3. First real skill** | `name-generate` (deterministic) over the lexicon, streaming progress | ✅ Done |
| **4. AgentCard security + scopes** | `OAuth2SecurityScheme` in card; new scopes in `eldamo-admin` | ✅ Done |
| **5. Production hardening** | Firestore `taskstore`, conformance tests, deploy/env, docs | ✅ Done |

Local LLM support (Gemma 4 via llama.cpp / mlx_lm.server) and per-call
token/cost tracking are tracked separately under epic `eldamo-server-hk1`
(`bd show eldamo-server-hk1`).

---

## 6. Regenerating diagrams

Diagrams are authored in Graphviz DOT and rendered to WebP:

```bash
cd docs
dot -Tpng -Gdpi=144 dual-protocol-architecture.dot -o /tmp/dpa.png
cwebp -q 90 /tmp/dpa.png -o dual-protocol-architecture.webp
```

Requires `graphviz` (`dot`) and `cwebp` (from `webp`), both installable via
Homebrew: `brew install graphviz webp`.
