#!/usr/bin/env bash
# Provisions low-cardinality Cloud Logging metrics and a Cloud Monitoring
# dashboard for Eldamo MCP & A2A Server. Idempotent: re-running updates
# existing metrics and the dashboard in place.
set -euo pipefail

usage() {
  cat <<'USAGE'
Usage: ./scripts/observability.sh [options]

  --env-file FILE           Load defaults from an env file (default: ./.env if present).
                            Precedence: CLI flags > shell env > env file > script defaults.
  --project ID              Google Cloud project (env GCP_PROJECT, or gcloud default)
  --service NAME            Cloud Run service name (env SERVICE_NAME, default eldamo-mcp-server)
  --metric-prefix PREFIX    Prefix for log-based metric names (default eldamo)
  --dry-run                 Print the plan and generated configs without mutating GCP
  -h, --help                Show this help

Creates/updates 6 low-cardinality log-based counter metrics:
  - <prefix>_mcp_tool_calls    (labels: tool, transport, ok)
  - <prefix>_mcp_methods       (labels: method, transport, protocol_version)
  - <prefix>_mcp_skill_reads   (labels: resource, ok)
  - <prefix>_a2a_skills        (labels: skill, backend, ok)
  - <prefix>_oauth_flows       (labels: status, method)
  - <prefix>_security_events   (labels: event, reason, bucket)

and a 3-row Cloud Monitoring dashboard ("Eldamo MCP & A2A (<service>)")
combining Cloud Run traffic/latency/memory/instances, MCP/OAuth/guardrail
charts, and embedded Cloud Logging Logs Panels for per-user (sub) and
per-client (client_id) traffic inspection.
USAGE
}

die() { echo "error: $*" >&2; exit 1; }

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ENV_FILE=""
ARGS=("$@")
for ((i = 0; i < ${#ARGS[@]}; i++)); do
  if [[ "${ARGS[$i]}" == "--env-file" && $((i + 1)) -lt ${#ARGS[@]} ]]; then
    ENV_FILE="${ARGS[$((i + 1))]}"
  fi
done
if [[ -z "$ENV_FILE" && -f "${REPO_ROOT}/.env" ]]; then
  ENV_FILE="${REPO_ROOT}/.env"
fi

load_env_file() {
  local file="$1" line key val
  [[ -f "$file" ]] || die "env file not found: $file"
  while IFS= read -r line || [[ -n "$line" ]]; do
    line="${line#"${line%%[![:space:]]*}"}"
    [[ -z "$line" || "$line" == \#* ]] && continue
    [[ "$line" == *=* ]] || continue
    key="${line%%=*}"
    val="${line#*=}"
    key="${key%"${key##*[![:space:]]}"}"
    [[ "$key" =~ ^[A-Z_][A-Z0-9_]*$ ]] || continue
    val="${val#"${val%%[![:space:]]*}"}"
    val="${val%"${val##*[![:space:]]}"}"
    if [[ ( "$val" == \"*\" && "$val" == *\" ) || ( "$val" == \'*\' && "$val" == *\' ) ]]; then
      val="${val:1:${#val}-2}"
    fi
    if [[ -z "${!key+x}" ]]; then
      export "${key}=${val}"
    fi
  done < "$file"
}

[[ -n "$ENV_FILE" ]] && load_env_file "$ENV_FILE"

PROJECT="${GCP_PROJECT:-${GOOGLE_CLOUD_PROJECT:-testingproject-19c4c}}"
SERVICE="${SERVICE_NAME:-eldamo-mcp-server}"
METRIC_PREFIX="${OBSERVABILITY_METRIC_PREFIX:-eldamo}"
DRY_RUN=false

while [[ $# -gt 0 ]]; do
  case "$1" in
    --env-file) shift 2 ;;
    --project) PROJECT="${2:?}"; shift 2 ;;
    --service) SERVICE="${2:?}"; shift 2 ;;
    --metric-prefix) METRIC_PREFIX="${2:?}"; shift 2 ;;
    --dry-run) DRY_RUN=true; shift ;;
    -h|--help) usage; exit 0 ;;
    *) die "unknown option: $1 (try --help)" ;;
  esac
done

command -v gcloud >/dev/null || die "gcloud CLI is required"
if [[ -z "$PROJECT" ]]; then
  PROJECT="$(gcloud config get-value project 2>/dev/null || true)"
fi
[[ -n "$PROJECT" && "$PROJECT" != "(unset)" ]] || die "set --project or GCP_PROJECT"
[[ "$SERVICE" =~ ^[a-z0-9-]+$ ]] || die "invalid --service '${SERVICE}'"
[[ "$METRIC_PREFIX" =~ ^[a-z][a-z0-9_]*$ ]] || die "invalid --metric-prefix '${METRIC_PREFIX}'"

M_TOOLS="${METRIC_PREFIX}_mcp_tool_calls"
M_METHODS="${METRIC_PREFIX}_mcp_methods"
M_SKILL_READS="${METRIC_PREFIX}_mcp_skill_reads"
M_A2A_SKILLS="${METRIC_PREFIX}_a2a_skills"
M_OAUTH="${METRIC_PREFIX}_oauth_flows"
M_SECURITY="${METRIC_PREFIX}_security_events"
DASHBOARD_TITLE="Eldamo MCP & A2A (${SERVICE})"

TMPDIR_OBS="$(mktemp -d)"
trap 'rm -rf "$TMPDIR_OBS"' EXIT

BASE_FILTER='resource.type=\"cloud_run_revision\" AND resource.labels.service_name=\"'"${SERVICE}"'\"'

cat > "${TMPDIR_OBS}/${M_TOOLS}.json" <<EOF
{
  "name": "${M_TOOLS}",
  "description": "Completed MCP tools/call invocations emitted by mcpkit/telemetry (low-cardinality labels: tool, transport, ok).",
  "filter": "${BASE_FILTER} AND jsonPayload.event=\"mcp_request_completed\" AND jsonPayload.method=\"tools/call\"",
  "metricDescriptor": {
    "metricKind": "DELTA",
    "valueType": "INT64",
    "labels": [
      {
        "key": "tool",
        "valueType": "STRING",
        "description": "MCP tool name"
      },
      {
        "key": "transport",
        "valueType": "STRING",
        "description": "MCP transport (streamable-http or sse)"
      },
      {
        "key": "ok",
        "valueType": "STRING",
        "description": "Execution success (true or false)"
      }
    ]
  },
  "labelExtractors": {
    "tool": "EXTRACT(jsonPayload.tool)",
    "transport": "EXTRACT(jsonPayload.transport)",
    "ok": "EXTRACT(jsonPayload.ok)"
  }
}
EOF

cat > "${TMPDIR_OBS}/${M_METHODS}.json" <<EOF
{
  "name": "${M_METHODS}",
  "description": "Completed MCP JSON-RPC methods across Streamable HTTP and legacy SSE (labels: method, transport, protocol_version).",
  "filter": "${BASE_FILTER} AND jsonPayload.event=\"mcp_request_completed\"",
  "metricDescriptor": {
    "metricKind": "DELTA",
    "valueType": "INT64",
    "labels": [
      {
        "key": "method",
        "valueType": "STRING",
        "description": "MCP JSON-RPC method"
      },
      {
        "key": "transport",
        "valueType": "STRING",
        "description": "MCP transport (streamable-http or sse)"
      },
      {
        "key": "protocol_version",
        "valueType": "STRING",
        "description": "Negotiated MCP-Protocol-Version header"
      }
    ]
  },
  "labelExtractors": {
    "method": "EXTRACT(jsonPayload.method)",
    "transport": "EXTRACT(jsonPayload.transport)",
    "protocol_version": "EXTRACT(jsonPayload.protocol_version)"
  }
}
EOF

cat > "${TMPDIR_OBS}/${M_SKILL_READS}.json" <<EOF
{
  "name": "${M_SKILL_READS}",
  "description": "MCP resources/read requests for compile-time embedded skill:// URIs (low-cardinality labels: resource, ok).",
  "filter": "${BASE_FILTER} AND jsonPayload.event=\"mcp_request_completed\" AND jsonPayload.method=\"resources/read\" AND jsonPayload.resource:\"skill://\"",
  "metricDescriptor": {
    "metricKind": "DELTA",
    "valueType": "INT64",
    "labels": [
      {
        "key": "resource",
        "valueType": "STRING",
        "description": "Embedded skill:// resource URI"
      },
      {
        "key": "ok",
        "valueType": "STRING",
        "description": "Execution success (true or false)"
      }
    ]
  },
  "labelExtractors": {
    "resource": "EXTRACT(jsonPayload.resource)",
    "ok": "EXTRACT(jsonPayload.ok)"
  }
}
EOF

cat > "${TMPDIR_OBS}/${M_A2A_SKILLS}.json" <<EOF
{
  "name": "${M_A2A_SKILLS}",
  "description": "Completed A2A skill executions emitted by internal/skills.LogUsage (low-cardinality labels: skill, backend, ok).",
  "filter": "${BASE_FILTER} AND jsonPayload.event=\"a2a_skill_completed\"",
  "metricDescriptor": {
    "metricKind": "DELTA",
    "valueType": "INT64",
    "labels": [
      {
        "key": "skill",
        "valueType": "STRING",
        "description": "A2A skill ID (name-generate, translate, neologism)"
      },
      {
        "key": "backend",
        "valueType": "STRING",
        "description": "Execution backend (deterministic, vertex-gemini, llama.cpp, mlx)"
      },
      {
        "key": "ok",
        "valueType": "STRING",
        "description": "Execution success (true or false)"
      }
    ]
  },
  "labelExtractors": {
    "skill": "EXTRACT(jsonPayload.skill)",
    "backend": "EXTRACT(jsonPayload.backend)",
    "ok": "EXTRACT(jsonPayload.ok)"
  }
}
EOF

cat > "${TMPDIR_OBS}/${M_OAUTH}.json" <<EOF
{
  "name": "${M_OAUTH}",
  "description": "OAuth 2.1 token exchanges, authorize callbacks, and RFC 7591 DCR requests (labels: status, method).",
  "filter": "${BASE_FILTER} AND (httpRequest.requestUrl:\"/api/oauth/token\" OR httpRequest.requestUrl:\"/api/oauth/register\" OR httpRequest.requestUrl:\"/api/oauth/authorize-callback\")",
  "metricDescriptor": {
    "metricKind": "DELTA",
    "valueType": "INT64",
    "labels": [
      {
        "key": "status",
        "valueType": "STRING",
        "description": "HTTP status code"
      },
      {
        "key": "method",
        "valueType": "STRING",
        "description": "HTTP method"
      }
    ]
  },
  "labelExtractors": {
    "status": "EXTRACT(httpRequest.status)",
    "method": "EXTRACT(httpRequest.requestMethod)"
  }
}
EOF

cat > "${TMPDIR_OBS}/${M_SECURITY}.json" <<EOF
{
  "name": "${M_SECURITY}",
  "description": "Structured security and guardrail rejections (rate_limited and oauth_rejected).",
  "filter": "${BASE_FILTER} AND jsonPayload.event=(\"rate_limited\" OR \"oauth_rejected\")",
  "metricDescriptor": {
    "metricKind": "DELTA",
    "valueType": "INT64",
    "labels": [
      {
        "key": "event",
        "valueType": "STRING",
        "description": "Security event type (rate_limited or oauth_rejected)"
      },
      {
        "key": "reason",
        "valueType": "STRING",
        "description": "OAuth rejection reason when applicable"
      },
      {
        "key": "bucket",
        "valueType": "STRING",
        "description": "Rate-limiter bucket (dcr, oauth, mcp, a2a)"
      }
    ]
  },
  "labelExtractors": {
    "event": "EXTRACT(jsonPayload.event)",
    "reason": "EXTRACT(jsonPayload.reason)",
    "bucket": "EXTRACT(jsonPayload.bucket)"
  }
}
EOF

write_dashboard_json() {
  local out="$1" etag="${2:-}" etag_field=""
  if [[ -n "$etag" ]]; then
    etag_field="\"etag\": \"${etag}\","
  fi
  cat > "$out" <<EOF
{
  "displayName": "${DASHBOARD_TITLE}",
  ${etag_field}
  "mosaicLayout": {
    "columns": 12,
    "tiles": [
      {
        "xPos": 0,
        "yPos": 0,
        "width": 12,
        "height": 2,
        "widget": {
          "title": "Eldamo MCP & A2A Observability Guide",
          "text": {
            "content": "**Row 1:** Built-in Cloud Run infrastructure metrics (status classes, p50/p95 latency, memory vs \`512Mi\` / \`GOMEMLIMIT=440MiB\`, active instances). **Row 2:** 6 low-cardinality log-based counter metrics (\`mcp_tool_calls\`, \`mcp_methods\`, \`mcp_skill_reads\`, \`a2a_skills\`, \`oauth_flows\`, \`security_events\`). **Row 3:** Embedded Cloud Logging panels surfacing high-cardinality \`jsonPayload.sub\` (user UID), \`client_id\`, \`remoteIP\`, \`duration_ms\`, \`cost_usd\`, and Cloud Trace links without exploding metric cardinality. Full query guide: [docs/observability.md](https://github.com/ghchinoy/eldamoapi/blob/main/docs/observability.md)",
            "format": "MARKDOWN"
          }
        }
      },
      {
        "xPos": 0,
        "yPos": 2,
        "width": 6,
        "height": 4,
        "widget": {
          "title": "Cloud Run Request Count (by status class)",
          "xyChart": {
            "dataSets": [
              {
                "plotType": "STACKED_BAR",
                "legendTemplate": "\${metric.labels.response_code_class}",
                "timeSeriesQuery": {
                  "timeSeriesFilter": {
                    "filter": "metric.type=\"run.googleapis.com/request_count\" resource.type=\"cloud_run_revision\" resource.label.\"service_name\"=\"${SERVICE}\"",
                    "aggregation": {
                      "alignmentPeriod": "60s",
                      "perSeriesAligner": "ALIGN_RATE",
                      "crossSeriesReducer": "REDUCE_SUM",
                      "groupByFields": ["metric.label.response_code_class"]
                    }
                  }
                }
              }
            ],
            "yAxis": { "label": "req/s", "scale": "LINEAR" }
          }
        }
      },
      {
        "xPos": 6,
        "yPos": 2,
        "width": 6,
        "height": 4,
        "widget": {
          "title": "Cloud Run Request Latency (p50 / p95)",
          "xyChart": {
            "dataSets": [
              {
                "plotType": "LINE",
                "legendTemplate": "p50",
                "timeSeriesQuery": {
                  "timeSeriesFilter": {
                    "filter": "metric.type=\"run.googleapis.com/request_latencies\" resource.type=\"cloud_run_revision\" resource.label.\"service_name\"=\"${SERVICE}\"",
                    "aggregation": {
                      "alignmentPeriod": "60s",
                      "perSeriesAligner": "ALIGN_DELTA",
                      "crossSeriesReducer": "REDUCE_PERCENTILE_50"
                    }
                  }
                }
              },
              {
                "plotType": "LINE",
                "legendTemplate": "p95",
                "timeSeriesQuery": {
                  "timeSeriesFilter": {
                    "filter": "metric.type=\"run.googleapis.com/request_latencies\" resource.type=\"cloud_run_revision\" resource.label.\"service_name\"=\"${SERVICE}\"",
                    "aggregation": {
                      "alignmentPeriod": "60s",
                      "perSeriesAligner": "ALIGN_DELTA",
                      "crossSeriesReducer": "REDUCE_PERCENTILE_95"
                    }
                  }
                }
              }
            ],
            "yAxis": { "label": "ms", "scale": "LINEAR" }
          }
        }
      },
      {
        "xPos": 0,
        "yPos": 6,
        "width": 6,
        "height": 4,
        "widget": {
          "title": "Container Memory Utilization (p50 / p95 vs 512Mi)",
          "xyChart": {
            "dataSets": [
              {
                "plotType": "LINE",
                "legendTemplate": "p50",
                "timeSeriesQuery": {
                  "timeSeriesFilter": {
                    "filter": "metric.type=\"run.googleapis.com/container/memory/utilizations\" resource.type=\"cloud_run_revision\" resource.label.\"service_name\"=\"${SERVICE}\"",
                    "aggregation": {
                      "alignmentPeriod": "60s",
                      "perSeriesAligner": "ALIGN_PERCENTILE_50",
                      "crossSeriesReducer": "REDUCE_MEAN"
                    }
                  }
                }
              },
              {
                "plotType": "LINE",
                "legendTemplate": "p95",
                "timeSeriesQuery": {
                  "timeSeriesFilter": {
                    "filter": "metric.type=\"run.googleapis.com/container/memory/utilizations\" resource.type=\"cloud_run_revision\" resource.label.\"service_name\"=\"${SERVICE}\"",
                    "aggregation": {
                      "alignmentPeriod": "60s",
                      "perSeriesAligner": "ALIGN_PERCENTILE_95",
                      "crossSeriesReducer": "REDUCE_MAX"
                    }
                  }
                }
              }
            ],
            "thresholds": [
              { "value": 0.85, "label": "GOMEMLIMIT (~86%)" }
            ],
            "yAxis": { "label": "fraction", "scale": "LINEAR" }
          }
        }
      },
      {
        "xPos": 6,
        "yPos": 6,
        "width": 6,
        "height": 4,
        "widget": {
          "title": "Container Instance Count (active vs idle)",
          "xyChart": {
            "dataSets": [
              {
                "plotType": "STACKED_AREA",
                "legendTemplate": "\${metric.labels.state}",
                "timeSeriesQuery": {
                  "timeSeriesFilter": {
                    "filter": "metric.type=\"run.googleapis.com/container/instance_count\" resource.type=\"cloud_run_revision\" resource.label.\"service_name\"=\"${SERVICE}\"",
                    "aggregation": {
                      "alignmentPeriod": "60s",
                      "perSeriesAligner": "ALIGN_MAX",
                      "crossSeriesReducer": "REDUCE_SUM",
                      "groupByFields": ["metric.label.state"]
                    }
                  }
                }
              }
            ],
            "yAxis": { "label": "instances", "scale": "LINEAR" }
          }
        }
      },
      {
        "xPos": 0,
        "yPos": 10,
        "width": 6,
        "height": 4,
        "widget": {
          "title": "MCP Tool Calls (by tool & ok)",
          "xyChart": {
            "dataSets": [
              {
                "plotType": "STACKED_BAR",
                "legendTemplate": "\${metric.labels.tool} (ok=\${metric.labels.ok})",
                "timeSeriesQuery": {
                  "timeSeriesFilter": {
                    "filter": "metric.type=\"logging.googleapis.com/user/${M_TOOLS}\" resource.type=\"cloud_run_revision\"",
                    "aggregation": {
                      "alignmentPeriod": "300s",
                      "perSeriesAligner": "ALIGN_SUM",
                      "crossSeriesReducer": "REDUCE_SUM",
                      "groupByFields": [
                        "metric.label.tool",
                        "metric.label.ok"
                      ]
                    }
                  }
                }
              }
            ],
            "yAxis": { "label": "calls / 5m", "scale": "LINEAR" }
          }
        }
      },
      {
        "xPos": 6,
        "yPos": 10,
        "width": 6,
        "height": 4,
        "widget": {
          "title": "MCP Methods (by method & protocol version)",
          "xyChart": {
            "dataSets": [
              {
                "plotType": "STACKED_BAR",
                "legendTemplate": "\${metric.labels.method} (\${metric.labels.protocol_version})",
                "timeSeriesQuery": {
                  "timeSeriesFilter": {
                    "filter": "metric.type=\"logging.googleapis.com/user/${M_METHODS}\" resource.type=\"cloud_run_revision\"",
                    "aggregation": {
                      "alignmentPeriod": "300s",
                      "perSeriesAligner": "ALIGN_SUM",
                      "crossSeriesReducer": "REDUCE_SUM",
                      "groupByFields": [
                        "metric.label.method",
                        "metric.label.protocol_version"
                      ]
                    }
                  }
                }
              }
            ],
            "yAxis": { "label": "requests / 5m", "scale": "LINEAR" }
          }
        }
      },
      {
        "xPos": 0,
        "yPos": 14,
        "width": 6,
        "height": 4,
        "widget": {
          "title": "OAuth & DCR Endpoint Activity (by HTTP status)",
          "xyChart": {
            "dataSets": [
              {
                "plotType": "STACKED_BAR",
                "legendTemplate": "\${metric.labels.method} \${metric.labels.status}",
                "timeSeriesQuery": {
                  "timeSeriesFilter": {
                    "filter": "metric.type=\"logging.googleapis.com/user/${M_OAUTH}\" resource.type=\"cloud_run_revision\"",
                    "aggregation": {
                      "alignmentPeriod": "300s",
                      "perSeriesAligner": "ALIGN_SUM",
                      "crossSeriesReducer": "REDUCE_SUM",
                      "groupByFields": [
                        "metric.label.method",
                        "metric.label.status"
                      ]
                    }
                  }
                }
              }
            ],
            "yAxis": { "label": "events / 5m", "scale": "LINEAR" }
          }
        }
      },
      {
        "xPos": 6,
        "yPos": 14,
        "width": 6,
        "height": 4,
        "widget": {
          "title": "Security & Guardrail Events (rate limits & auth rejections)",
          "xyChart": {
            "dataSets": [
              {
                "plotType": "STACKED_BAR",
                "legendTemplate": "\${metric.labels.event} (\${metric.labels.bucket}\${metric.labels.reason})",
                "timeSeriesQuery": {
                  "timeSeriesFilter": {
                    "filter": "metric.type=\"logging.googleapis.com/user/${M_SECURITY}\" resource.type=\"cloud_run_revision\"",
                    "aggregation": {
                      "alignmentPeriod": "300s",
                      "perSeriesAligner": "ALIGN_SUM",
                      "crossSeriesReducer": "REDUCE_SUM",
                      "groupByFields": [
                        "metric.label.event",
                        "metric.label.bucket",
                        "metric.label.reason"
                      ]
                    }
                  }
                }
              }
            ],
            "yAxis": { "label": "rejections / 5m", "scale": "LINEAR" }
          }
        }
      },
      {
        "xPos": 0,
        "yPos": 18,
        "width": 6,
        "height": 4,
        "widget": {
          "title": "MCP Embedded Skill Reads (skill:// resources)",
          "xyChart": {
            "dataSets": [
              {
                "plotType": "STACKED_BAR",
                "legendTemplate": "\${metric.labels.resource} (ok=\${metric.labels.ok})",
                "timeSeriesQuery": {
                  "timeSeriesFilter": {
                    "filter": "metric.type=\"logging.googleapis.com/user/${M_SKILL_READS}\" resource.type=\"cloud_run_revision\"",
                    "aggregation": {
                      "alignmentPeriod": "300s",
                      "perSeriesAligner": "ALIGN_SUM",
                      "crossSeriesReducer": "REDUCE_SUM",
                      "groupByFields": [
                        "metric.label.resource",
                        "metric.label.ok"
                      ]
                    }
                  }
                }
              }
            ],
            "yAxis": { "label": "reads / 5m", "scale": "LINEAR" }
          }
        }
      },
      {
        "xPos": 6,
        "yPos": 18,
        "width": 6,
        "height": 4,
        "widget": {
          "title": "A2A Skill Executions (by skill, backend & ok)",
          "xyChart": {
            "dataSets": [
              {
                "plotType": "STACKED_BAR",
                "legendTemplate": "\${metric.labels.skill} / \${metric.labels.backend} (ok=\${metric.labels.ok})",
                "timeSeriesQuery": {
                  "timeSeriesFilter": {
                    "filter": "metric.type=\"logging.googleapis.com/user/${M_A2A_SKILLS}\" resource.type=\"cloud_run_revision\"",
                    "aggregation": {
                      "alignmentPeriod": "300s",
                      "perSeriesAligner": "ALIGN_SUM",
                      "crossSeriesReducer": "REDUCE_SUM",
                      "groupByFields": [
                        "metric.label.skill",
                        "metric.label.backend",
                        "metric.label.ok"
                      ]
                    }
                  }
                }
              }
            ],
            "yAxis": { "label": "skills / 5m", "scale": "LINEAR" }
          }
        }
      },
      {
        "xPos": 0,
        "yPos": 22,
        "width": 12,
        "height": 5,
        "widget": {
          "title": "MCP & A2A Calls — Users (sub), Clients, Tools/Skills, Resources & Latency",
          "logsPanel": {
            "resourceNames": ["projects/${PROJECT}"],
            "filter": "${BASE_FILTER} AND jsonPayload.event=(\"mcp_request_completed\" OR \"a2a_skill_completed\")"
          }
        }
      },
      {
        "xPos": 0,
        "yPos": 27,
        "width": 6,
        "height": 5,
        "widget": {
          "title": "OAuth Logins, Token Exchanges & DCR",
          "logsPanel": {
            "resourceNames": ["projects/${PROJECT}"],
            "filter": "${BASE_FILTER} AND (httpRequest.requestUrl:(\"/api/oauth/token\" OR \"/api/oauth/register\" OR \"/api/oauth/authorize-callback\") OR textPayload:\"[OAuth]\" OR textPayload:\"[DCR]\")"
          }
        }
      },
      {
        "xPos": 6,
        "yPos": 27,
        "width": 6,
        "height": 5,
        "widget": {
          "title": "Warnings, Rejections & System Errors (severity >= WARNING)",
          "logsPanel": {
            "resourceNames": ["projects/${PROJECT}"],
            "filter": "${BASE_FILTER} AND severity>=WARNING"
          }
        }
      }
    ]
  }
}
EOF
}

cat <<PLAN
Eldamo MCP & A2A Cloud Observability plan
  Config file   : ${ENV_FILE:-none}
  Project       : ${PROJECT}
  Service       : ${SERVICE}
  Metrics (6)   : ${M_TOOLS}, ${M_METHODS}, ${M_SKILL_READS}, ${M_A2A_SKILLS}, ${M_OAUTH}, ${M_SECURITY}
  Dashboard     : ${DASHBOARD_TITLE}
PLAN

if [[ "$DRY_RUN" == true ]]; then
  echo
  echo "Dry run complete (no GCP resources modified)."
  exit 0
fi

upsert_metric() {
  local name="$1" file="$2"
  if gcloud logging metrics describe "$name" --project="$PROJECT" >/dev/null 2>&1; then
    echo "Updating log-based metric ${name}..."
    gcloud logging metrics update "$name" --project="$PROJECT" --config-from-file="$file" >/dev/null
  else
    echo "Creating log-based metric ${name}..."
    gcloud logging metrics create "$name" --project="$PROJECT" --config-from-file="$file" >/dev/null
  fi
}

upsert_metric "$M_TOOLS" "${TMPDIR_OBS}/${M_TOOLS}.json"
upsert_metric "$M_METHODS" "${TMPDIR_OBS}/${M_METHODS}.json"
upsert_metric "$M_SKILL_READS" "${TMPDIR_OBS}/${M_SKILL_READS}.json"
upsert_metric "$M_A2A_SKILLS" "${TMPDIR_OBS}/${M_A2A_SKILLS}.json"
upsert_metric "$M_OAUTH" "${TMPDIR_OBS}/${M_OAUTH}.json"
upsert_metric "$M_SECURITY" "${TMPDIR_OBS}/${M_SECURITY}.json"

EXISTING_DASH="$(gcloud monitoring dashboards list \
  --project="$PROJECT" \
  --filter="displayName=\"${DASHBOARD_TITLE}\"" \
  --format='value(name)' | head -n 1 || true)"

DASH_FILE="${TMPDIR_OBS}/dashboard.json"
if [[ -n "$EXISTING_DASH" ]]; then
  ETAG="$(gcloud monitoring dashboards describe "$EXISTING_DASH" --project="$PROJECT" --format='value(etag)')"
  write_dashboard_json "$DASH_FILE" "$ETAG"
  echo "Updating dashboard ${EXISTING_DASH}..."
  gcloud monitoring dashboards update "$EXISTING_DASH" --project="$PROJECT" --config-from-file="$DASH_FILE" >/dev/null
  DASH_NAME="$EXISTING_DASH"
else
  write_dashboard_json "$DASH_FILE" ""
  echo "Creating dashboard '${DASHBOARD_TITLE}'..."
  DASH_NAME="$(gcloud monitoring dashboards create --project="$PROJECT" --config-from-file="$DASH_FILE" --format='value(name)')"
fi

DASH_ID="${DASH_NAME##*/}"
echo
echo "Observability ready!"
echo "Dashboard URL: https://console.cloud.google.com/monitoring/dashboards/builder/${DASH_ID}?project=${PROJECT}"
