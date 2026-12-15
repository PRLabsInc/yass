# `yass` Hands-On Test Plan

This guide walks through testing `yass` deterministically on macOS against a local Lima Ubuntu 24.04 VM (`yass-dev`) or a remote Ubuntu 24.04 VPS / AWS EC2 host.

---

## 0. Automated Unit & Race Tests

```bash
cd /path/to/yass
go vet ./...
go test -race -count=5 ./...
```

---

## 1. Build & Bootstrap a Host

```bash
make build && make build-linux
./bin/yass init ubuntu@<server-ip> --identity <key.pem>
./bin/yass status
```

Or locally with Lima:
```bash
./bin/yass init --lima yass-dev
./bin/yass status
```

Verify `yass status` shows the actual active runtime (`microVM`, `gVisor`, or `container`).

---

## 2. Configure Off-Box AI Credential (Zero Keys Inside Sandboxes)

Store one credential per provider on the host (encrypted with AES-256-GCM):

```bash
./bin/yass accounts add anthropic --label owner --key "$ANTHROPIC_API_KEY"
./bin/yass accounts ls
```

Verify inside a sandbox that only a scoped `yass_sbx_...` placeholder token and `*_BASE_URL` are present:

```bash
./bin/yass new proxy-check
./bin/yass exec proxy-check "env | grep -E 'ANTHROPIC|OPENAI|GEMINI|MISTRAL|MOONSHOT' | sort"
./bin/yass rm proxy-check
```

---

## 3. Build Warm Snapshot & Run Agents

```bash
./bin/yass setup
./bin/yass run "Build a hello world HTTP server in /workspace on port 3000 with tests and run them"
```

Verify:
1. If the agent leaves port `3000` listening, `yass run` detects it via `/proc/net/tcp` and forwards `http://localhost:3000`.
2. On HTTP `429`, `yassd` backs off and retries the same credential and surfaces `X-Yass-RateLimit-Wait-Ms`.

---

## 4. Verify Isolation, `--network deny`, and Benchmarks

```bash
./scripts/e2e_fresh_vps.sh ubuntu@<server-ip> --identity <key.pem>
./bin/yass bench start --n 20
```
