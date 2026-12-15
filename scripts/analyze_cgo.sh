#!/usr/bin/env bash
set -euo pipefail

# L0 Static Analysis Gate: run Clang Static Analyzer on:
#   1. Every standalone C/Objective-C file (.c/.m) in internal/
#   2. Every inline CGo preamble extracted from Go files under internal/
# Verifies CoreFoundation Create/Copy Rule ownership and zero NULL CFRelease violations.

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SDK_PATH="$(xcrun --show-sdk-path)"
TMP_OUT="$(mktemp -d)"
trap 'rm -rf "$TMP_OUT"' EXIT

WARNINGS=0
FILES=0

analyze_one() {
  local src="$1"
  local label="$2"
  local mode="$3"
  local inc_dir="$4"
  local out_log="$TMP_OUT/diag_${FILES}.txt"

  FILES=$((FILES + 1))
  echo "[clang-analyze] $label"

  local extra_flags=()
  case "$mode" in
    objc) extra_flags=(-x objective-c) ;;
    c)    extra_flags=(-std=c11 -fblocks) ;;
  esac

  set +e
  clang --analyze -Xanalyzer -analyzer-output=text \
    -isysroot "$SDK_PATH" \
    -I "$inc_dir" \
    -Wall -Wextra -Werror=implicit-function-declaration \
    "${extra_flags[@]}" \
    "$src" -o "$TMP_OUT/out_${FILES}.plist" >"$out_log" 2>&1
  local rc=$?
  set -e

  # Avoid piped grep -q under pipefail (prevents SIGPIPE false negatives).
  if [ "$rc" -ne 0 ] || grep -E "warning:|error:" "$out_log" >/dev/null 2>&1; then
    echo "FAIL: static analyzer issues in $label:"
    cat "$out_log"
    WARNINGS=$((WARNINGS + 1))
  fi
}

# 1. Standalone .c and .m files
while IFS= read -r src; do
  rel="${src#$ROOT_DIR/}"
  inc_dir="$(dirname "$src")"
  case "$src" in
    *.m) analyze_one "$src" "$rel" objc "$inc_dir" ;;
    *.c) analyze_one "$src" "$rel" c "$inc_dir" ;;
  esac
done < <(find "$ROOT_DIR/internal" -type f \( -name '*.c' -o -name '*.m' \) | sort)

# 2. Inline CGo preambles embedded in Go files (e.g. gui, selfobs, thermal, platform)
while IFS= read -r gofile; do
  if ! grep -E '^import "C"' "$gofile" >/dev/null 2>&1; then
    continue
  fi
  rel="${gofile#$ROOT_DIR/}"
  inc_dir="$(dirname "$gofile")"
  preamble="$TMP_OUT/preamble_${FILES}.c"

  # Extract the /* ... */ block immediately preceding import "C", stripping #cgo directives.
  awk '
    /^\/\*/ { in_blk=1; buf=""; next }
    in_blk && /^\*\// { in_blk=0; last_blk=buf; next }
    in_blk {
      if ($0 !~ /^[[:space:]]*#cgo[[:space:]]/) {
        buf = buf $0 "\n"
      }
      next
    }
    /^import "C"/ {
      printf "%s", last_blk
      exit
    }
  ' "$gofile" > "$preamble"

  # Skip trivial preambles that only #include local headers (already analyzed via .c/.m).
  if ! grep -E '(static[[:space:]]|typedef[[:space:]]|struct[[:space:]]|\{)' "$preamble" >/dev/null 2>&1; then
    continue
  fi

  # Add dummy reference to static functions to suppress unused-function noise on extracted preambles.
  mode="c"
  if grep -E '#cgo CFLAGS:.*objective-c' "$gofile" >/dev/null 2>&1; then
    mode="objc"
  fi
  # Suppress -Wunused-function only for extracted preambles whose callers live in Go.
  ext="c"
  if [ "$mode" = "objc" ]; then
    ext="m"
  fi
  wrapped="$TMP_OUT/wrapped_${FILES}.${ext}"
  echo "#pragma clang diagnostic ignored \"-Wunused-function\"" > "$wrapped"
  cat "$preamble" >> "$wrapped"
  analyze_one "$wrapped" "$rel (inline CGo preamble)" "$mode" "$inc_dir"
done < <(find "$ROOT_DIR/internal" -type f -name '*.go' ! -name '*_test.go' | sort)

if [ "$FILES" -eq 0 ]; then
  echo "ERROR: no C/Objective-C sources or CGo preambles found under internal/" >&2
  exit 1
fi

if [ "$WARNINGS" -ne 0 ]; then
  echo "FAILED: $WARNINGS unit(s) had Clang Static Analyzer warnings/errors." >&2
  exit 1
fi

echo "PASS: all $FILES C/Objective-C units and inline CGo preambles passed Clang Static Analyzer with 0 warnings."
