#!/usr/bin/env bash
set -euo pipefail

# L0 Static Analysis Gate: run Clang Static Analyzer on every C/Objective-C file
# in internal/, verifying CoreFoundation Create/Copy Rule ownership and zero NULL
# CFRelease violations.

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SDK_PATH="$(xcrun --show-sdk-path)"
TMP_OUT="$(mktemp -d)"
trap 'rm -rf "$TMP_OUT"' EXIT

WARNINGS=0
FILES=0

while IFS= read -r src; do
  FILES=$((FILES + 1))
  rel="${src#$ROOT_DIR/}"
  echo "[clang-analyze] $rel"
  extra_flags=()
  case "$src" in
    *.m) extra_flags=(-x objective-c) ;;
    *.c) extra_flags=(-std=c11 -fblocks) ;;
  esac

  set +e
  output=$(clang --analyze -Xanalyzer -analyzer-output=text \
    -isysroot "$SDK_PATH" \
    -Wall -Wextra -Werror=implicit-function-declaration \
    "${extra_flags[@]}" \
    "$src" -o "$TMP_OUT/out.plist" 2>&1)
  rc=$?
  set -e

  if [ "$rc" -ne 0 ] || printf '%s\n' "$output" | grep -qE "warning:|error:"; then
    echo "FAIL: static analyzer issues in $rel:"
    printf '%s\n' "$output"
    WARNINGS=$((WARNINGS + 1))
  fi
done < <(find "$ROOT_DIR/internal" -type f \( -name '*.c' -o -name '*.m' \) | sort)

if [ "$FILES" -eq 0 ]; then
  echo "ERROR: no C/Objective-C files found under internal/" >&2
  exit 1
fi

if [ "$WARNINGS" -ne 0 ]; then
  echo "FAILED: $WARNINGS file(s) had Clang Static Analyzer warnings/errors." >&2
  exit 1
fi

echo "PASS: all $FILES C/Objective-C files passed Clang Static Analyzer with 0 warnings."
