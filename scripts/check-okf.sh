#!/usr/bin/env sh
set -eu

root=${1:-docs/okf}
if [ ! -d "$root" ]; then
  echo "OKF root not found: $root" >&2
  exit 1
fi

fail=0
find "$root" -type f -name '*.md' | sort | while IFS= read -r file; do
  first=$(sed -n '1p' "$file")
  if [ "$first" != "---" ]; then
    echo "$file: missing YAML frontmatter" >&2
    fail=1
  fi
  if ! sed -n '2,/^---$/p' "$file" | grep -q '^type:'; then
    echo "$file: frontmatter missing required type field" >&2
    fail=1
  fi
  if [ "$fail" -ne 0 ]; then
    exit 1
  fi
done
