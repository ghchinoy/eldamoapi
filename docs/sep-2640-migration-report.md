# SEP-2640 Migration Report: Converting Eldamo from MCP Prompts to MCP Skills (`mcpkit/skills v0.2.0`)

Empirical before/after migration record for **`eldamo-server-wuj`** and **`eldamo-server-8o9`**, supporting the companion `ghc.wtf` article *"Converting from MCP Prompts to MCP Skills with mcpkit"*.

---

## 1. Executive Summary

- **Implementation commit:** `dfda62b` (`dfda62b45f4f2b166008aaac7594aa21d0793ff5`)
- **Module:** `github.com/ghchinoy/mcpkit/skills` (`v0.2.0`, MCP `2026-07-28`, `io.modelcontextprotocol/skills` with `directoryRead: true`)
- **Discovery payload reduction:** A client discovering all 4 Eldamo skills via `skills/list` transfers **3,356 bytes** (verbatim YAML frontmatter + SHA-256 digests + byte sizes for all 6 embedded files), compared to **34,898 bytes** for `prompts/list` + eagerly fetching all 4 `prompts/get` bodies (**90.4% smaller** discovery payload, **89.6% smaller** than the 32,133 bytes of `prompts/get` responses alone).
- **New remote capability unlocked:** Remote MCP clients can now browse and fetch digest-verified supporting files (`skill://etymology-diagram/scripts/mithlond.gvpr` [9,220 B] and `skill://etymology-diagram/scripts/render.sh` [3,571 B]) directly over MCP `resources/directory/read` and `resources/read` — previously impossible via `prompts/get`.
- **Single source of truth:** One `//go:embed skills` filesystem and one `*mcpskills.Registry` in [skill_embed.go](../skill_embed.go) now feed all four surfaces:
  1. MCP SEP-2640 (`skills/list`, `skills/get`, `resources/directory/read`, `skill://` `resources/read`)
  2. Backwards-compatible MCP `prompts/get` wrappers ([main.go](../main.go))
  3. A2A Vertex AI Gemini / local Gemma system instructions ([a2a.go](../a2a.go))
  4. Agent Plugin v1.0.0 packaging ([plugin.json](../plugin.json) + `skills/`)

---

## 2. Before vs. After Wire Payload Measurements (JSON-RPC Data Frames)

All measurements are exact UTF-8 byte lengths of the JSON-RPC `data:` payload returned over Streamable HTTP `POST /mcp` (`MCP-Protocol-Version: 2026-07-28`).

### 2.1 Before — Prompts-Only Baseline (Live Revision `eldamo-mcp-server-00055-l52`, Commit `004cfa2`)

| RPC Method & Target | Wire JSON Size (bytes) | Raw Prompt Text (bytes) | Supporting Scripts Accessible? |
| :--- | ---: | ---: | :--- |
| `prompts/list` (4 prompts) | 2,765 | — | No |
| `prompts/get` (`tolkien-translation`, sample args) | 4,609 | 3,581 | No |
| `prompts/get` (`neologism-builder`, sample args) | 11,712 | 10,625 | No |
| `prompts/get` (`tolkien-name-generator`, sample args) | 5,203 | 4,248 | No |
| `prompts/get` (`etymology-diagram`, sample args) | 10,609 | 9,419 | No (`mithlond.gvpr` + `render.sh` unreachable) |
| **Combined `prompts/get` (all 4 skills)** | **32,133** | **27,873** | **0 / 12,791 B** |
| **Combined `prompts/list` + all 4 `prompts/get`** | **34,898** | **27,873** | **0 / 12,791 B** |

### 2.2 After — SEP-2640 `mcpkit/skills v0.2.0` (Commit `dfda62b`)

| RPC Method & Target | Wire JSON Size (bytes) | Raw File Size (bytes) | Cache Hint (`SEP-2549`) |
| :--- | ---: | ---: | :--- |
| `skills/list` (all 4 skills: frontmatter + SHA-256 manifests) | **3,356** | — | `ttlMs: 3600000`, `public` |
| `skills/get` (`skill://etymology-diagram/SKILL.md`) | **1,604** | — | `ttlMs: 3600000`, `public` |
| `resources/directory/read` (`skill://etymology-diagram`) | **1,258** | — | `ttlMs: 3600000`, `public` |
| `resources/directory/read` (`skill://etymology-diagram/scripts`) | **927** | — | `ttlMs: 3600000`, `public` |
| `resources/read` (`skill://etymology-diagram/SKILL.md`) | **10,536** | **9,354** | `ttlMs: 3600000`, `public` |
| `resources/read` (`skill://etymology-diagram/scripts/mithlond.gvpr`) | **10,912** | **9,220** | `ttlMs: 3600000`, `public` |
| `resources/read` (`skill://etymology-diagram/scripts/render.sh`) | **4,852** | **3,571** | `ttlMs: 3600000`, `public` |
| Legacy `prompts/list` (backwards-compatible wrapper) | **2,766** | — | `ttlMs: 300000`, `public` |

### 2.3 `resources/directory/read` Outputs

**`skill://etymology-diagram`** (`1,258` wire bytes):
```json
{
  "ttlMs": 3600000,
  "cacheScope": "public",
  "resultType": "complete",
  "resources": [
    {
      "description": "Build combined diachronic etymological DAG and synchronic morphological word-formation diagrams for Tolkien Elvish words, names, and neologisms using Eldamo MCP tools and semantic Graphviz DOT with the bundled Mithlond theme. Use when visualizing how Quenya or Sindarin words descend from Primitive Elvish roots and compose via compounding or affixation.",
      "mimeType": "text/markdown",
      "name": "SKILL.md",
      "size": 9354,
      "uri": "skill://etymology-diagram/SKILL.md"
    },
    {
      "mimeType": "inode/directory",
      "name": "scripts",
      "uri": "skill://etymology-diagram/scripts"
    }
  ]
}
```

**`skill://etymology-diagram/scripts`** (`927` wire bytes):
```json
{
  "ttlMs": 3600000,
  "cacheScope": "public",
  "resultType": "complete",
  "resources": [
    {
      "mimeType": "text/plain",
      "name": "mithlond.gvpr",
      "size": 9220,
      "uri": "skill://etymology-diagram/scripts/mithlond.gvpr"
    },
    {
      "mimeType": "application/x-sh",
      "name": "render.sh",
      "size": 3571,
      "uri": "skill://etymology-diagram/scripts/render.sh"
    }
  ]
}
```

### 2.4 SHA-256 Digest & Byte-Size Verification (`etymology-diagram`)

Every file returned by `resources/read` matched its advertised `skills/get` `size` and `sha256:` digest bit-for-bit:

| Resource URI | Advertised Size | Returned Raw Bytes | Advertised & Computed SHA-256 Digest | Match |
| :--- | ---: | ---: | :--- | :---: |
| `skill://etymology-diagram/SKILL.md` | `9,354` | `9,354` | `sha256:2eb1f555f0149d2be984764d0737a3d2f9f1753d0d0cd39fc1bc2bc967420989` | ✅ |
| `skill://etymology-diagram/scripts/mithlond.gvpr` | `9,220` | `9,220` | `sha256:7590a883a6602f83142fd52af9cf7785fff21f40efcfe75bf64d17da50f9f7dc` | ✅ |
| `skill://etymology-diagram/scripts/render.sh` | `3,571` | `3,571` | `sha256:4ad3a18dedf2b9d3f22c9a44ec5d25d168b497bd13d97dad6e97e220df5b4484` | ✅ |

---

## 3. Code & Verification Delta

### Commit & Diff Stat (`eldamo-server-wuj`)

```text
commit dfda62b45f4f2b166008aaac7594aa21d0793ff5
feat(mcp,skills): serve embedded Agent Skills over SEP-2640 via mcpkit/skills v0.2.0

 a2a.go                  |   4 +-
 go.mod                  |   1 +
 main.go                 |  48 ++++++++---
 main_test.go            | 224 +++++++++++++++++++++++++++++++++++++++++++++++-
 plugin_manifest_test.go |  57 ++++++++++--
 skill_embed.go          |  76 ++++++++++++----
 6 files changed, 370 insertions(+), 40 deletions(-)
```

Production code diff (excluding tests and `go.mod`): **only 3 files (`skill_embed.go`, `main.go`, `a2a.go`) — 128 insertions, 28 deletions**.

### Verification Gates

| Gate | Before (`004cfa2`) | After (`dfda62b`) |
| :--- | :--- | :--- |
| `go test -race ./...` | `178 passed` (5 packages) | **`179 passed`** (5 packages, +`TestSEP2640SkillsExtension`) |
| `golangci-lint run ./...` | `0 issues` | **`0 issues`** |
| `govulncheck` (Sym / Pkg / Mod) | `0 / 0 / 0` | **`0 / 0 / 0`** |
| `go mod verify` | `all modules verified` | **`all modules verified`** |

---

## 4. Structured Telemetry Proof

Because `mcpkit/skills` registers its custom methods via `mcp.AddReceivingCustomMethod`, `telemetry.MCPTelemetryMiddleware` automatically captures `skills/list`, `skills/get`, and `resources/directory/read` as canonical `mcp_request_completed` Cloud Logging JSON records with zero extra middleware.

Redacted Cloud Logging JSON sample emitted for `method="skills/list"` (`K_SERVICE=eldamo-mcp-server`, `TRUSTED_PROXY_HOPS=1`):

```json
{
  "time": "2026-12-24T00:18:07.084077-07:00",
  "severity": "INFO",
  "message": "mcp request completed",
  "remoteIP": "198.51.100.42",
  "path": "/mcp",
  "logging.googleapis.com/trace": "projects/<GCP_PROJECT>/traces/abcdef0123456789abcdef0123456789",
  "sub": "<REDACTED_UID>",
  "event": "mcp_request_completed",
  "method": "skills/list",
  "transport": "streamable-http",
  "duration_ms": 0,
  "is_error": false,
  "ok": true,
  "protocol_version": "2026-07-28"
}
```

Our existing Cloud Logging counter metric `eldamo_mcp_methods` (filtered on `jsonPayload.event="mcp_request_completed"`, labeled by `jsonPayload.method`) automatically tracks SEP-2640 adoption alongside `tools/call` and `prompts/get` on the existing Cloud Monitoring dashboard.

---

## 5. Honest Field Notes & Migration Friction

1. **`resources/list` count increases by the embedded skill file count (`2 → 8`):**
   `TestIntegrationServer` in `main_test.go` immediately failed with `Expected 2 resources, got 8`. Because `Registry.Attach` registers every embedded skill file as a standard MCP resource so clients can call `resources/read`, our static resource list grew from 2 (`eldamo://agent-card`, `eldamo://lexicon/stats`) to 8 (+4 `SKILL.md` + `mithlond.gvpr` + `render.sh`). Any server with strict `ListResources` count assertions should expect that delta.
2. **MCP `2026-07-28` requires `Mcp-Name` header on `resources/read` and `prompts/get`:**
   When testing raw HTTP `POST /mcp` with `MCP-Protocol-Version: 2026-07-28`, `go-sdk v1.9.1` rejects both `prompts/get` and `resources/read` with JSON-RPC error `-32020` (`missing required Mcp-Name header`) unless `Mcp-Name` is set to the prompt name or resource URI. Custom SEP-2640 methods (`skills/list`, `skills/get`, `resources/directory/read`) only require `Mcp-Method`.
3. **Package-name collision with `internal/skills`:**
   `eldamo-server` already had an internal A2A package `github.com/ghchinoy/eldamoapi/internal/skills` imported as `skills` in `a2a.go`. Importing `github.com/ghchinoy/mcpkit/skills` as `mcpskills` avoided any symbol collision cleanly.
4. **Indirect `go.yaml.in/yaml/v3` re-added by `go mod tidy`:**
   Even though `go.mod` was already on `github.com/ghchinoy/mcpkit v0.2.0` prior to `eldamo-server-wuj`, importing the `mcpkit/skills` subpackage for the first time required running `go mod tidy` to add `go.yaml.in/yaml/v3 v3.0.6` (`// indirect`) for YAML frontmatter parsing.
5. **`SetCacheable` policy vs. `skills.Options.CacheTTLMs`:**
   `main.go`'s `setEldamoCacheablePolicy` previously routed all non-`ReadResourceParams` requests into a `default:` 5-minute TTL bucket (`eldamoListCacheTTLMs`). Explicitly matching `*mcpskills.ListSkillsParams`, `*mcpskills.GetSkillParams`, `*mcpskills.ReadResourceDirectoryParams`, and `mcpskills.IsSkillResourceURI(p.URI)` ensures all compile-time embedded skill catalog and file reads consistently advertise the 1-hour public TTL (`3600000 ms`).
6. **Zero frontmatter rewrites needed:**
   All four `skills/*/SKILL.md` files already matched their directory basenames (`name:` == dirname) and carried non-empty `description:` fields, so `mcpskills.Load` succeeded on the first attempt with zero edits to the skill markdown files (including verbatim JSON passthrough of the extra `compatibility:` field on `tolkien-translation` and `tolkien-name-generator`).
