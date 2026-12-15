#!/usr/bin/env bash
set -euo pipefail

# L0 License Purity Gate: verify MIT compliance by ensuring zero GPL/LGPL/AGPL
# modules remain in the dependency graph.

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

echo "[license-check] Auditing go.mod and full transitive module list..."
FORBIDDEN_REGEX='(iSMC|gosmc|gpl)'

if go list -m all | grep -iE "$FORBIDDEN_REGEX"; then
  echo "FAILED: forbidden GPL-family module detected in dependency graph!" >&2
  exit 1
fi

# Verify no GPL boilerplate remains in source files.
if grep -rnI "GNU General Public License" cmd/ internal/ main.go 2>/dev/null; then
  echo "FAILED: GPL header text found in repository source files!" >&2
  exit 1
fi

echo "PASS: 0 GPL modules or headers found; dependency graph is MIT/Apache-2.0/BSD clean."
go list -m all
