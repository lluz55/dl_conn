#!/usr/bin/env bash
# Builds web/vendor/dl-link-<version>.mjs, the dl-link browser client, from a
# checkout of dl_framework_nostr. The output is committed: the page loads no
# third-party code at runtime.
#
# Usage: scripts/vendor-dl-link.sh [path-to-dl_framework_nostr]
# ESBUILD may name an esbuild binary; by default it comes from nixpkgs.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
lib="${1:-${DL_FRAMEWORK_DIR:-$root/../dl_framewoek_nostr}}"
js="$lib/clients/js"
[ -f "$js/src/link/index.ts" ] || { echo "dl-link client not found in $js" >&2; exit 1; }
[ -d "$js/node_modules" ] || { echo "run 'pnpm install --frozen-lockfile' in $js first" >&2; exit 1; }
version="$(sed -n 's/^ *"version": *"\([^"]*\)".*/\1/p' "$js/package.json" | head -n 1)"

if [ -n "${ESBUILD:-}" ]; then
  esbuild=("$ESBUILD")
else
  esbuild=(nix shell nixpkgs#esbuild -c esbuild)
fi

out="$root/web/vendor/dl-link-$version.mjs"
# Relative to the library, so the output does not depend on where it lives.
(cd "$js" && printf 'export * from "./src/link/index.ts";\nexport * from "./src/link/browser.ts";\n' |
  "${esbuild[@]}" --bundle --minify --format=esm --target=es2022 --legal-comments=inline \
    --loader=ts --sourcefile=entry.ts) >"$out"
echo "wrote $out"
