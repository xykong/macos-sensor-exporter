#!/usr/bin/env bash
set -euo pipefail

# L0 License Purity & Notice Compliance Gate:
# 1. Verifies zero forbidden GPL/LGPL/AGPL modules in go.mod or compiled target graphs (arm64 & amd64).
# 2. Inspects the actual LICENSE / COPYING file of EVERY compiled third-party module
#    (rejecting copyleft texts and unknown/missing licenses).
# 3. Verifies zero GPL boilerplate or SPDX GPL identifiers in repository sources.
# 4. Verifies THIRD_PARTY_NOTICES.md exists and covers every compiled module carrying a NOTICE file.

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

echo "[license-check] Auditing go.mod, compiled arm64/amd64 dependency graphs, and actual LICENSE/NOTICE texts..."

FORBIDDEN_MOD_REGEX='(iSMC|gosmc|gpl)'
if go list -m all | grep -iE "$FORBIDDEN_MOD_REGEX" >/dev/null 2>&1; then
  echo "FAILED: forbidden GPL-family module detected in dependency graph!" >&2
  go list -m all | grep -iE "$FORBIDDEN_MOD_REGEX" >&2
  exit 1
fi

if grep -rnI -E "(GNU General Public License|GNU Lesser General Public License|GNU Affero General Public License|SPDX-License-Identifier:[[:space:]]*(A|L)?GPL)" cmd/ internal/ main.go >/dev/null 2>&1; then
  echo "FAILED: GPL/LGPL/AGPL header or SPDX identifier found in repository source files!" >&2
  grep -rnI -E "(GNU General Public License|GNU Lesser General Public License|GNU Affero General Public License|SPDX-License-Identifier:[[:space:]]*(A|L)?GPL)" cmd/ internal/ main.go >&2
  exit 1
fi

if [ ! -f "$ROOT_DIR/THIRD_PARTY_NOTICES.md" ]; then
  echo "FAILED: THIRD_PARTY_NOTICES.md is missing (required for Apache-2.0 Section 4 redistribution)." >&2
  exit 1
fi

TMP_MODS="$(mktemp)"
trap 'rm -f "$TMP_MODS"' EXIT

for arch in arm64 amd64; do
  CGO_ENABLED=1 GOOS=darwin GOARCH="$arch" \
    go list -deps -f '{{if and .Module (not .Module.Main)}}{{.Module.Path}}	{{.Module.Version}}	{{.Module.Dir}}{{end}}' . >> "$TMP_MODS"
done

sort -u "$TMP_MODS" -o "$TMP_MODS"

CHECKED=0
FAILURES=0

while IFS=$'\t' read -r mod ver dir; do
  [ -z "$mod" ] && continue
  CHECKED=$((CHECKED + 1))

  if [ -z "$dir" ] || [ ! -d "$dir" ]; then
    echo "FAIL: module directory unavailable for $mod@$ver (run 'go mod download')" >&2
    FAILURES=$((FAILURES + 1))
    continue
  fi

  lic_file="$(find "$dir" -maxdepth 1 \( -iname 'license*' -o -iname 'copying*' \) | sort | head -n 1 || true)"
  if [ -z "$lic_file" ]; then
    echo "FAIL: no LICENSE/COPYING file found for compiled module $mod@$ver in $dir" >&2
    FAILURES=$((FAILURES + 1))
    continue
  fi

  if grep -iE "(GNU General Public License|GNU Lesser General Public License|GNU Affero General Public License|AGPL|LGPL)" "$lic_file" >/dev/null 2>&1; then
    echo "FAIL: copyleft license text detected in $mod@$ver ($lic_file)" >&2
    FAILURES=$((FAILURES + 1))
    continue
  fi

  if ! grep -iE "(MIT License|Permission is hereby granted, free of charge|Apache License|Redistribution and use in source and binary forms|ISC License)" "$lic_file" >/dev/null 2>&1; then
    echo "FAIL: unrecognized license in $mod@$ver ($lic_file)" >&2
    FAILURES=$((FAILURES + 1))
    continue
  fi

  # Verify Apache-2.0 NOTICE presence in THIRD_PARTY_NOTICES.md.
  notice_file="$(find "$dir" -maxdepth 1 -iname 'notice*' | sort | head -n 1 || true)"
  if [ -n "$notice_file" ]; then
    if ! grep -F "$mod" "$ROOT_DIR/THIRD_PARTY_NOTICES.md" >/dev/null 2>&1; then
      echo "FAIL: module $mod@$ver carries a NOTICE file ($notice_file) missing from THIRD_PARTY_NOTICES.md" >&2
      FAILURES=$((FAILURES + 1))
    fi
  fi
done < "$TMP_MODS"

if [ "$CHECKED" -eq 0 ]; then
  echo "FAILED: no compiled external modules found to audit." >&2
  exit 1
fi

if [ "$FAILURES" -ne 0 ]; then
  echo "FAILED: $FAILURES license/notice audit violation(s) across $CHECKED compiled modules." >&2
  exit 1
fi

echo "PASS: inspected LICENSE/NOTICE files for all $CHECKED compiled modules (darwin/arm64 + darwin/amd64); 0 copyleft or unknown licenses found."
