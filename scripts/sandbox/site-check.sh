#!/bin/sh
set -eu
out="${1:-site-check}"
page="${2:-/}"
root="$(cd "$(dirname "$0")/../.." && pwd)"
box="site-check-$$"
trap 'yass rm "$box" >/dev/null 2>&1 || true' EXIT INT TERM
yass new "$box" --browser --memory 3072 >/dev/null
(cd "$root" && tar -cf - site scripts/lib scripts/site) | yass cp - "$box:/workspace/yass" >/dev/null
status=0
yass exec "$box" --timeout 600 --workdir /workspace/yass -- "SHOT_WIDTHS=${SHOT_WIDTHS:-1280,768,375} SHOT_HEIGHT=${SHOT_HEIGHT:-900} node scripts/site/shots.mjs /workspace/yass/site /workspace/out '$page'" || status=$?
rm -rf "$out"
yass cp "$box:/workspace/out" "$out"
exit "$status"
