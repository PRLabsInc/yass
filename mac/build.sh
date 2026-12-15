#!/bin/sh
set -eu
here="$(cd "$(dirname "$0")" && pwd)"
root="$(cd "$here/.." && pwd)"
out="${1:-$here/build}"
app="$out/yass.app"
version="$(git -C "$here" describe --tags --always 2>/dev/null || echo dev)"
build="${YASS_BUILD:-$(tr -d '[:space:]' < "$here/BUILD")}"
feed="${YASS_FEED:-}"
key="${YASS_PUBKEY:-$(tr -d '[:space:]' < "$here/release.pub")}"
commit="$(git -C "$here" rev-parse --short HEAD 2>/dev/null || echo unknown)"
built="$(date -u +%Y-%m-%d)"
pkg="github.com/PRLabsInc/yass"
flags="-s -w -X $pkg/internal/version.Version=$version"
bridge="$flags -X main.feedURL=$feed -X main.publicKey=$key -X main.appBuild=$build -X main.appCommit=$commit -X main.appBuilt=$built"

(cd "$here/app" && swift build -c release)
rm -rf "$app"
mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources"
cp "$here/app/Resources/yass.icns" "$app/Contents/Resources/yass.icns"
cp "$here/app/Resources/yass-mark.png" "$app/Contents/Resources/yass-mark.png"
cp -R "$here/app/Resources/providers" "$app/Contents/Resources/providers"
cp -R "$here/app/Resources/ai" "$app/Contents/Resources/ai"
cp "$here/app/.build/release/Yass" "$app/Contents/MacOS/yass"
mkdir -p "$app/Contents/Resources/bin"
(cd "$root" && go build -trimpath -ldflags "$flags" -o "$app/Contents/Resources/bin/yass" ./cmd/yass)
(cd "$root" && go build -trimpath -ldflags "$bridge" -o "$app/Contents/MacOS/yass-bridge" ./mac/bridge)
(cd "$root" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$flags" -o "$app/Contents/MacOS/yassd-linux-amd64" ./cmd/yassd)
(cd "$root" && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$flags" -o "$app/Contents/MacOS/yassd-linux-arm64" ./cmd/yassd)
cat > "$app/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleName</key><string>yass</string>
  <key>CFBundleDisplayName</key><string>yass</string>
  <key>CFBundleIdentifier</key><string>si.prlabs.yass</string>
  <key>CFBundleExecutable</key><string>yass</string>
  <key>CFBundleIconFile</key><string>yass</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleShortVersionString</key><string>${version#v}</string>
  <key>CFBundleVersion</key><string>${build}</string>
  <key>LSMinimumSystemVersion</key><string>14.0</string>
  <key>LSApplicationCategoryType</key><string>public.app-category.developer-tools</string>
  <key>NSHumanReadableCopyright</key><string>© 2026 prlabs, Inc. Apache License 2.0.</string>
  <key>NSHighResolutionCapable</key><true/>
  <key>NSAppTransportSecurity</key><dict><key>NSAllowsLocalNetworking</key><true/></dict>
</dict>
</plist>
PLIST
codesign --force --sign - "$app/Contents/MacOS/yassd-linux-amd64" 2>/dev/null || true
codesign --force --sign - "$app/Contents/MacOS/yassd-linux-arm64" 2>/dev/null || true
codesign --force --sign - "$app/Contents/MacOS/yass-bridge"
codesign --force --sign - "$app/Contents/Resources/bin/yass"
codesign --force --sign - "$app"
codesign --verify --deep --strict "$app"
echo "$app"
