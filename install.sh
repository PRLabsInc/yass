#!/usr/bin/env sh
set -eu

BASE_URL="${YASS_DOWNLOAD_URL:-https://yass-2rn.pages.dev/dl}"
INSTALL_DIR="${YASS_INSTALL_DIR:-/usr/local/bin}"

OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
case "$OS" in
  darwin|linux) ;;
  *) echo "yass runs on macOS and Linux. Unsupported OS: $OS" >&2; exit 1 ;;
esac
ARCH="$(uname -m)"
case "$ARCH" in
  x86_64|amd64) ARCH="amd64" ;;
  arm64|aarch64) ARCH="arm64" ;;
  *) echo "Unsupported architecture: $ARCH" >&2; exit 1 ;;
esac

echo "Installing yass for ${OS}/${ARCH}..."

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

TARBALL="yass_${OS}_${ARCH}.tar.gz"
curl -fsSL "${BASE_URL}/${TARBALL}" -o "${TMP}/${TARBALL}"
curl -fsSL "${BASE_URL}/checksums.txt" -o "${TMP}/checksums.txt"

EXPECTED="$(grep " ${TARBALL}\$" "${TMP}/checksums.txt" | cut -d' ' -f1)"
if [ -z "$EXPECTED" ]; then
  echo "No checksum published for ${TARBALL}" >&2
  exit 1
fi
if command -v sha256sum >/dev/null 2>&1; then
  ACTUAL="$(sha256sum "${TMP}/${TARBALL}" | cut -d' ' -f1)"
elif command -v shasum >/dev/null 2>&1; then
  ACTUAL="$(shasum -a 256 "${TMP}/${TARBALL}" | cut -d' ' -f1)"
else
  echo "Cannot check the download: neither sha256sum nor shasum is installed. Install one of them and run this again." >&2
  exit 1
fi
if [ "$EXPECTED" != "$ACTUAL" ]; then
  echo "Checksum mismatch for ${TARBALL}" >&2
  exit 1
fi

tar -xzf "${TMP}/${TARBALL}" -C "$TMP"

SUDO=""
mkdir -p "$INSTALL_DIR" 2>/dev/null || true
if [ ! -d "$INSTALL_DIR" ] || [ ! -w "$INSTALL_DIR" ]; then
  SUDO="sudo"
fi
$SUDO mkdir -p "$INSTALL_DIR"
for f in yass yassd-linux-amd64 yassd-linux-arm64; do
  $SUDO install -m 0755 "${TMP}/${f}" "${INSTALL_DIR}/${f}"
done

echo "✓ Installed yass to ${INSTALL_DIR}/yass"
echo ""
echo "Next steps:"
if [ -e /proc/sys/fs/binfmt_misc/WSLInterop ] || grep -qi microsoft /proc/version 2>/dev/null; then
  echo "  yass init --local"
else
  echo "  yass init root@<your-linux-server>"
fi
echo "  yass accounts login claude"
echo "  yass run \"Build a web app and verify tests\""
