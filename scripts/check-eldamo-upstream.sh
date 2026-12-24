#!/usr/bin/env bash
set -euo pipefail

# Checks upstream github.com/pfstrack/eldamo tags against the embedded
# data/manifest.json version.
#
# Usage:
#   ./scripts/check-eldamo-upstream.sh
#   ./scripts/check-eldamo-upstream.sh --fail-on-outdated

FAIL_ON_OUTDATED=false
for arg in "$@"; do
  case "$arg" in
    --fail-on-outdated) FAIL_ON_OUTDATED=true ;;
    -h|--help)
      echo "Usage: $0 [--fail-on-outdated]"
      exit 0
      ;;
    *)
      echo "Unknown option: $arg" >&2
      exit 2
      ;;
  esac
done

SCRIPTS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_ROOT="$(dirname "$SCRIPTS_DIR")"
MANIFEST="${PROJECT_ROOT}/data/manifest.json"
UPSTREAM_REPO="https://github.com/pfstrack/eldamo.git"

if [[ ! -f "$MANIFEST" ]]; then
  echo "Error: missing manifest file: $MANIFEST" >&2
  exit 1
fi

CURRENT_TAG="$(sed -n 's/.*"source_tag"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$MANIFEST" | head -n 1)"
CURRENT_VER="$(sed -n 's/.*"eldamo_version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$MANIFEST" | head -n 1)"
CURRENT_WORDS="$(sed -n 's/.*"word_count"[[:space:]]*:[[:space:]]*\([0-9]*\).*/\1/p' "$MANIFEST" | head -n 1)"

LATEST_LINE="$(git ls-remote --tags "$UPSTREAM_REPO" 'refs/tags/v*' \
  | grep -v '\^{}$' \
  | grep -v 'beta' \
  | sort -k2,2V \
  | tail -n 1)"

if [[ -z "$LATEST_LINE" ]]; then
  echo "Error: failed to query upstream tags from $UPSTREAM_REPO" >&2
  exit 1
fi

LATEST_COMMIT="$(echo "$LATEST_LINE" | awk '{print $1}')"
LATEST_TAG="$(echo "$LATEST_LINE" | awk '{print $2}' | sed 's|refs/tags/||')"

echo "Embedded Eldamo bundle : ${CURRENT_TAG:-unknown} (version ${CURRENT_VER:-unknown}, ${CURRENT_WORDS:-?} words)"
echo "Latest upstream tag    : ${LATEST_TAG} (${LATEST_COMMIT:0:10})"

if [[ "$CURRENT_TAG" == "$LATEST_TAG" ]]; then
  echo "Status: UP TO DATE"
  exit 0
fi

echo "Status: UPDATE AVAILABLE (${CURRENT_TAG} -> ${LATEST_TAG})"
echo ""
echo "To upgrade and verify safely:"
echo "  1. Snapshot current bundle: cp data/eldamo.jsonl.gz /tmp/eldamo-${CURRENT_TAG}.jsonl.gz"
echo "  2. Fetch upstream XML:      curl -fsSL https://raw.githubusercontent.com/pfstrack/eldamo/${LATEST_TAG}/src/data/eldamo-data.xml -o /tmp/eldamo-${LATEST_TAG}.xml"
echo "  3. Regenerate JSONL + gz:   go run ../eldamo-group/eldamo-parse/xml-to-jsonl/main.go -xml /tmp/eldamo-${LATEST_TAG}.xml -out data/eldamo.jsonl && gzip -n -f -k data/eldamo.jsonl"
echo "  4. Update data/manifest.json with new version, tag, commit, word_count, and sha256"
echo "  5. Run cross-version diff:  ELDAMO_COMPARE_BUNDLE=/tmp/eldamo-${CURRENT_TAG}.jsonl.gz go test -v ./index -run TestBundleDiffAgainstPrevious"
echo "  6. Run full test suite:     go test -race ./..."

if [[ "$FAIL_ON_OUTDATED" == "true" ]]; then
  exit 1
fi
