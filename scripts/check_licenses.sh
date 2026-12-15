#!/usr/bin/env bash
set -euo pipefail

# L0 License Purity & Complete Notice/License Artifact Gate:
# 1. Verifies zero forbidden GPL/LGPL/AGPL modules in go.mod or compiled target graphs (arm64 & amd64).
# 2. Inspects EVERY LICENSE*, COPYING*, and NOTICE* file (including supplemental files like LICENSE.libyaml)
#    across all compiled third-party modules, rejecting copyleft and unknown licenses.
# 3. Verifies zero GPL boilerplate or SPDX GPL identifiers in repository sources.
# 4. Verifies THIRD_PARTY_NOTICES.md includes exact module versions and SHA256 digests for
#    every upstream license and notice file across both darwin/arm64 and darwin/amd64 graphs.

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

echo "[license-check] Auditing go.mod, compiled arm64/amd64 dependency graphs, and every LICENSE/NOTICE file..."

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
  echo "FAILED: THIRD_PARTY_NOTICES.md is missing." >&2
  exit 1
fi

TMP_MODS="$(mktemp)"
trap 'rm -f "$TMP_MODS"' EXIT

for arch in arm64 amd64; do
  CGO_ENABLED=1 GOOS=darwin GOARCH="$arch" \
    go list -deps -f '{{if and .Module (not .Module.Main)}}{{.Module.Path}}	{{.Module.Version}}	{{.Module.Dir}}{{end}}' . >> "$TMP_MODS"
done

sort -u "$TMP_MODS" -o "$TMP_MODS"

CHECKED_MODS=0
CHECKED_FILES=0
FAILURES=0

while IFS=$'\t' read -r mod ver dir; do
  [ -z "$mod" ] && continue
  CHECKED_MODS=$((CHECKED_MODS + 1))

  if [ -z "$dir" ] || [ ! -d "$dir" ]; then
    echo "FAIL: module directory unavailable for $mod@$ver (run 'go mod download')" >&2
    FAILURES=$((FAILURES + 1))
    continue
  fi

  found_lic=0
  while IFS= read -r lfile; do
    [ -z "$lfile" ] && continue
    fname="$(basename "$lfile")"
    lname="$(printf '%s' "$fname" | tr '[:upper:]' '[:lower:]')"
    CHECKED_FILES=$((CHECKED_FILES + 1))

    if [[ "$lname" == license* || "$lname" == copying* ]]; then
      found_lic=1
      if grep -iE "(GNU General Public License|GNU Lesser General Public License|GNU Affero General Public License|AGPL|LGPL)" "$lfile" >/dev/null 2>&1; then
        echo "FAIL: copyleft license text detected in $mod@$ver ($fname)" >&2
        FAILURES=$((FAILURES + 1))
        continue
      fi
      if ! grep -iE "(MIT License|Permission is hereby granted, free of charge|Apache License|Redistribution and use in source and binary forms|ISC License)" "$lfile" >/dev/null 2>&1; then
        echo "FAIL: unrecognized license in $mod@$ver ($fname)" >&2
        FAILURES=$((FAILURES + 1))
        continue
      fi
    fi

    digest="$(shasum -a 256 "$lfile" | awk '{print $1}')"
    manifest_row="| \`${mod}\` | \`${ver}\` | \`${fname}\` | \`${digest}\` |"
    if ! grep -Fq "$manifest_row" "$ROOT_DIR/THIRD_PARTY_NOTICES.md"; then
      echo "FAIL: THIRD_PARTY_NOTICES.md missing or stale manifest entry for $mod@$ver/$fname (sha256=$digest)" >&2
      FAILURES=$((FAILURES + 1))
    fi
  done < <(find "$dir" -maxdepth 1 -type f \( -iname 'license*' -o -iname 'copying*' -o -iname 'notice*' \) | sort)

  if [ "$found_lic" -eq 0 ]; then
    echo "FAIL: no LICENSE/COPYING file found for compiled module $mod@$ver in $dir" >&2
    FAILURES=$((FAILURES + 1))
  fi
done < "$TMP_MODS"

if [ "$CHECKED_MODS" -eq 0 ]; then
  echo "FAILED: no compiled external modules found to audit." >&2
  exit 1
fi

if [ "$FAILURES" -ne 0 ]; then
  echo "FAILED: $FAILURES license/notice audit violation(s) across $CHECKED_MODS compiled modules ($CHECKED_FILES files)." >&2
  exit 1
fi

echo "PASS: verified all $CHECKED_FILES LICENSE/COPYING/NOTICE files across $CHECKED_MODS compiled modules (darwin/arm64 + darwin/amd64) against THIRD_PARTY_NOTICES.md; 0 copyleft or stale entries."
