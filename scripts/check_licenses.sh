#!/usr/bin/env bash
set -euo pipefail

# L0 License Purity & Complete Root+Nested Notice/License Artifact Gate:
# 1. Verifies zero forbidden GPL/LGPL/AGPL modules in go.mod or compiled target graphs (arm64 & amd64),
#    explicitly failing on command/grep execution errors (never confusing exit >1 with no-match).
# 2. Walks EVERY linked package directory up to its module root across darwin/arm64 and darwin/amd64,
#    failing immediately if any directory enumeration fails, inspecting EVERY root and nested
#    LICENSE*, COPYING*, and NOTICE* file (e.g. vendored gddo/LICENSE, LICENSE.libyaml).
# 3. Verifies zero GPL boilerplate or SPDX GPL identifiers in repository sources.
# 4. Strictly parses EVERY line of the manifest table and EVERY section of THIRD_PARTY_NOTICES.md,
#    enforcing exact bidirectional set equality and raw-byte verbatim verification (no blank-line or
#    line-ending normalization; allows a single closing-fence LF only when upstream lacks trailing LF).

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

echo "[license-check] Auditing go.mod, linked arm64/amd64 packages, and all root+nested LICENSE/NOTICE files..."

if [ ! -f "$ROOT_DIR/THIRD_PARTY_NOTICES.md" ]; then
  echo "FAILED: THIRD_PARTY_NOTICES.md is missing." >&2
  exit 1
fi

if ! command -v python3 >/dev/null 2>&1; then
  echo "FAILED: python3 is required for exact raw-byte notice verification." >&2
  exit 1
fi

TMP_ALL_MODS="$(mktemp)"
TMP_GREP_OUT="$(mktemp)"
TMP_GREP_ERR="$(mktemp)"
TMP_PKGS="$(mktemp)"
TMP_MODS="$(mktemp)"
TMP_FIND="$(mktemp)"
TMP_FILES="$(mktemp)"
trap 'rm -f "$TMP_ALL_MODS" "$TMP_GREP_OUT" "$TMP_GREP_ERR" "$TMP_PKGS" "$TMP_MODS" "$TMP_FIND" "$TMP_FILES"' EXIT

# 1. Module graph audit: materialize full graph first and distinguish grep exit 0 (match), 1 (clean), >1 (error).
if ! go list -m all > "$TMP_ALL_MODS"; then
  echo "FAILED: go list -m all failed while auditing dependency graph!" >&2
  exit 1
fi
if [ ! -s "$TMP_ALL_MODS" ]; then
  echo "FAILED: go list -m all produced empty output!" >&2
  exit 1
fi

FORBIDDEN_MOD_REGEX='(iSMC|gosmc|gpl)'
GREP_RC=0
grep -iE "$FORBIDDEN_MOD_REGEX" "$TMP_ALL_MODS" >"$TMP_GREP_OUT" 2>"$TMP_GREP_ERR" || GREP_RC=$?
if [ "$GREP_RC" -eq 0 ]; then
  echo "FAILED: forbidden GPL-family module detected in dependency graph!" >&2
  cat "$TMP_GREP_OUT" >&2
  exit 1
elif [ "$GREP_RC" -ne 1 ]; then
  echo "FAILED: forbidden module scan failed (grep exit $GREP_RC):" >&2
  cat "$TMP_GREP_ERR" >&2
  exit 1
fi

# 2. Source header/SPDX scan: explicitly fail on grep errors (exit >1).
GREP_RC=0
grep -rnI -E "(GNU General Public License|GNU Lesser General Public License|GNU Affero General Public License|SPDX-License-Identifier:[[:space:]]*(A|L)?GPL)" cmd/ internal/ main.go >"$TMP_GREP_OUT" 2>"$TMP_GREP_ERR" || GREP_RC=$?
if [ "$GREP_RC" -eq 0 ]; then
  echo "FAILED: GPL/LGPL/AGPL header or SPDX identifier found in repository source files!" >&2
  cat "$TMP_GREP_OUT" >&2
  exit 1
elif [ "$GREP_RC" -ne 1 ]; then
  echo "FAILED: source license header scan failed (grep exit $GREP_RC):" >&2
  cat "$TMP_GREP_ERR" >&2
  exit 1
fi

# 3. Discover every linked package across darwin/arm64 and darwin/amd64.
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

# Verify permissive license text for every discovered LICENSE/COPYING file (failing on grep errors).
while IFS=$'\t' read -r mod ver rel lfile; do
  [ -z "$mod" ] && continue
  base_low="$(basename "$lfile" | tr '[:upper:]' '[:lower:]')"
  if [[ "$base_low" == license* || "$base_low" == copying* ]]; then
    GREP_RC=0
    grep -iE "(GNU General Public License|GNU Lesser General Public License|GNU Affero General Public License|AGPL|LGPL)" "$lfile" >/dev/null 2>"$TMP_GREP_ERR" || GREP_RC=$?
    if [ "$GREP_RC" -eq 0 ]; then
      echo "FAIL: copyleft license text detected in $mod@$ver ($rel)" >&2
      FAILURES=$((FAILURES + 1))
      continue
    elif [ "$GREP_RC" -ne 1 ]; then
      echo "FAIL: copyleft scan failed for $mod@$ver ($rel) (grep exit $GREP_RC): $(cat "$TMP_GREP_ERR")" >&2
      FAILURES=$((FAILURES + 1))
      continue
    fi

    GREP_RC=0
    grep -iE "(MIT License|Permission is hereby granted, free of charge|Apache License|Redistribution and use in source and binary forms|ISC License)" "$lfile" >/dev/null 2>"$TMP_GREP_ERR" || GREP_RC=$?
    if [ "$GREP_RC" -eq 1 ]; then
      echo "FAIL: unrecognized license in $mod@$ver ($rel)" >&2
      FAILURES=$((FAILURES + 1))
      continue
    elif [ "$GREP_RC" -ne 0 ]; then
      echo "FAIL: permissive license scan failed for $mod@$ver ($rel) (grep exit $GREP_RC): $(cat "$TMP_GREP_ERR")" >&2
      FAILURES=$((FAILURES + 1))
      continue
    fi
  fi
done < "$TMP_FILES"

if [ "$FAILURES" -ne 0 ]; then
  echo "FAILED: $FAILURES permissive-license policy violation(s)." >&2
  exit 1
fi

# Strict line-by-line manifest parsing + exhaustive section parsing + exact bidirectional set
# equality + SHA256 + raw-byte verbatim fenced block verification (zero blank-line or CRLF
# normalization; fence-closing LF permitted ONLY when upstream lacks trailing LF).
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

MAN_HDR = b"## Compiled Dependency License & Notice Manifest\n"
SEC_HDR = b"\n## Verbatim Upstream License & Notice Texts\n"

man_pos = doc.find(MAN_HDR)
sec_pos = doc.find(SEC_HDR)
if man_pos < 0 or sec_pos < 0 or sec_pos <= man_pos:
    sys.stderr.write("FAIL: THIRD_PARTY_NOTICES.md missing expected manifest or verbatim headings.\n")
    sys.exit(1)

manifest_block = doc[man_pos + len(MAN_HDR) : sec_pos]
verbatim_block = doc[sec_pos + len(SEC_HDR) :]

# 1. Strictly parse EVERY non-empty line in the manifest section (rejecting unparseable or extra rows
#    regardless of whitespace variation).
manifest = {}
header_seen = False
sep_seen = False
row_re = re.compile(rb"^\|\s*`([^`]+)`\s*\|\s*`([^`]+)`\s*\|\s*`([^`]+)`\s*\|\s*`([0-9a-f]{64})`\s*\|$")
header_re = re.compile(rb"^\|\s*Module\s*\|\s*Version\s*\|\s*File\s*\|\s*SHA256\s*\|$")
sep_re = re.compile(rb"^\|\s*-+\s*\|\s*-+\s*\|\s*-+\s*\|\s*-+\s*\|$")

for idx, raw_line in enumerate(manifest_block.split(b"\n"), start=1):
    if raw_line.strip() == b"":
        continue
    if not header_seen and header_re.match(raw_line):
        header_seen = True
        continue
    if header_seen and not sep_seen and sep_re.match(raw_line):
        sep_seen = True
        continue
    if not (header_seen and sep_seen):
        sys.stderr.write(f"FAIL: unexpected line before manifest table header (manifest line {idx}): {raw_line!r}\n")
        sys.exit(1)
    m = row_re.match(raw_line)
    if not m:
        sys.stderr.write(f"FAIL: malformed or non-canonical row in THIRD_PARTY_NOTICES.md manifest (line {idx}): {raw_line!r}\n")
        sys.exit(1)
    key = (m.group(1).decode("utf-8"), m.group(2).decode("utf-8"), m.group(3).decode("utf-8"))
    digest = m.group(4).decode("utf-8")
    if key in manifest:
        sys.stderr.write(f"FAIL: duplicate manifest row in THIRD_PARTY_NOTICES.md for {key}\n")
        sys.exit(1)
    manifest[key] = digest

# 2. Exhaustively parse the verbatim section from start to end so no stray heading or block is silently skipped.
sections = {}
pos = 0
n = len(verbatim_block)
sec_start_re = re.compile(rb"### `([^`]+)` \(`([^`]+)`\) \xe2\x80\x94 `([^`]+)`\n\n```text\n")

while pos < n:
    while pos < n and verbatim_block[pos : pos + 1] == b"\n":
        pos += 1
    if pos >= n:
        break
    m = sec_start_re.match(verbatim_block, pos)
    if not m:
        snippet = verbatim_block[pos : pos + 120]
        sys.stderr.write(f"FAIL: unexpected/malformed verbatim section header at byte offset {pos}: {snippet!r}\n")
        sys.exit(1)
    key = (m.group(1).decode("utf-8"), m.group(2).decode("utf-8"), m.group(3).decode("utf-8"))
    body_start = m.end()
    close_idx = verbatim_block.find(b"\n```\n", body_start)
    if close_idx < 0:
        if verbatim_block.endswith(b"\n```"):
            close_idx = len(verbatim_block) - 4
            next_pos = len(verbatim_block)
        else:
            sys.stderr.write(f"FAIL: unterminated fenced block for {key}\n")
            sys.exit(1)
    else:
        next_pos = close_idx + 5
    # Include the newline right before closing ``` since fenced blocks terminate on a newline.
    body = verbatim_block[body_start : close_idx + 1]
    if key in sections:
        sys.stderr.write(f"FAIL: duplicate verbatim section in THIRD_PARTY_NOTICES.md for {key}\n")
        sys.exit(1)
    sections[key] = body
    pos = next_pos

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
    f"({exact_raw}/{len(disc_keys)} exact raw bytes, {fence_lf_only}/{len(disc_keys)} exact raw bytes + closing-fence LF for upstream files lacking trailing LF; strict line-by-line bidirectional set equality verified)."
)
PYEOF
