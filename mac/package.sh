#!/bin/sh
set -eu
here="$(cd "$(dirname "$0")" && pwd)"
out="${1:-$here/build}"
"$here/build.sh" "$out" >/dev/null
arch="$(uname -m)"
[ "$arch" = "x86_64" ] || arch="arm64"
dmg="$out/yass-$arch.dmg"
stage="$out/stage-dmg"
rm -rf "$stage" "$dmg"
mkdir -p "$stage"
ditto "$out/yass.app" "$stage/yass.app"
ln -s /Applications "$stage/Applications"
hdiutil create -volname "yass" -srcfolder "$stage" -ov -format UDZO -quiet "$dmg"
rm -rf "$stage"
echo "$dmg"
