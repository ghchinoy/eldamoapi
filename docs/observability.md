# Cloud Observability Dashboard & Query Guide

`eldamo-server` emits structured Cloud Logging JSON (`severity`, `message`, `logging.googleapis.com/trace`, `remoteIP`) via `github.com/ghchinoy/mcpkit/telemetry` and ships an idempotent [`scripts/observability.sh`](../scripts/observability.sh) bootstrap script that creates **6 low-cardinality Cloud Logging counter metrics** and a **3-row Cloud Monitoring dashboard** (`Eldamo MCP & A2A (<service>)`).

To keep log noise and Cloud Logging costs low in stateless Streamable HTTP mode, `mcp.ServerOptions.Logger` uses `telemetry.StatelessServerLogger(slog.Default())` (`mcpkit v0.2.1`, `slog.LevelWarn`) to suppress ephemeral `server session connected` / `disconnected` `INFO` lines on every POST while canonical `mcp_request_completed` (with `client_name`, `client_version`, and `duration_us`) and `a2a_skill_completed` events emit at `INFO`.

```bash
./scripts/observability.sh --dry-run
./scripts/observability.sh
```

---

## 1. Cardinality & User Attribution Model

To keep Cloud Monitoring costs near `$0` and avoid metric cardinality blow-ups:

* **Bounded labels go in Cloud Logging counter metrics (Row 2):** `tool`, `method`, `resource` (`skill://` only — 6 embedded files), `skill`, `backend`, `transport`, `protocol_version`, `ok`, `event`, `reason`, `bucket`, HTTP `status`.
* **High-cardinality user/client fields stay in structured logs (Row 3 & Log Analytics):** `jsonPayload.sub` (Firebase UID), `jsonPayload.client_id` (CIMD URL or DCR client ID), `jsonPayload.client_name` / `jsonPayload.client_version` (from MCP `clientInfo` or sanitized `User-Agent` product fallback), `jsonPayload.remoteIP` (extracted right-to-left via `TRUSTED_PROXY_HOPS=1`), `jsonPayload.duration_ms`, `jsonPayload.duration_us`, `jsonPayload.cost_usd`, and `trace` (`projects/<project>/traces/<id>`).

Every completed MCP call emits a single canonical `jsonPayload.event="mcp_request_completed"` record:

```json
{
  "event": "mcp_request_completed",
  "message": "mcp request completed",
  "method": "tools/call",
  "tool": "enquire_lexicon",
  "sub": "uoKAVwcQpwXDyP0KOyWog3snAd23",
  "client_id": "https://www.mithlond.com/metadata.json",
  "client_name": "opencode",
  "client_version": "1.2.3",
  "remoteIP": "216.110.162.123",
  "path": "/sse",
  "transport": "streamable-http",
  "protocol_version": "2026-07-28",
  "duration_ms": 6,
  "duration_us": 6120,
  "ok": true,
  "is_error": false
}
```

---

## 2. Dashboard Widget Guide

### Row 1 — Cloud Run Infrastructure & Memory Health (built-in, free)
1. **Cloud Run Request Count (by status class):** HTTP `2xx` / `4xx` / `5xx` rate. Background `401` probes from logged-out MCP clients appear under `4xx`.
2. **Cloud Run Request Latency (p50 / p95):** Normal in-memory lexicon lookups complete in **< 50 ms** (up to ~500 ms during 30–50× parallel bursts); `render_elvish_audio` TTS calls take ~15–25 s.
3. **Container Memory Utilization (p50 / p95 vs `512Mi`):** Includes a red threshold line at **85%** (`GOMEMLIMIT=440MiB` ≈ 86% of `512Mi`) to spot heap growth before an OOM kill.
4. **Container Instance Count (active vs idle):** Shows scale-to-zero behavior and confirms single-instance stability (`--max-instances 1`).

### Row 2 — MCP Protocol, Skills, A2A, OAuth & Guardrails (6 log-based counter metrics)
> **Note:** Cloud Logging counter metrics begin accumulating **from the moment `./scripts/observability.sh` creates them**. Historical events remain queryable in Row 3 Logs Panels and `gcloud logging read`.

5. **MCP Tool Calls (`eldamo_mcp_tool_calls`):** Stacked bar by `tool` and `ok` (`enquire_lexicon`, `get_word_details`, `get_derivations`, `get_root_anchors`, `get_etymology_graph`, `render_elvish_audio`).
6. **MCP Methods (`eldamo_mcp_methods`):** Stacked bar by JSON-RPC `method` (`tools/call`, `skills/list`, `resources/read`, `prompts/get`, etc.) and `protocol_version`.
7. **OAuth & DCR Activity (`eldamo_oauth_flows`):** Counts requests to `/api/oauth/token`, `/api/oauth/authorize-callback`, and `/api/oauth/register` by HTTP status.
8. **Security & Guardrail Events (`eldamo_security_events`):** Counts structured `rate_limited` (`429`, by bucket `dcr`/`oauth`/`mcp`/`a2a`) and `oauth_rejected` (`invalid_token`, `audience_mismatch`, `insufficient_scope`). Should stay near **0** during healthy traffic.
9. **MCP Embedded Skill Reads (`eldamo_mcp_skill_reads`):** Counts `resources/read` requests for compile-time embedded `skill://` URIs (`SKILL.md`, `mithlond.gvpr`, `render.sh`) by `resource` and `ok`.
10. **A2A Skill Executions (`eldamo_a2a_skills`):** Counts structured `event="a2a_skill_completed"` runs (`name-generate`, `translate`, `neologism`) by `skill`, `backend` (`deterministic`, `vertex-gemini`, `llama.cpp`, `mlx`), and `ok`.

### Row 3 — Live User Attribution & Operational Logs Panels (free)
11. **MCP & A2A Calls — Users (`sub`), Clients, Tools/Skills, Resources & Latency:** Live stream of both `mcp_request_completed` and `a2a_skill_completed` events with trace correlation and token/cost fields.
12. **OAuth Logins, Token Exchanges & DCR:** Tracks user sign-ins, token refreshes, and new client registrations.
13. **Warnings, Rejections & System Errors (`severity >= WARNING`):** Surfaces OOMs, rate limits, auth rejections, and tool/skill errors in one panel.

---

## 3. Useful `gcloud logging read` Queries

### Per-user & per-client tool breakdown (recent traffic)
```bash
gcloud logging read \
  'resource.type="cloud_run_revision" AND resource.labels.service_name="eldamo-mcp-server" AND jsonPayload.event="mcp_request_completed"' \
  --project="testingproject-19c4c" \
  --limit=100 \
  --format='table(timestamp,jsonPayload.sub,jsonPayload.client_id,jsonPayload.method,jsonPayload.tool,jsonPayload.duration_ms,jsonPayload.ok,jsonPayload.remoteIP)'
```

### Security & guardrail rejections (`rate_limited` / `oauth_rejected`)
```bash
gcloud logging read \
  'resource.type="cloud_run_revision" AND resource.labels.service_name="eldamo-mcp-server" AND jsonPayload.event=("rate_limited" OR "oauth_rejected")' \
  --project="testingproject-19c4c" \
  --limit=50 \
  --format='table(timestamp,severity,jsonPayload.event,jsonPayload.bucket,jsonPayload.reason,jsonPayload.remoteIP,jsonPayload.path)'
```

### A2A skill usage, token burn & cost (`a2a_skill_completed`)
```bash
gcloud logging read \
  'resource.type="cloud_run_revision" AND resource.labels.service_name="eldamo-mcp-server" AND jsonPayload.event="a2a_skill_completed"' \
  --project="testingproject-19c4c" \
  --limit=50 \
  --format='table(timestamp,jsonPayload.sub,jsonPayload.skill,jsonPayload.backend,jsonPayload.model,jsonPayload.total_tokens,jsonPayload.cost_usd,jsonPayload.duration_ms,jsonPayload.ok)'
```

### Embedded skill reads (`skill://`)
```bash
gcloud logging read \
  'resource.type="cloud_run_revision" AND resource.labels.service_name="eldamo-mcp-server" AND jsonPayload.event="mcp_request_completed" AND jsonPayload.resource:"skill://"' \
  --project="testingproject-19c4c" \
  --limit=50 \
  --format='table(timestamp,jsonPayload.sub,jsonPayload.client_id,jsonPayload.resource,jsonPayload.duration_ms,jsonPayload.ok)'
```

### Stuck 409 `GET /sse` cadence check (`eldamo-server-3b2.7`)
```bash
gcloud logging read \
  'resource.type="cloud_run_revision" AND resource.labels.service_name="eldamo-mcp-server" AND httpRequest.requestUrl:"/sse" AND httpRequest.status=409' \
  --project="testingproject-19c4c" \
  --limit=50 \
  --format='table(timestamp,httpRequest.requestMethod,httpRequest.status,httpRequest.userAgent,httpRequest.remoteIp)'
```
