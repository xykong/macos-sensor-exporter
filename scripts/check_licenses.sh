#!/usr/bin/env bash
set -euo pipefail

# L0 License Purity & Complete Root+Nested Notice/License Artifact Gate:
# 1. Verifies zero forbidden GPL/LGPL/AGPL modules in go.mod or compiled target graphs (arm64 & amd64).
# 2. Walks EVERY linked package directory up to its module root across darwin/arm64 and darwin/amd64,
#    failing immediately if any directory enumeration fails, inspecting EVERY root and nested
#    LICENSE*, COPYING*, and NOTICE* file (e.g. vendored gddo/LICENSE, LICENSE.libyaml).
# 3. Verifies zero GPL boilerplate or SPDX GPL identifiers in repository sources.
# 4. Performs exact bidirectional set equality and raw-byte verbatim verification between discovered
#    upstream files and THIRD_PARTY_NOTICES.md (manifest SHA256 rows + fenced verbatim blocks, with
#    no blank-line or line-ending normalization; allows a single closing-fence LF only when upstream
#    lacks a trailing LF).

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

if ! command -v python3 >/dev/null 2>&1; then
  echo "FAILED: python3 is required for exact raw-byte notice verification." >&2
  exit 1
fi

TMP_PKGS="$(mktemp)"
TMP_MODS="$(mktemp)"
TMP_FIND="$(mktemp)"
TMP_FILES="$(mktemp)"
trap 'rm -f "$TMP_PKGS" "$TMP_MODS" "$TMP_FIND" "$TMP_FILES"' EXIT

for arch in arm64 amd64; do
  if ! CGO_ENABLED=1 GOOS=darwin GOARCH="$arch" \
    go list -deps -f '{{if and .Module (not .Module.Main)}}{{.Module.Path}}	{{.Module.Version}}	{{.Module.Dir}}	{{.Dir}}{{end}}' . >> "$TMP_PKGS"; then
    echo "FAIL: go list -deps failed for darwin/$arch" >&2
    exit 1
  fi
done

LC_ALL=C sort -u "$TMP_PKGS" -o "$TMP_PKGS"

# Walk each linked package directory up to its module root using explicit checked temp files
# (never process substitution, which hides find failures from set -euo pipefail).
while IFS=$'\t' read -r mod ver mod_dir pkg_dir; do
  [ -z "$mod" ] && continue
  if [ -z "$mod_dir" ] || [ ! -d "$mod_dir" ]; then
    echo "FAIL: module directory unavailable for $mod@$ver (run 'go mod download')" >&2
    exit 1
  fi
  if [ -z "$pkg_dir" ] || [ ! -d "$pkg_dir" ]; then
    echo "FAIL: package directory unavailable for $mod@$ver ($pkg_dir)" >&2
    exit 1
  fi
  cur="$pkg_dir"
  while true; do
    : > "$TMP_FIND"
    if ! find "$cur" -maxdepth 1 -type f \( -iname 'license*' -o -iname 'copying*' -o -iname 'notice*' \) > "$TMP_FIND"; then
      echo "FAIL: directory enumeration failed in $cur (module $mod@$ver)" >&2
      exit 1
    fi
    LC_ALL=C sort "$TMP_FIND" -o "$TMP_FIND"
    while IFS= read -r lfile; do
      [ -z "$lfile" ] && continue
      rel="${lfile#$mod_dir/}"
      printf '%s\t%s\t%s\t%s\n' "$mod" "$ver" "$rel" "$lfile" >> "$TMP_FILES"
    done < "$TMP_FIND"
    if [ "$cur" = "$mod_dir" ]; then
      break
    fi
    next="$(dirname "$cur")"
    if [ "$next" = "$cur" ]; then
      echo "FAIL: walked outside module root $mod_dir from $pkg_dir ($mod@$ver)" >&2
      exit 1
    fi
    cur="$next"
  done
done < "$TMP_PKGS"

LC_ALL=C sort -u "$TMP_FILES" -o "$TMP_FILES"
cut -f1,2 "$TMP_PKGS" | LC_ALL=C sort -u > "$TMP_MODS"

FAILURES=0

# Ensure every compiled external module has at least one LICENSE/COPYING file.
while IFS=$'\t' read -r mod ver; do
  [ -z "$mod" ] && continue
  if ! awk -F'\t' -v m="$mod" -v v="$ver" '$1==m && $2==v && tolower($3) ~ /(^|\/)(license|copying)/ { found=1 } END { exit !found }' "$TMP_FILES"; then
    echo "FAIL: no LICENSE/COPYING file discovered for compiled module $mod@$ver" >&2
    FAILURES=$((FAILURES + 1))
  fi
done < "$TMP_MODS"

# Verify permissive license text for every discovered LICENSE/COPYING file.
while IFS=$'\t' read -r mod ver rel lfile; do
  [ -z "$mod" ] && continue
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
done < "$TMP_FILES"

if [ "$FAILURES" -ne 0 ]; then
  echo "FAILED: $FAILURES permissive-license policy violation(s)." >&2
  exit 1
fi

# Exact bidirectional set equality + SHA256 + raw-byte verbatim fenced block verification
# (zero blank-line or CRLF normalization; fence-closing LF permitted ONLY when upstream lacks trailing LF).
python3 - "$TMP_FILES" "$TMP_MODS" "$ROOT_DIR/THIRD_PARTY_NOTICES.md" <<'PYEOF'
import hashlib, pathlib, re, sys

files_tsv, mods_tsv, notices_path = sys.argv[1], sys.argv[2], pathlib.Path(sys.argv[3])

discovered = {}
with open(files_tsv, "r", encoding="utf-8") as f:
    for line in f:
        line = line.rstrip("\n")
        if not line:
            continue
        mod, ver, rel, path = line.split("\t", 3)
        discovered[(mod, ver, rel)] = pathlib.Path(path)

mods = set()
with open(mods_tsv, "r", encoding="utf-8") as f:
    for line in f:
        line = line.rstrip("\n")
        if line:
            mods.add(tuple(line.split("\t", 1)))

if not discovered or not mods:
    sys.stderr.write("FAILED: no compiled external modules or license files found to audit.\n")
    sys.exit(1)

doc = notices_path.read_bytes()

# 1. Parse all manifest table rows.
manifest = {}
manifest_re = re.compile(rb"^\| `([^`]+)` \| `([^`]+)` \| `([^`]+)` \| `([0-9a-f]{64})` \|$", re.MULTILINE)
for m in manifest_re.finditer(doc):
    key = (m.group(1).decode("utf-8"), m.group(2).decode("utf-8"), m.group(3).decode("utf-8"))
    digest = m.group(4).decode("utf-8")
    if key in manifest:
        sys.stderr.write(f"FAIL: duplicate manifest row in THIRD_PARTY_NOTICES.md for {key}\n")
        sys.exit(1)
    manifest[key] = digest

# 2. Parse all verbatim fenced text sections preserving exact raw bytes (no line-ending/blank-line stripping).
sections = {}
sec_re = re.compile(
    rb"^### `([^`]+)` \(`([^`]+)`\) \xe2\x80\x94 `([^`]+)`\n\n```text\n(.*?)\n```\n",
    re.MULTILINE | re.DOTALL,
)
for m in sec_re.finditer(doc):
    key = (m.group(1).decode("utf-8"), m.group(2).decode("utf-8"), m.group(3).decode("utf-8"))
    # Include the newline right before closing ``` since fenced blocks terminate on a newline.
    body = m.group(4) + b"\n"
    if key in sections:
        sys.stderr.write(f"FAIL: duplicate verbatim section in THIRD_PARTY_NOTICES.md for {key}\n")
        sys.exit(1)
    sections[key] = body

errors = []
disc_keys = set(discovered.keys())
man_keys = set(manifest.keys())
sec_keys = set(sections.keys())

for k in sorted(disc_keys - man_keys):
    errors.append(f"missing manifest row for discovered file {k[0]}@{k[1]}/{k[2]}")
for k in sorted(man_keys - disc_keys):
    errors.append(f"stale/extra manifest row not in compiled graph: {k[0]}@{k[1]}/{k[2]}")
for k in sorted(disc_keys - sec_keys):
    errors.append(f"missing verbatim section for discovered file {k[0]}@{k[1]}/{k[2]}")
for k in sorted(sec_keys - disc_keys):
    errors.append(f"stale/extra verbatim section not in compiled graph: {k[0]}@{k[1]}/{k[2]}")

exact_raw = 0
fence_lf_only = 0
for k in sorted(disc_keys & man_keys & sec_keys):
    raw = discovered[k].read_bytes()
    actual_sha = hashlib.sha256(raw).hexdigest()
    if manifest[k] != actual_sha:
        errors.append(f"SHA256 mismatch for {k[0]}@{k[1]}/{k[2]}: doc={manifest[k]} upstream={actual_sha}")
        continue
    sec_body = sections[k]
    if raw.endswith(b"\n"):
        if sec_body != raw:
            errors.append(f"raw-byte verbatim mismatch for {k[0]}@{k[1]}/{k[2]} (doc={len(sec_body)}B upstream={len(raw)}B)")
        else:
            exact_raw += 1
    else:
        if sec_body != raw + b"\n":
            errors.append(f"raw-byte verbatim mismatch (no-trailing-LF upstream) for {k[0]}@{k[1]}/{k[2]} (doc={len(sec_body)}B upstream={len(raw)}B)")
        else:
            fence_lf_only += 1

if errors:
    for e in errors:
        sys.stderr.write(f"FAIL: {e}\n")
    sys.stderr.write(f"FAILED: {len(errors)} license/notice audit violation(s) across {len(mods)} modules ({len(disc_keys)} root+nested files).\n")
    sys.exit(1)

print(
    f"PASS: verified all {len(disc_keys)} root+nested LICENSE/COPYING/NOTICE files across {len(mods)} compiled modules "
    f"(darwin/arm64 + darwin/amd64) against THIRD_PARTY_NOTICES.md "
    f"({exact_raw}/{len(disc_keys)} exact raw bytes, {fence_lf_only}/{len(disc_keys)} exact raw bytes + closing-fence LF for upstream files lacking trailing LF; bidirectional set equality verified)."
)
PYEOF
