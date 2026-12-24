#!/usr/bin/env bash
set -euo pipefail

# Render semantic Eldamo etymology DOT files using the bundled Mithlond Graphviz
# theme (skills/etymology-diagram/scripts/mithlond.gvpr).
#
# Compatible with macOS bash 3.2+ and Linux bash.
#
# Usage:
#   ./render.sh [options] <diagram.dot>
#
# Options:
#   --theme light|dark|both    Theme(s) to render (default: both)
#   --format webp|png|svg|pdf  Output format (default: webp if cwebp present, else svg)
#   --layout ENGINE            Graphviz layout engine (default: dot)
#   --dpi N                    Raster DPI for png/webp (default: 192)
#   --out-dir DIR              Output directory (default: directory of input .dot)
#   -h, --help                 Show this help

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
GVPR_SCRIPT="${SCRIPT_DIR}/mithlond.gvpr"

THEME="both"
FORMAT=""
LAYOUT="dot"
DPI="192"
OUT_DIR=""
INPUT=""

usage() {
  sed -n '3,19p' "$0" | sed 's/^# \{0,1\}//'
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --theme)
      THEME="${2:?missing value for --theme}"
      shift 2
      ;;
    --format)
      FORMAT="${2:?missing value for --format}"
      shift 2
      ;;
    --layout)
      LAYOUT="${2:?missing value for --layout}"
      shift 2
      ;;
    --dpi)
      DPI="${2:?missing value for --dpi}"
      shift 2
      ;;
    --out-dir)
      OUT_DIR="${2:?missing value for --out-dir}"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    -*)
      echo "Error: unknown option '$1'" >&2
      usage >&2
      exit 2
      ;;
    *)
      if [[ -n "$INPUT" ]]; then
        echo "Error: unexpected extra argument '$1'" >&2
        exit 2
      fi
      INPUT="$1"
      shift
      ;;
  esac
done

if [[ -z "$INPUT" ]]; then
  echo "Error: input .dot file is required" >&2
  usage >&2
  exit 2
fi
if [[ ! -f "$INPUT" ]]; then
  echo "Error: file not found: $INPUT" >&2
  exit 1
fi

command -v gvpr >/dev/null 2>&1 || { echo "Error: 'gvpr' (from Graphviz) is required on PATH" >&2; exit 1; }
command -v "$LAYOUT" >/dev/null 2>&1 || { echo "Error: Graphviz layout engine '$LAYOUT' not found on PATH" >&2; exit 1; }

if [[ -z "$FORMAT" ]]; then
  if command -v cwebp >/dev/null 2>&1; then
    FORMAT="webp"
  else
    FORMAT="svg"
  fi
fi

case "$FORMAT" in
  webp)
    command -v cwebp >/dev/null 2>&1 || { echo "Error: 'cwebp' is required for --format webp (or use --format svg/png)" >&2; exit 1; }
    ;;
  png|svg|pdf) ;;
  *)
    echo "Error: unsupported format '$FORMAT' (expected webp, png, svg, or pdf)" >&2
    exit 2
    ;;
esac

case "$THEME" in
  light) THEMES="light" ;;
  dark)  THEMES="dark" ;;
  both)  THEMES="light dark" ;;
  *)
    echo "Error: unsupported theme '$THEME' (expected light, dark, or both)" >&2
    exit 2
    ;;
esac

if [[ -z "$OUT_DIR" ]]; then
  OUT_DIR="$(dirname "$INPUT")"
fi
mkdir -p "$OUT_DIR"

BASE="$(basename "$INPUT" .dot)"
TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT

for t in $THEMES; do
  OUT_FILE="${OUT_DIR}/${BASE}-${t}.${FORMAT}"
  STYLED_DOT="${TMP_DIR}/${BASE}-${t}.dot"

  gvpr -c -a "$t" -f "$GVPR_SCRIPT" "$INPUT" > "$STYLED_DOT"

  case "$FORMAT" in
    webp)
      TMP_PNG="${TMP_DIR}/${BASE}-${t}.png"
      "$LAYOUT" -Tpng "-Gdpi=${DPI}" "$STYLED_DOT" -o "$TMP_PNG"
      cwebp -quiet -q 92 "$TMP_PNG" -o "$OUT_FILE"
      ;;
    png)
      "$LAYOUT" -Tpng "-Gdpi=${DPI}" "$STYLED_DOT" -o "$OUT_FILE"
      ;;
    svg)
      "$LAYOUT" -Tsvg "$STYLED_DOT" -o "$OUT_FILE"
      ;;
    pdf)
      "$LAYOUT" -Tpdf "$STYLED_DOT" -o "$OUT_FILE"
      ;;
  esac

  echo "Rendered: $OUT_FILE"
done
