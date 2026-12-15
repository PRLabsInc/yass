#!/bin/sh
set -eu
snapshot="${YASS_RENDER_SNAPSHOT:-render-tools}"
box="render-tools-$$"
trap 'yass rm "$box" >/dev/null 2>&1 || true' EXIT INT TERM
yass new "$box" --browser --memory 4096 >/dev/null
yass exec "$box" --timeout 1700 -- 'export DEBIAN_FRONTEND=noninteractive; apt-get update >/dev/null && apt-get install -y --no-install-recommends ffmpeg >/dev/null && ffmpeg -version | head -1'
yass snapshot save "$box" "$snapshot"
