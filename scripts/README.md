# Scripts Directory

Operational scripts for deploying, verifying, monitoring, and maintaining the **Eldamo MCP & A2A Server**.

## Operational Scripts

| Script | Purpose | Usage |
| :--- | :--- | :--- |
| **`deploy.sh`** | Builds and deploys the container to Cloud Run (`512Mi`, `GOMEMLIMIT=440MiB`, `TRUSTED_PROXY_HOPS=1`, `CLOUD_TRACE_PROJECT`), ensures the minimal `eldamo-mcp-runner` service account (`roles/datastore.user` + `roles/aiplatform.user`), and configures Firestore TTL policies. Supports `--no-traffic` for staged rollouts. | `./scripts/deploy.sh [--no-traffic]` |
| **`post-deploy-test.sh`** | Runs post-deployment smoke tests against the live Cloud Run service: RFC 8414 & RFC 9728 discovery, unauthenticated `401` checks on `/mcp` and `/sse`, and an authenticated SSE check using a fresh `cmd/eldamo-admin` token. | `./scripts/post-deploy-test.sh` |
| **`observability.sh`** | Idempotently provisions the 4 low-cardinality Cloud Logging counter metrics (`eldamo_mcp_tool_calls`, `eldamo_mcp_methods`, `eldamo_oauth_flows`, `eldamo_security_events`) and the 3-row Cloud Monitoring dashboard. See [docs/observability.md](../docs/observability.md). | `./scripts/observability.sh` |
| **`check-eldamo-upstream.sh`** | Compares the embedded `data/manifest.json` against the latest upstream release/tag on `pfstrack/eldamo` and reports whether a lexicon bundle upgrade is available. Also wired to `make check-eldamo`. | `make check-eldamo` |
| **`install.sh`** | Downloads and installs the latest prebuilt `eldamoapi` release binary from GitHub Releases to `/usr/local/bin`. | `curl -sL https://raw.githubusercontent.com/ghchinoy/eldamoapi/main/scripts/install.sh \| bash` |

---

## Legacy XML Schema Utilities

Historical utilities retained from early Eldamo XML schema exploration (not used by the modern Go `xml-to-jsonl` pipeline or server runtime):

* **`getTools`** — Downloads external Java/XSL schema utilities (`saxon`, `trang`, `xs3p`) into a local `tools/` directory.
* **`generateHtmlFromXml`** — Generates HTML schema documentation from `eldamo-data.xml` using XSLT (`generateHtmlFromXml -s` downloads the XML file).
* **`screenshot_getTools_generateHtmlFromXml.png`** — Historical screenshot of the legacy XML utility output.
