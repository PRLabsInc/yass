#!/usr/bin/env bash
set -euo pipefail

if [ $# -lt 1 ]; then
  echo "Usage: $0 <user@host> [--identity <key>]" >&2
  exit 1
fi

TARGET="$1"
shift || true

SSH_OPTS=(-o BatchMode=yes -o StrictHostKeyChecking=accept-new -o ConnectTimeout=5)
ARGS=("$@")
for ((i=0; i<${#ARGS[@]}; i++)); do
  if [ "${ARGS[$i]}" = "--identity" ] && [ $((i+1)) -lt ${#ARGS[@]} ]; then
    SSH_OPTS+=(-i "${ARGS[$((i+1))]}")
  fi
done

echo "→ Step 1: Bootstrap fresh Ubuntu 24.04 host ($TARGET)"
yass init "$TARGET" --name e2e-vps "$@"
yass status

echo "→ Step 2: Create sandbox, start HTTP server on :3000, verify localhost forward"
yass rm e2e-web >/dev/null 2>&1 || true
yass rm e2e-deny >/dev/null 2>&1 || true
yass new e2e-web --image alpine:latest
yass exec e2e-web "nohup sh -c 'while true; do printf \"HTTP/1.1 200 OK\r\nContent-Length: 11\r\nConnection: close\r\n\r\nyass-e2e-ok\" | nc -l -p 3000 >/dev/null; done' >/dev/null 2>&1 &"

yass forward e2e-web 3000 18300 &
FWD_PID=$!
trap 'kill $FWD_PID 2>/dev/null || true; yass rm e2e-web >/dev/null 2>&1 || true; yass rm e2e-deny >/dev/null 2>&1 || true' EXIT

BODY=""
for _ in $(seq 1 15); do
  if BODY=$(curl -fsS --max-time 2 http://127.0.0.1:18300 2>/dev/null); then
    break
  fi
  sleep 1
done
if [ "$BODY" != "yass-e2e-ok" ]; then
  echo "FAIL: expected yass-e2e-ok, got: $BODY" >&2
  exit 1
fi
echo "✓ Preview URL returned: $BODY"

echo "→ Step 3: Verify --network deny blocks public internet AND still reaches AI proxy"
yass new e2e-deny --image alpine:latest --network deny
if yass exec e2e-deny "wget -T 3 -qO- https://example.com >/dev/null 2>&1"; then
  echo "FAIL: --network deny sandbox reached public internet" >&2
  yass rm e2e-deny || true
  exit 1
fi
echo "✓ --network deny blocked public internet egress"

PROXY_OUT=$(yass exec e2e-deny "wget -T 3 -S -O- --header=\"x-api-key: \$ANTHROPIC_API_KEY\" http://host.yass.internal:7743/anthropic/v1/messages 2>&1 || true")
if ! echo "$PROXY_OUT" | grep -qE "HTTP/1\.[01] (200|401|503)"; then
  echo "FAIL: --network deny sandbox could not reach host AI proxy: $PROXY_OUT" >&2
  yass rm e2e-deny || true
  exit 1
fi
echo "✓ --network deny sandbox reached host AI proxy"
yass rm e2e-deny
kill "$FWD_PID" 2>/dev/null || true
yass rm e2e-web >/dev/null 2>&1 || true

echo "→ Step 4: Reboot host and verify yassd + isolation survive reboot"
ssh "${SSH_OPTS[@]}" "$TARGET" "sudo reboot" >/dev/null 2>&1 || true
sleep 8
REBOOT_OK=0
for _ in $(seq 1 30); do
  if yass status >/dev/null 2>&1; then
    REBOOT_OK=1
    break
  fi
  sleep 3
done
if [ "$REBOOT_OK" -ne 1 ]; then
  echo "FAIL: yassd did not recover after host reboot" >&2
  exit 1
fi
yass new e2e-deny --image alpine:latest --network deny
PROXY_POST=$(yass exec e2e-deny "wget -T 3 -S -O- --header=\"x-api-key: \$ANTHROPIC_API_KEY\" http://host.yass.internal:7743/anthropic/v1/messages 2>&1 || true")
if ! echo "$PROXY_POST" | grep -qE "HTTP/1\.[01] (200|401|503)"; then
  echo "FAIL: post-reboot --network deny sandbox could not reach host AI proxy: $PROXY_POST" >&2
  yass rm e2e-deny || true
  exit 1
fi
yass rm e2e-deny
echo "✓ Post-reboot recovery & proxy check passed"

echo "✓ ALL E2E CHECKS PASSED"
