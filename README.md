# yass

**Every AI agent, its own sandbox. On your own server.**

yass runs AI coding and browser agents in isolated Linux sandboxes on a server you own or rent. Your laptop sends commands over one SSH tunnel, nothing listens on the public internet, and your model keys stay on the server instead of inside a sandbox.

It is built to be used from inside an agent: add it to Claude Code, Codex or Cursor as an MCP server and ask for a sandbox in plain words. There is also a CLI, an HTTP API, and a Mac app.

Website: [yass.prlabs.si](https://yass.prlabs.si)

## What you get

- **One sandbox per agent.** Each one is a separate Linux machine under gVisor, with its own files, processes and network.
- **Keys stay on the server.** A sandbox gets a scoped token that only works through a proxy on the server. The real key never enters it.
- **Internet is your call.** `--network deny` starts a sandbox with no route out that can still reach its model through the proxy.
- **Snapshot once, fork many.** Install your tools once, save a snapshot, and start any number of copies from it.
- **A browser the agent can drive.** `--browser` adds Chromium, element-level browser tools and a desktop you can watch live.
- **Playback.** Every command sent to a sandbox is recorded with its output and the files it changed, so you can step back through a run and see which step wrote each line. File history needs git in the sandbox, which `yass setup` installs.
- **Your hardware.** Any Ubuntu or Debian server, an AWS instance yass starts and stops for you, a Lima VM on a Mac, or WSL2.

## Install

```bash
curl -fsSL https://yass.prlabs.si/install.sh | sh
```

This installs the `yass` command on macOS or Linux and checks the download against its published SHA-256. A Mac app that installs the same command is on the [website](https://yass.prlabs.si/#mac). To build it yourself, see [Build from source](#build-from-source).

## Set up a server

Pick one. Each command installs Docker, gVisor and the yass server (`yassd`) on the target and connects your CLI to it.

```bash
yass init user@your-server          # an Ubuntu or Debian machine you can SSH into
yass init --lima yass-dev           # a Lima VM on this Mac
yass init --local                   # this Linux machine, or Windows with WSL2
yass server up --aws                # a new AWS EC2 instance; `yass server down` terminates it
```

`yass server up --aws` leaves SSH on the new instance open to any address, with key-only login. Pass `--ssh-from <ip|cidr>` to limit it.

Then build the image new sandboxes start from, and check the result:

```bash
yass setup              # Node, git and Claude Code
yass setup --browser    # optional: Chromium and a desktop
yass status
```

To try it on a Mac at no cost:

```bash
brew install lima
limactl start --name yass-dev --cpus 2 --memory 4 template://ubuntu-24.04
yass init --lima yass-dev
```

## Connect your agent

```bash
claude mcp add --scope user yass -- yass mcp     # Claude Code
codex mcp add yass -- yass mcp                   # OpenAI Codex
```

For Cursor, add this to `~/.cursor/mcp.json`:

```json
{
  "mcpServers": {
    "yass": { "command": "yass", "args": ["mcp"] }
  }
}
```

Then ask for what you want, for example "run the tests in a sandbox with no internet". The agent creates the sandbox, copies your code in, runs it, and removes it.

## Use it from the terminal

```bash
yass new box --network deny           # create a sandbox with no internet
yass cp ./app box:/workspace/app      # copy a folder in
yass exec box "cd /workspace/app && npm test"
yass playback box                     # what ran, and what each step changed
yass snapshot save box ready          # save it
yass fork ready box-2                 # start a copy
yass rm box
```

`yass help` lists every command. The same operations are available over HTTP ([api/openapi.yaml](api/openapi.yaml)) and in the Python and TypeScript clients under [sdk/](sdk).

### Model keys and other secrets

```bash
yass accounts login claude                                  # sign in through the browser
yass accounts add anthropic                                 # or paste a key at a hidden prompt
yass secrets add GITHUB_TOKEN --allow-hosts api.github.com  # any other API token
```

Credentials are encrypted on the server with AES-256-GCM. A sandbox receives a placeholder, and the proxy swaps in the real value only for requests to the hosts you allowed. Secrets work for clients that send their requests through `$YASS_SECRET_PROXY`; yass does not intercept other HTTPS traffic.

## Isolation

`yass status` reports which runtime your server is using.

| Runtime | How it runs | Status |
| :--- | :--- | :--- |
| gVisor | Docker or containerd with `runsc`, all capabilities dropped, no new privileges, a process limit | Run on Ubuntu 24.04 and Debian 12 on AWS, and on Lima |
| container | The same limits without gVisor | Fallback when gVisor cannot be installed |
| microVM | Cloud Hypervisor with copy-on-write disks | Implemented and unit-tested, not yet run on real KVM hardware |

On the gVisor and container runtimes, sandboxes cannot reach each other or the server, except for the model and secret proxy, and the cloud metadata address is blocked. This has been run on Docker with gVisor; it has not been run on the microVM runtime.

## What it does not do yet

- Run a fleet: one `yassd` manages one server.
- Publish the SDKs as packages. They are single files in this repository.
- Provide public HTTPS URLs for a sandbox. `yass forward --public` uses your own `ngrok`.
- Record interactive `yass ssh` sessions or browser actions in Playback.
- Run verified on Arch, Fedora or Windows with WSL2. The install paths exist but have not been run on real machines.

## Build from source

You need Go 1.27 or later.

```bash
make build          # bin/yass, bin/yassd, bin/yass-guest
make build-linux    # dist/yassd-linux-amd64 and -arm64, which `yass init` uploads to a server
go vet ./...
go test -race -count=5 ./...
```

The Mac app needs Xcode's Swift toolchain: `mac/build.sh <output-folder>`.

[TESTING.md](TESTING.md) walks through a hands-on check against a real server.

## Repository layout

| Path | What it holds |
| :--- | :--- |
| `cmd/yass` | The CLI and the MCP server entry point |
| `cmd/yassd` | The server that runs on your machine and manages sandboxes |
| `cmd/yass-guest` | The agent that runs inside a microVM sandbox |
| `internal/` | Sandbox runtimes, the API, the key proxy, Playback, server setup, AWS |
| `mac/` | The Mac app and its updater |
| `sdk/` | Python and TypeScript clients |
| `api/` | The OpenAPI description |
| `site/`, `scripts/` | The website and the scripts that build it |

## Security

Please report vulnerabilities privately. See [SECURITY.md](SECURITY.md).

## Contributing

Issues and pull requests are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

Apache License 2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).

yass is made by [prlabs](https://prlabs.si).
