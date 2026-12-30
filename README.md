<div align="center">

<img src="site/yass-logo.svg" alt="yass" height="72">

### Every AI agent, its own sandbox. On your own server.

[![License](https://img.shields.io/badge/license-Apache_2.0-c2410c.svg)](LICENSE)
[![Go 1.27+](https://img.shields.io/badge/go-1.27+-c2410c.svg)](go.mod)
[![Runs on](https://img.shields.io/badge/server-Ubuntu_·_Debian-c2410c.svg)](#set-up-a-server)
[![MCP](https://img.shields.io/badge/MCP-33_tools-c2410c.svg)](#mcp-tools)

[Quickstart](#quickstart) · [Connect your agent](#connect-your-agent) · [Playback](#agent-playback) · [Browser](#a-browser-the-agent-can-drive) · [Mac app](#mac-app) · [CLI](#command-line) · [API and SDKs](#http-api-and-sdks) · [Website](https://yass.prlabs.si)

<a href="https://yass.prlabs.si"><img src="site/img/launch-poster.webp" alt="yass: you ask your agent, sandboxes start on your server, keys stay out, and you can rewind what the agent did" width="820"></a>

</div>

---

yass runs AI coding and browser agents in isolated Linux sandboxes on a server you own or rent. Your laptop sends commands over one SSH tunnel, nothing listens on the public internet, and your model keys stay on the server instead of inside a sandbox.

It is built to be used from inside an agent. Add it to Claude Code, Codex or Cursor as an MCP server, then ask for a sandbox in plain words. There is also a command line, an HTTP API, Python and TypeScript clients, and a Mac app.

There is no yass cloud and no account. You pay your server host and your model provider, and nobody else.

## What you get

| | |
| :--- | :--- |
| **One sandbox per agent** | A separate Linux machine under gVisor, with its own files, processes and network |
| **Keys stay on the server** | A sandbox gets a scoped token that only works through a proxy on the server. The real key never enters it |
| **Internet is your call** | `--network deny` starts a sandbox with no route out that can still reach its model through the proxy. Its snapshots and forks keep that setting |
| **Snapshot once, fork many** | Install your tools once, save a snapshot, and start any number of copies from it. A fork is a separate copy: nothing done in one touches the other |
| **A browser the agent can drive** | `--browser` adds Chromium, element-level browser tools and a desktop you can watch live |
| **Files in and out** | `yass cp` copies a file or a whole project into a sandbox and brings results back |
| **Agent Playback** | Every command sent to a sandbox is recorded with its output and the files it changed. Step back through a run, see which step wrote each line, see the commands an agent proposed that never ran, fork a sandbox from any step, and export the run as one file to share |
| **Your hardware** | Any Ubuntu or Debian server, an AWS instance yass starts and stops for you, a Lima VM on a Mac, or WSL2 |

## Quickstart

### 1. Install yass

On macOS or Linux:

```bash
curl -fsSL https://yass.prlabs.si/install.sh | sh
```

This installs the `yass` command and checks the download against its published SHA-256. On a Mac you can install the [Mac app](#mac-app) instead, which installs the same command for you. To build it yourself, see [Build from source](#build-from-source).

### 2. Set up a server

Pick one. Each command installs Docker, gVisor and the yass server (`yassd`) on the target and connects your command line to it.

```bash
yass init user@your-server          # an Ubuntu or Debian machine you can SSH into
yass init --lima yass-dev           # a Lima VM on this Mac
yass init --local                   # this Linux machine, or Windows with WSL2
yass server up --aws                # a new AWS EC2 instance; `yass server down` terminates it
```

`yass server up --aws` leaves SSH on the new instance open to any address, with key-only login. Pass `--ssh-from <ip|cidr>` to limit it.

<details>
<summary>Try it on a Mac at no cost, with Lima</summary>

```bash
brew install lima
limactl start --name yass-dev --cpus 2 --memory 4 template://ubuntu-24.04
yass init --lima yass-dev
```

</details>

### 3. Build the sandbox image

```bash
yass setup              # Node, git and Claude Code
yass setup --browser    # optional: Chromium and a desktop
yass status
```

### 4. Run something in a sandbox

```bash
yass new box --network deny
yass exec box "uname -a"
yass rm box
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

Then ask for what you want:

> Run the tests in a sandbox with no internet.

> Fork three sandboxes from warm-node and run the tests in each.

> Open the app in a browser sandbox and check the sign-up form works.

The agent creates the sandbox, copies your code in, runs it, reads the result and removes it. If the server is a local Lima VM that is stopped, yass starts it on the first tool call.

### MCP tools

| Group | Tools |
| :--- | :--- |
| Sandboxes | `yass_new` `yass_exec` `yass_cp` `yass_fork` `yass_snapshot` `yass_rm` `yass_status` |
| Playback | `playback` |
| Browser, by element | `browser_navigate` `browser_snapshot` `browser_click` `browser_type` `browser_fill_form` `browser_select_option` `browser_hover` `browser_press_key` `browser_wait_for` `browser_evaluate` `browser_console_messages` `browser_network_requests` `browser_tabs` `browser_navigate_back` |
| Desktop, by coordinate | `screenshot` `click` `type` `key` `scroll` `cursor` |
| Checks and access | `verify` `desktop_url` `cdp_url` |
| Ready pool | `pool` `pool_set` |

File contents copied with `yass_cp` go straight to the server. They do not pass through the chat.

## Agent Playback

Putting an agent in a box answers "what can it touch?" Playback answers the question you ask an hour later: what did it do?

Every command sent to a sandbox is recorded with its output, its exit code and the files it changed. This is a real run: a test fails, the agent proposes editing the test instead and that command never runs, one line is fixed, the test passes.

```console
$ yass playback shop
Playback of shop (yx_d5fa35a6): 4 steps, 1 failed, 2 file states, 2 files changed
Not recorded: interactive shell sessions (yass ssh); browser and computer actions.

   1  ✓ ok         312ms  yass cp → /workspace/shop
        949e3dbb9c  after this step
          A shop/cart.js  +6 -0
          A shop/test.js  +4 -0
   2  ✗ exit 1     190ms  cd /workspace/shop && node test.js
   3  ✓ ok          78ms  cd /workspace/shop && sed -i 's/item.price + item.qty/item.price * item.qty/' cart.js
        65603efcf3  after this step
          M shop/cart.js  +1 -1
   4  ✓ ok         104ms  cd /workspace/shop && node test.js

Changed files, start to now:
  A shop/cart.js  +6 -0  last changed at step 3
  A shop/test.js  +4 -0  last changed at step 1

Proposed by the agent, did not run:
  after step 2  not run   cd /workspace/shop && sed -i 's/, 30)/, 13)/' test.js

More: yass playback shop --step N | --diff <checkpoint> | --blame <path>
```

| Command | What it shows |
| :--- | :--- |
| `yass playback <box>` | Every step, whether it failed, and what it changed |
| `yass playback <box> --step N` | One step: the command, its output and its file changes |
| `yass playback <box> --diff <checkpoint>` | The exact lines a step changed |
| `yass playback <box> --blame <path>` | A file with the step that wrote each line |
| `yass playback <box> --export run.html` | The whole run in one file you can send to someone |
| `yass playback <box> --fork-at N` | A fork of the sandbox with the work-folder files put back to how they were saved at or before step N. Installed packages, running processes and ignored files stay as they are now, and the original is not changed |
| `yass hook install claude` | Have Claude Code report each sandbox command it proposes, so Playback also lists the ones that never ran |

### Commands that did not run

An agent often asks for a command that never reaches the sandbox, because you said no or it changed its mind. With the Claude Code hook installed, Playback lists those commands next to the step they came after.

```bash
yass hook install claude
```

The record says only that a command was asked for and did not run. It does not say who stopped it. `blocked` appears only when the agent's own permission system refused the command and said so. Only Claude Code reports proposals so far, and only for commands sent through the yass exec tool. If the server cannot be reached, the hook gives up after about 2 seconds and lets the command go ahead.

### Fork from a step

A fork is a separate copy of a sandbox: nothing done in one touches the other. Forking from a step gives you that copy with the work-folder files as they were saved at or before that step, so you can try the path the agent did not take.

```console
$ yass playback shop --fork-at 1 --name shop-again
✓ shop-again (yx_7656404a) has the files of shop as saved at step 1 (file state 949e3dbb9c)
  Put back: files in the work folder, as saved in that file state.
  Not put back: installed packages, running processes, ignored files, files outside the work folder and the project's own git history stay as they are in the source now.
```

The original sandbox is not changed, and the fork keeps its own record. Forking from a proposed command does not run that command: run it in the fork yourself. The same action is `at_step` on the `yass_fork` MCP tool, `playback_fork` in the Python client, `playbackFork` in the TypeScript client, and a button in the Mac app.

### Share a run

```bash
yass playback shop --export run.html      # one page: every step, its output, each diff, who wrote each line
yass playback shop --export run.md        # the same run as Markdown, to paste into an issue
yass playback shop --export run.json      # the record itself
```

The page is a single file with no scripts and no network requests, and it opens on any machine without yass. It leads with the first step that failed. The record inside it is an open format, `yass-playback` version 1, described in [docs/playback-format.md](docs/playback-format.md); the hand-written samples next to the tests ([page](internal/playbackexport/testdata/checkout.html), [Markdown](internal/playbackexport/testdata/checkout.md), [JSON](internal/playbackexport/testdata/checkout.json)) show what four steps look like.

An export holds what the agent ran and what it printed. Before it leaves the server, yass replaces two kinds of value with a mark: the ones it stores itself (`yass secrets`, model keys, sandbox tokens), and anything a secret scanner ([gitleaks](https://github.com/gitleaks/gitleaks), with its default rules) takes for a key, token or password. A scanner misses things, such as a password inside a database URL or a short password with no label, so read a file before you send it. Add `--no-content` to keep only the commands and the list of changed files.

Another agent can read the same record through the `playback` MCP tool, so the one fixing a problem can see what the first one did. File history needs git in the sandbox, which `yass setup` installs.

In the Mac app the run is drawn left to right on a time axis: one line for the run, a dashed branch for each command that did not run, and a branch for each fork. A ring marks a step where files were saved, a thick stretch is a long step, and orange marks a failure. A fork's branch shows its name and the step it started from, not the steps run inside it.

<img src="site/img/mac-playback-lines.png" alt="Playback in the yass Mac app: a run of 23 steps drawn as a line over six minutes, three dashed branches for commands that did not run, one fork from step 13, and a Fork from step 13 button" width="900">

## A browser the agent can drive

```bash
yass new web --browser
yass browser web navigate http://localhost:3000
yass browser web snapshot                 # the page as elements with handles
yass verify web http://localhost:3000     # HTTP status, console errors and a screenshot
yass desktop web                          # watch the desktop live in your browser
yass cdp web                              # or attach your own tools over CDP
```

The browser runs inside the sandbox, so it can load an app the agent just started there, including in a sandbox with no internet. `yass pool set --browser N` keeps N browser sandboxes started ahead of time so `yass new --browser` returns at once.

## Mac app

A free app for people who would rather look than type. It shows every sandbox live, its logs, and a Playback of what an agent did, drawn as lines with a button to fork from any step, and it installs the `yass` command for your shell.

<img src="site/img/mac-sandboxes.webp" alt="The yass Mac app listing sandboxes with their status, internet access and the machine they run on" width="900">

<img src="site/img/mac-sandbox.webp" alt="One sandbox in the yass Mac app with live processor and memory use" width="900">

Download it from [yass.prlabs.si](https://yass.prlabs.si/#mac). It needs Apple silicon and macOS 14 or later, and updates itself from a signed feed. Its source is in [`mac/`](mac).

## Command line

```bash
yass new box --network deny           # create a sandbox with no internet
yass cp ./app box:/workspace/app      # copy a folder in
yass exec box "cd /workspace/app && npm test"
yass playback box                     # what ran, and what each step changed
yass snapshot save box ready          # save it
yass fork ready box-2                 # start a copy
yass cp box:/workspace/app/out ./out  # bring results back
yass rm box
```

| Task | Commands |
| :--- | :--- |
| Servers | `init` `server up` `server down` `server ls` `setup` `status` `doctor` `update` |
| Sandboxes | `new` `exec` `cp` `ssh` `stop` `pause` `resume` `rm` |
| Copies | `snapshot save` `snapshot ls` `snapshot rm` `fork` `pool` |
| Seeing inside | `playback` `logs` `inspect` `top` `events` |
| Browser | `browser` `verify` `desktop` `cdp` |
| Agents | `run` `prompt` `interrupt` `mcp` |
| Access | `forward` `accounts` `secrets` |

`yass help` lists every command with its flags.

### Model keys and other secrets

```bash
yass accounts login claude                                  # sign in through the browser
yass accounts add anthropic                                 # or paste a key at a hidden prompt
yass secrets add GITHUB_TOKEN --allow-hosts api.github.com  # any other API token
```

Credentials are encrypted on the server with AES-256-GCM. A sandbox receives a placeholder, and the proxy swaps in the real value only for requests to the hosts you allowed. Secrets work for clients that send their requests through `$YASS_SECRET_PROXY`; yass does not intercept other HTTPS traffic.

## HTTP API and SDKs

`yassd` serves an HTTP API on the server's loopback address, described in [api/openapi.yaml](api/openapi.yaml). Call it on the server or through an SSH tunnel. The clients under [sdk/](sdk) are single files with no dependencies; they are not published as packages yet.

```python
from yass_sdk import YassClient

yass = YassClient()                      # YASS_API_BASE and YASS_TOKEN, or pass them in
yass.create_sandbox(name="box", network_policy="deny")
yass.cp("./app", "box:/workspace/app")
result = yass.exec("box", "cd /workspace/app && npm test")
print(result)
print(yass.playback("box"))
yass.playback_fork("box", step=1, name="box-again")
yass.delete("box-again")
yass.delete("box")
```

## Numbers

One real run so far, on a small cloud server. Run the same benchmark on yours with `yass bench start`.

| Measure | Result |
| :--- | :--- |
| Sandbox start, median | 546 ms |
| Sandbox start, p90 | 572 ms |
| Sandbox start, min and max | 528 ms and 766 ms |

20 starts of an `alpine:latest` sandbox with `yass bench start --n 20 --image alpine:latest` on an AWS EC2 t3.small (2 vCPU, 2 GB, Ubuntu 24.04) with gVisor, December 2026.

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
- Put back anything but work-folder files when you fork from a step. Installed packages, running processes and ignored files stay as they are in the source now.
- Report proposed commands from agents other than Claude Code.
- Show commands that did not run, forks or a fork's origin in the HTML and Markdown exports. The JSON export carries them.
- Run verified on Arch, Fedora or Windows with WSL2. The install paths exist but have not been run on real machines.

## Compared with others

[yass.prlabs.si/compare](https://yass.prlabs.si/compare) puts yass next to 17 other agent sandboxes, with a source link for every fact. The data and the script that builds those pages are in [scripts/compare](scripts/compare).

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
