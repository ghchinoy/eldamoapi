#!/usr/bin/env bash
# install.sh - Install the latest Eldamo MCP Server release binary with SHA-256 verification.

set -euo pipefail

REPO="${ELDAMO_REPO:-ghchinoy/eldamoapi}"
INSTALL_DIR="${INSTALL_DIR:-/usr/local/bin}"

# Ensure required tools exist.
for cmd in curl tar; do
    if ! command -v "$cmd" >/dev/null 2>&1; then
        echo "Error: required command '$cmd' not found in PATH." >&2
        exit 1
    fi
done

# Pick writable install directory (fall back to ~/.local/bin if default is not writable).
if [ ! -d "$INSTALL_DIR" ]; then
    mkdir -p "$INSTALL_DIR" 2>/dev/null || {
        INSTALL_DIR="$HOME/.local/bin"
        mkdir -p "$INSTALL_DIR"
    }
elif [ ! -w "$INSTALL_DIR" ]; then
    if [ "$INSTALL_DIR" = "/usr/local/bin" ]; then
        echo "Note: $INSTALL_DIR is not writable; installing to $HOME/.local/bin instead." >&2
        INSTALL_DIR="$HOME/.local/bin"
        mkdir -p "$INSTALL_DIR"
    else
        echo "Error: INSTALL_DIR ($INSTALL_DIR) is not writable." >&2
        exit 1
    fi
fi

# Resolve latest release tag (or honor explicit VERSION override).
VERSION="${VERSION:-$(curl -fsSL "https://api.github.com/repos/$REPO/releases/latest" | grep '"tag_name":' | sed -E 's/.*"([^"]+)".*/\1/')}"
if [ -z "$VERSION" ]; then
    echo "Error: failed to determine latest release tag from github.com/$REPO." >&2
    exit 1
fi

OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
ARCH="$(uname -m)"
case "$ARCH" in
    x86_64)  ARCH="amd64" ;;
    aarch64|arm64) ARCH="arm64" ;;
    *)
        echo "Error: unsupported architecture '$ARCH'." >&2
        exit 1
        ;;
esac

ARCHIVE="eldamoapi_${OS}_${ARCH}.tar.gz"
BASE_URL="https://github.com/$REPO/releases/download/$VERSION"

TMPDIR="$(mktemp -d)"
trap 'rm -rf "$TMPDIR"' EXIT

echo "Downloading Eldamo MCP Server $VERSION ($OS/$ARCH)..."
curl -fsSL "$BASE_URL/$ARCHIVE" -o "$TMPDIR/$ARCHIVE"
curl -fsSL "$BASE_URL/checksums.txt" -o "$TMPDIR/checksums.txt"

# Verify SHA-256 checksum.
EXPECTED_SHA="$(grep "  $ARCHIVE\$" "$TMPDIR/checksums.txt" | awk '{print $1}')"
if [ -z "$EXPECTED_SHA" ]; then
    echo "Error: checksum entry for $ARCHIVE not found in checksums.txt." >&2
    exit 1
fi

if command -v sha256sum >/dev/null 2>&1; then
    ACTUAL_SHA="$(sha256sum "$TMPDIR/$ARCHIVE" | awk '{print $1}')"
elif command -v shasum >/dev/null 2>&1; then
    ACTUAL_SHA="$(shasum -a 256 "$TMPDIR/$ARCHIVE" | awk '{print $1}')"
else
    echo "Error: neither sha256sum nor shasum found to verify checksum." >&2
    exit 1
fi

if [ "$ACTUAL_SHA" != "$EXPECTED_SHA" ]; then
    echo "Error: SHA-256 mismatch for $ARCHIVE (expected $EXPECTED_SHA, got $ACTUAL_SHA)." >&2
    exit 1
fi
echo "Checksum verified ($ACTUAL_SHA)."

tar -xzf "$TMPDIR/$ARCHIVE" -C "$TMPDIR" eldamoapi
install -m 0755 "$TMPDIR/eldamoapi" "$INSTALL_DIR/eldamoapi"

echo "Successfully installed to $INSTALL_DIR/eldamoapi"
"$INSTALL_DIR/eldamoapi" --version || true
