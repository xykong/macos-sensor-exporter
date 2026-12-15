#!/usr/bin/env bash
#
# macOS Sensor Exporter v2 Installation Script
# Downloads the latest stable v2.x (or explicit VERSION) precompiled GitHub release binary,
# verifies its SHA256 digest against checksums.txt AND verifies the exact version token
# reported by --version BEFORE replacing the installed binary.
#
# Usage:
#   ./install.sh                  # installs latest stable v2.x GitHub release
#   VERSION=2.0.0 ./install.sh    # installs specific release version
#

set -euo pipefail

REPO="xykong/macos-sensor-exporter"
INSTALL_DIR="${INSTALL_DIR:-/usr/local/bin}"
BINARY_NAME="macos-sensor-exporter"
MAJOR="${MAJOR:-2}"
VERSION="${VERSION:-latest}"

if ! command -v curl >/dev/null 2>&1; then
    echo "Error: curl is required." >&2
    exit 1
fi
if ! command -v shasum >/dev/null 2>&1; then
    echo "Error: shasum is required for mandatory SHA256 checksum verification." >&2
    exit 1
fi

ARCH="$(uname -m)"
case "$ARCH" in
    arm64)  ARCH_LABEL="arm64" ;;
    x86_64) ARCH_LABEL="x86_64" ;;
    *)
        echo "Error: Unsupported architecture: $ARCH (macOS arm64/x86_64 only)" >&2
        exit 1
        ;;
esac

if [ "$VERSION" = "latest" ]; then
    # Resolve the newest stable (non-draft, non-prerelease) v<MAJOR>.x.y tag via paginated
    # structured JSON parsing (bounded by MAX_PAGES, default 5 pages x 100 releases = 500 releases).
    if ! command -v python3 >/dev/null 2>&1; then
        echo "Error: python3 is required to select a stable v${MAJOR}.x release from GitHub API JSON. Pass VERSION=<x.y.z> explicitly." >&2
        exit 1
    fi
    MAX_PAGES="${MAX_PAGES:-5}"
    PER_PAGE=100
    TAG=""
    PAGE=1
    REACHED_LIMIT=0
    while [ "$PAGE" -le "$MAX_PAGES" ]; do
        RELEASES_JSON="$(curl -fsSL "https://api.github.com/repos/${REPO}/releases?per_page=${PER_PAGE}&page=${PAGE}")"
        PAGE_RESULT="$(printf '%s' "$RELEASES_JSON" | python3 -c '
import json, re, sys
major = sys.argv[1]
per_page = int(sys.argv[2])
pat = re.compile(rf"^v{re.escape(major)}\.[0-9]+\.[0-9]+$")
items = json.load(sys.stdin)
if not isinstance(items, list):
    sys.stderr.write("Error: unexpected GitHub releases API response (expected JSON array)\n")
    sys.exit(2)
for rel in items:
    if rel.get("draft") or rel.get("prerelease"):
        continue
    tag = rel.get("tag_name", "")
    if pat.match(tag):
        print(f"FOUND:{tag}")
        sys.exit(0)
if len(items) < per_page:
    print("END")
else:
    print("MORE")
' "$MAJOR" "$PER_PAGE")"
        case "$PAGE_RESULT" in
            FOUND:*)
                TAG="${PAGE_RESULT#FOUND:}"
                break
                ;;
            END)
                break
                ;;
            MORE)
                if [ "$PAGE" -eq "$MAX_PAGES" ]; then
                    REACHED_LIMIT=1
                    break
                fi
                PAGE=$((PAGE + 1))
                ;;
            *)
                echo "Error: failed to parse GitHub releases page ${PAGE}" >&2
                exit 1
                ;;
        esac
    done
    if [ -z "$TAG" ]; then
        if [ "$REACHED_LIMIT" -eq 1 ]; then
            echo "Error: no published stable v${MAJOR}.x.y release found within the first $((MAX_PAGES * PER_PAGE)) releases (${MAX_PAGES} pages) of ${REPO}. Increase MAX_PAGES or pass VERSION=<x.y.z> explicitly." >&2
        else
            echo "Error: no published stable v${MAJOR}.x.y release found for ${REPO}. Pass VERSION=<x.y.z> explicitly if needed." >&2
        fi
        exit 1
    fi
    VERSION="${TAG#v}"
else
    VERSION="${VERSION#v}"
    TAG="v${VERSION}"
fi

ARCHIVE_NAME="${BINARY_NAME}_${VERSION}_Darwin_${ARCH_LABEL}.tar.gz"
BASE_URL="https://github.com/${REPO}/releases/download/${TAG}"
DOWNLOAD_URL="${BASE_URL}/${ARCHIVE_NAME}"
CHECKSUMS_URL="${BASE_URL}/checksums.txt"

echo "macOS Sensor Exporter v${VERSION} Installation"
echo "=============================================="
echo "Architecture: $ARCH ($ARCH_LABEL)"
echo "Archive URL:  $DOWNLOAD_URL"
echo ""

TEMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TEMP_DIR"' EXIT
cd "$TEMP_DIR"

echo "Downloading archive and checksums.txt..."
curl -fsSL "$DOWNLOAD_URL" -o "$ARCHIVE_NAME"
curl -fsSL "$CHECKSUMS_URL" -o checksums.txt

echo "Verifying SHA256 checksum..."
EXPECTED_LINE="$(grep -E "[[:space:]]${ARCHIVE_NAME}\$" checksums.txt | head -n 1 || true)"
if [ -z "$EXPECTED_LINE" ]; then
    echo "Error: ${ARCHIVE_NAME} not found in checksums.txt" >&2
    exit 1
fi
printf '%s\n' "$EXPECTED_LINE" | shasum -a 256 -c -

echo "Extracting and verifying exact binary version..."
tar -xzf "$ARCHIVE_NAME"
if [ ! -x "./${BINARY_NAME}" ]; then
    echo "Error: extracted archive does not contain executable ${BINARY_NAME}" >&2
    exit 1
fi
BIN_VER="$("./${BINARY_NAME}" --version)"
# Expected format: "macos-sensor-exporter version <VERSION> (commit ...)"
BIN_TOKEN="$(printf '%s\n' "$BIN_VER" | awk '{print $3}')"
if [ "$BIN_TOKEN" != "$VERSION" ]; then
    echo "Error: extracted binary version token (${BIN_TOKEN:-empty}) from '${BIN_VER}' does not equal expected '${VERSION}'" >&2
    exit 1
fi

echo "Installing to ${INSTALL_DIR}..."
if [ -w "$INSTALL_DIR" ]; then
    install -m 0755 "./${BINARY_NAME}" "${INSTALL_DIR}/${BINARY_NAME}"
else
    echo "Need sudo permission to install to ${INSTALL_DIR}"
    sudo install -m 0755 "./${BINARY_NAME}" "${INSTALL_DIR}/${BINARY_NAME}"
fi

echo ""
echo "Installed: $("${INSTALL_DIR}/${BINARY_NAME}" --version)"
echo "Usage:"
echo "  $BINARY_NAME start          # Start the exporter (default port: 9101)"
echo "  $BINARY_NAME show           # Show sensor information"
echo "  $BINARY_NAME show -o json   # Show sensor information in JSON format"
