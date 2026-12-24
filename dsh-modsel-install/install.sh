#!/usr/bin/env bash
# Persistent install for the grouped model-selection modal.
# Run WITH your own user permissions (this is meant to be executed by you,
# not by the agent sandbox, which cannot write outside the session workspace).
#
# What it does:
#   1. Copies the @dl/modsel package into the harness node_modules.
#   2. Appends an `insert` row to the web profile's cordis.patch.yml so the
#      plugin mounts on every boot (and live via HMR) — surviving restarts.
#
# After running: refresh the harness web UI. To remove, delete the package dir
# and the `model-selection-modal` insert block, then refresh.

set -euo pipefail

SRC="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
HARNESS=/home/lluz/.local/opt/dsh/node_modules
PKG_DST="$HARNESS/@dl/modsel"
PATCH=/home/lluz/.dsh/profiles/web/cordis.patch.yml

echo "==> Installing package into $PKG_DST"
mkdir -p "$PKG_DST"
cp "$SRC/package.json" "$SRC/index.js" "$SRC/client.js" "$PKG_DST/"

if grep -q "model-selection-modal" "$PATCH" 2>/dev/null; then
  echo "==> Patch entry already present in $PATCH (skipping append)."
else
  echo "==> Appending insert row to $PATCH"
  cat >> "$PATCH" <<'YAML'

# --- grouped model-selection modal (@dl/modsel) ---
- insert:
    - id: model-selection-modal
      name: '@dl/modsel'
      config: {}
YAML
fi

echo "==> Done. Refresh the harness web UI."
echo "   If both the old (dynamic) and new modal appear, stop the dynamic one:"
echo "   tell the agent: 'stop the dynamic modsel-1 plugin'."
