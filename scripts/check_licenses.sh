#!/usr/bin/env bash
set -euo pipefail

# L0 License Purity & Complete Root+Nested Notice/License Artifact Gate:
# 1. Verifies zero forbidden GPL/LGPL/AGPL modules in go.mod or compiled target graphs (arm64 & amd64).
# 2. Walks EVERY linked package directory up to its module root across darwin/arm64 and darwin/amd64,
#    inspecting EVERY root and nested LICENSE*, COPYING*, and NOTICE* file (e.g. vendored gddo/LICENSE,
#    LICENSE.libyaml), rejecting copyleft and unknown licenses.
# 3. Verifies zero GPL boilerplate or SPDX GPL identifiers in repository sources.
# 4. Verifies THIRD_PARTY_NOTICES.md contains BOTH the exact manifest SHA256 row AND the full
#    verbatim upstream text block for every root and nested license/notice file.

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

echo "[license-check] Auditing go.mod, linked arm64/amd64 packages, and all root+nested LICENSE/NOTICE files..."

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

TMP_PKGS="$(mktemp)"
TMP_FILES="$(mktemp)"
trap 'rm -f "$TMP_PKGS" "$TMP_FILES"' EXIT

for arch in arm64 amd64; do
  CGO_ENABLED=1 GOOS=darwin GOARCH="$arch" \
    go list -deps -f '{{if and .Module (not .Module.Main)}}{{.Module.Path}}	{{.Module.Version}}	{{.Module.Dir}}	{{.Dir}}{{end}}' . >> "$TMP_PKGS"
done

sort -u "$TMP_PKGS" -o "$TMP_PKGS"

# Walk each linked package directory up to its module root to discover all root AND nested
# LICENSE/COPYING/NOTICE files covering actually linked packages.
while IFS=$'\t' read -r mod ver mod_dir pkg_dir; do
  [ -z "$mod" ] && continue
  if [ -z "$mod_dir" ] || [ ! -d "$mod_dir" ]; then
    echo "FAIL: module directory unavailable for $mod@$ver (run 'go mod download')" >&2
    exit 1
  fi
  cur="$pkg_dir"
  while [ -n "$cur" ] && [ -d "$cur" ]; do
    while IFS= read -r lfile; do
      [ -z "$lfile" ] && continue
      rel="${lfile#$mod_dir/}"
      printf '%s\t%s\t%s\t%s\n' "$mod" "$ver" "$rel" "$lfile" >> "$TMP_FILES"
    done < <(find "$cur" -maxdepth 1 -type f \( -iname 'license*' -o -iname 'copying*' -o -iname 'notice*' \) | sort)
    if [ "$cur" = "$mod_dir" ]; then
      break
    fi
    next="$(dirname "$cur")"
    if [ "$next" = "$cur" ]; then
      break
    fi
    cur="$next"
  done
done < "$TMP_PKGS"

sort -u "$TMP_FILES" -o "$TMP_FILES"

CHECKED_FILES=0
FAILURES=0

# Ensure every compiled external module has at least one LICENSE/COPYING file.
while IFS=$'\t' read -r mod ver; do
  [ -z "$mod" ] && continue
  if ! awk -F'\t' -v m="$mod" -v v="$ver" '$1==m && $2==v && tolower($3) ~ /(^|\/)(license|copying)/ { found=1 } END { exit !found }' "$TMP_FILES"; then
    echo "FAIL: no LICENSE/COPYING file discovered for compiled module $mod@$ver" >&2
    FAILURES=$((FAILURES + 1))
  fi
done < <(cut -f1,2 "$TMP_PKGS" | sort -u)

# Verify every discovered root+nested license/notice file's content, SHA256 manifest row,
# AND exact verbatim text block inside THIRD_PARTY_NOTICES.md.
while IFS=$'\t' read -r mod ver rel lfile; do
  [ -z "$mod" ] && continue
  CHECKED_FILES=$((CHECKED_FILES + 1))
  base_low="$(basename "$lfile" | tr '[:upper:]' '[:lower:]')"

  if [[ "$base_low" == license* || "$base_low" == copying* ]]; then
    if grep -iE "(GNU General Public License|GNU Lesser General Public License|GNU Affero General Public License|AGPL|LGPL)" "$lfile" >/dev/null 2>&1; then
      echo "FAIL: copyleft license text detected in $mod@$ver ($rel)" >&2
      FAILURES=$((FAILURES + 1))
      continue
    fi
    if ! grep -iE "(MIT License|Permission is hereby granted, free of charge|Apache License|Redistribution and use in source and binary forms|ISC License)" "$lfile" >/dev/null 2>&1; then
      echo "FAIL: unrecognized license in $mod@$ver ($rel)" >&2
      FAILURES=$((FAILURES + 1))
      continue
    fi
  fi

  digest="$(shasum -a 256 "$lfile" | awk '{print $1}')"
  manifest_row="| \`${mod}\` | \`${ver}\` | \`${rel}\` | \`${digest}\` |"
  if ! grep -Fq "$manifest_row" "$ROOT_DIR/THIRD_PARTY_NOTICES.md"; then
    echo "FAIL: THIRD_PARTY_NOTICES.md missing/stale manifest row for $mod@$ver/$rel (sha256=$digest)" >&2
    FAILURES=$((FAILURES + 1))
    continue
  fi

  # Verify the verbatim rendered text section matches the upstream file byte-for-byte (trimmed).
  section_hdr="### \`${mod}\` (\`${ver}\`) — \`${rel}\`"
  if ! awk -v hdr="$section_hdr" '
    $0 == hdr { in_sec=1; next }
    in_sec && /^```text$/ { in_blk=1; next }
    in_blk && /^```$/ { exit 0 }
    in_blk { print }
    END { if (!in_blk) exit 1 }
  ' "$ROOT_DIR/THIRD_PARTY_NOTICES.md" | diff -u - <(awk '
    { lines[NR]=$0 }
    END {
      s=1; while (s<=NR && lines[s] ~ /^[[:space:]]*$/) s++;
      e=NR; while (e>=s && lines[e] ~ /^[[:space:]]*$/) e--;
      for (i=s; i<=e; i++) print lines[i];
    }
  ' "$lfile") >/dev/null 2>&1; then
    echo "FAIL: rendered verbatim text in THIRD_PARTY_NOTICES.md does not match upstream $mod@$ver/$rel" >&2
    FAILURES=$((FAILURES + 1))
  fi
done < "$TMP_FILES"

MOD_COUNT="$(cut -f1 "$TMP_PKGS" | sort -u | wc -l | tr -d ' ')"
if [ "$CHECKED_FILES" -eq 0 ] || [ "$MOD_COUNT" -eq 0 ]; then
  echo "FAILED: no compiled external modules or license files found to audit." >&2
  exit 1
fi

if [ "$FAILURES" -ne 0 ]; then
  echo "FAILED: $FAILURES license/notice audit violation(s) across $MOD_COUNT modules ($CHECKED_FILES root+nested files)." >&2
  exit 1
fi

echo "PASS: verified all $CHECKED_FILES root+nested LICENSE/COPYING/NOTICE files across $MOD_COUNT compiled modules (darwin/arm64 + darwin/amd64) byte-for-byte against THIRD_PARTY_NOTICES.md."
