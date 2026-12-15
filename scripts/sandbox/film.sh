#!/bin/sh
set -eu
out="${1:-playback.mp4}"
seconds="${2:-19}"
fps="${3:-30}"
snapshot="${YASS_RENDER_SNAPSHOT:-render-tools}"
page="${FILM_PAGE:-film.html}"
stills="${FILM_STILLS:-}"
root="$(cd "$(dirname "$0")/../.." && pwd)"
box="film-$$"
if ! yass snapshot ls | grep -q "$snapshot"; then
  echo "snapshot $snapshot is missing: run scripts/sandbox/render-tools.sh once" >&2
  exit 1
fi
trap 'yass rm "$box" >/dev/null 2>&1 || true' EXIT INT TERM
yass new "$box" --from "$snapshot" --browser --memory 4096 --network deny >/dev/null
(cd "$root" && tar -cf - scripts/lib scripts/film) | yass cp - "$box:/workspace/yass" >/dev/null
if [ -n "$stills" ]; then
  yass exec "$box" --timeout 600 --workdir /workspace/yass -- "FILM_PAGE=$page node scripts/film/render.mjs /workspace/yass/scripts/film stills $stills /workspace/stills"
  rm -rf "$out"
  yass cp "$box:/workspace/stills" "$out"
  exit 0
fi
yass exec "$box" --timeout 1700 --workdir /workspace/yass -- "FILM_PAGE=$page node scripts/film/render.mjs /workspace/yass/scripts/film film $seconds $fps /workspace/film.mp4"
yass cp "$box:/workspace/film.mp4" "$out"
