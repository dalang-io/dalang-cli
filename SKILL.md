# Dalang CLI - AI Skill Guide

> Deploying with an AI agent? There is a ready-made, installable agent skill in [`skills/dalang-deploy`](skills/dalang-deploy/SKILL.md). This file is the longer reference.

This document helps AI assistants understand and use the Dalang CLI tool effectively.

_Verified against the CLI source and the api.dalang.io image map on 2026-10-29 (CLI **v1.22.x**)._

## Overview

Dalang CLI is a single-binary command-line interface for managing cloud services on Dalang.io: VPS instances, MicroVM BloodOS instances, containers, credits, custom domains, and file transfer. It talks to `api.dalang.io` over HTTPS and authenticates with a bearer token stored in `~/.dalang/`.

## AI Agent Autonomy & Self-Replication

Dalang CLI is designed for autonomous AI agents that need to provision and manage their own infrastructure. Key capabilities:

### Self-Replication Pattern
```bash
# 1. Create a new VM for the replica
dalang service create --name agent-replica-001 --cpu 2 --ram 2G --storage 20G --image ubuntu:24.04 -y

# 2. Wait until it is RUNNING
until [ "$(dalang service info agent-replica-001 --json | jq -r .status)" = "RUNNING" ]; do sleep 5; done

# 3. Install dependencies and clone yourself — non-interactively, via exec
dalang exec agent-replica-001 "apt-get update && apt-get install -y curl git python3 python3-pip"
dalang exec agent-replica-001 "git clone https://github.com/your-org/your-agent.git /opt/agent"
dalang exec agent-replica-001 "cd /opt/agent && pip3 install -r requirements.txt"

# 4. Start the agent process (detached)
dalang exec agent-replica-001 "cd /opt/agent && nohup python3 main.py > /var/log/agent.log 2>&1 &"
```

> Use `dalang exec` (not `dalang shell`) for unattended automation. `shell` opens an
> interactive raw-mode terminal; `exec` runs a single command in a persistent session
> and returns its output, which is what scripts and AI agents want.

### Autonomous Infrastructure Control
- **Create VMs programmatically**: Spawn new instances without human intervention
- **Self-healing**: Detect failed instances and recreate them
- **Horizontal scaling**: Create multiple replicas based on workload
- **Resource management**: Monitor and adjust VM specs as needed (`dalang service upgrade`)

### Example: OpenClaw-style Self-Replication
```bash
#!/bin/bash
# Autonomous agent self-replication script

REPLICA_NAME="agent-$(date +%s)"

# Create new VM
dalang service create --name "$REPLICA_NAME" --cpu 2 --ram 2G --storage 20G -y

# Wait for provisioning
until [ "$(dalang service info "$REPLICA_NAME" --json | jq -r .status)" = "RUNNING" ]; do sleep 5; done

# Deploy agent to the new VM via exec
dalang exec "$REPLICA_NAME" "apt-get update && apt-get install -y python3 python3-pip git"
dalang exec "$REPLICA_NAME" "pip3 install openai anthropic"
dalang exec "$REPLICA_NAME" "git clone https://github.com/your-org/your-agent.git /opt/agent"
dalang exec "$REPLICA_NAME" "cd /opt/agent && nohup python3 main.py > /var/log/agent.log 2>&1 &"

echo "Replica $REPLICA_NAME deployed successfully"
```

### JSON Output for Programmatic Control
```bash
# Most commands support --json for easy parsing
dalang service list --json | jq '.[] | select(.status == "RUNNING")'
dalang service info MyVM --json | jq -r '.public_ip'
dalang credit --json | jq -r '.balance'
dalang exec MyVM "df -h /" --json | jq -r '.output'
```

### Automated Credential Management
Credentials are stored in `~/.dalang/credentials` (mode 0600) and persist across sessions.
The CLI **refreshes the session automatically** as the token nears expiry, so an agent
authenticates once and keeps operating without re-login.

## Everything Without the Dashboard (AI agents)

> **Needs v1.22.1 or later.** `dalang app`, `dalang container`, `dalang volume` and `dalang shell`
> into containers/apps first shipped in v1.22.1, and they call API endpoints (`/credits/quote`,
> `/github/deployments/update-env`, `/github/deployments/update-port`) that must be live on the
> server. `dalang version` tells you what you have; `dalang help app` exists only in a build with them.

An agent can create, deploy and manage every kind of service from the CLI alone:

| To... | Run |
|---|---|
| deploy a GitHub repository (rebuilds on every push) | `dalang app create --repo owner/name --yes --json` |
| see / rebuild / read logs of an app | `dalang app list`, `app info <n>`, `app rebuild <n>`, `app logs <n> [--build]` |
| change the port an app is routed to | `dalang app port <n> 8000 --rebuild` |
| change an app's environment variables | `dalang app env <n> --set K=V --unset K --rebuild` |
| keep or end an app's subscription | `dalang app extend <n> --months 1\|12`, `app settings <n> --auto-renew on\|off --stop-at-period-end on\|off`, `app delete <n>` |
| create a database / ready-made app / runtime | `dalang container templates`, then `dalang container create --type T --yes --json` |
| manage a container | `dalang container list\|info\|start\|stop\|restart\|env\|recreate` |
| get extra storage | `dalang volume create --name N --size GB --yes`, then `volume attach <v> --vps <name>` |
| create / manage a VPS | `dalang service create ...`, `start`, `stop`, `service upgrade`, `service extend` (see below) |
| open a shell | `dalang shell <name>` for a VPS, a container or an app; `dalang exec <vps> "cmd"` for one command |

### Three things need a human, once
1. **Log in**: `dalang auth` (a code to enter at dalang.io/auth/cli). After that the session refreshes by itself.
2. **Link GitHub** to the account (a browser login with GitHub, in the dashboard). Only `dalang app` needs it;
   without it `app repos` / `app create` say so.
3. **Top up credits**: `dalang credit add <thousands>` prints a payment link a person pays. An agent pays for
   services **only from credits**; it never enters a card.

### Rules that keep an agent safe and scriptable
- `--json`: stdout is **one JSON document** (an array for lists); progress and warnings go to stderr. Parse stdout only.
- `--yes` (`-y`): required for anything that **costs money or destroys data** when there is no terminal to ask.
  Without it the command **fails** (it never waits on a prompt): `refusing to continue without confirmation: pass --yes`.
- **The CLI never works out a price.** Before paying it asks the API for a quote and shows
  `Price: Rp N + PPN Rp M = Rp T (credits: Rp B)`, then pays exactly that. `--max-price T` refuses a total above
  `T` rupiah (incl. PPN): set it when an agent decides what it is willing to spend. Short of credits, the command
  stops before paying and says by how much.
- **Exit code**: `0` success, `1` any failure (message on stderr; with `--json` a partial result may still be printed).
- Commands that create things **wait** until the thing is running (`--wait`, default on; `--wait=false` returns
  once paid; `--timeout` bounds it). A failed build exits 1 and points at `dalang app logs <id> --build`.
- A name that matches several services is refused with their **ids**: pass the id.

### Deploy a GitHub repository and keep it updated
```bash
dalang app repos --search shop --json              # what can be deployed
dalang app create --repo acme/shop --env PORT=3000 --months 1 --max-price 40000 --yes --json
#  -> {"id":"...","status":"running","url":"https://shop-xxxx.svc.dalang.io", ...}
git push origin main                               # the app rebuilds by itself
dalang app logs shop --build                       # why a build failed
dalang app rebuild shop                            # build again without a push
```
Requirements the CLI checks **before** it creates or charges anything: the repository is one your GitHub account
can see, and its branch has a **Dockerfile in the repository root**; the port is the Dockerfile's `EXPOSE`
(or `--port N`). Use an **Alpine-based image** (`FROM node:22-alpine`): a Debian/Ubuntu base builds but cannot
start. The port starts as `EXPOSE` and follows a changed `EXPOSE` unless you set a port of your own (a build warns in its
log when they disagree). Change it with `dalang app port <name> 8000 --rebuild`; it applies from the next build. An app is **stateless** (files written in it are lost on each build) and its `--env` values are **fixed at
creation**: the API has no way to change them later (delete and recreate).

### Create and manage a container
```bash
dalang container templates                         # 20 types, default versions, what must be set
dalang container create --type postgresql --name orders-db --env POSTGRES_PASSWORD=... --yes --json
dalang container info orders-db --json             # host, port, connection_string, env
dalang container env orders-db --set MAX_CONNECTIONS=200 --restart
```
`create` refuses what a template cannot start without (required `--env`, the database it is bundled with:
`odoo` needs `--postgres-id`/`--create-postgres`, `wordpress` needs `--mysql-id`/`--create-mysql`) **before** paying.
`env` merges your change into the stored environment (the API replaces the whole map) and it applies after a
restart. There is no customer delete for a container: `recreate` rebuilds it from its image and loses data outside
its persistent volumes.

### Storage
`dalang volume create --name data --size 10 --yes` is charged by the API from credits. `volume attach <v> --vps <name>`
mounts it in a VPS; `detach`, `resize`, `delete` (destroys the data) follow the same `--yes` rule.

## Authentication

Before using any command, the user must be authenticated:

```bash
dalang auth              # Start authentication flow (device/browser)
dalang auth status       # Show current login state
dalang auth logout       # Logout and clear credentials
```

Authentication uses an OAuth-style device authorization flow — the user gets a code to
enter at dalang.io/auth/cli. Tokens are refreshed proactively near expiry.

## Common Workflows

### Check Account Status
```bash
dalang credit            # Show balance
dalang credit history    # Show transactions
dalang service list      # List all services
```

### Manage VPS
```bash
# List and inspect
dalang service list
dalang service info <vps-name>

# Control VM state
dalang start <vps-name>
dalang stop <vps-name>
dalang delete <vps-name>

# Connect to / run commands on the VM
dalang shell <vps-name>            # Interactive shell (persistent tmux session)
dalang exec <vps-name> "command"   # Run one command, return its output
dalang console <vps-name>          # Console connection
```

VM names are matched **case-insensitively**, and a close match is suggested when a
name isn't found (e.g. `dalang shell binuss` → "Did you mean: binus?").

`dalang shell` also opens a shell in a **container** or a **GitHub app**: when the name
is no VPS it is looked up among containers, then apps (by display name, instance name,
repository such as `example-app-go`, or id). That shell is a plain login shell, **not**
tmux: nothing survives a disconnect, and a GitHub app is stateless, so what you change in
it is gone on the next build. `console` is VPS only. A name that matches several services
is refused with their ids; pass the id. Only running services have a shell.

### Check VPS Pricing
```bash
# Show pricing table
dalang price

# Calculate price for a specific configuration
dalang price --cpu 2 --ram 2G --storage 20G --bandwidth 40
```

### Orderable Configurations

The platform sells a fixed set of values — the same ones the dashboard offers as
dropdowns. The CLI refuses anything else before ordering, because the API answers
an out-of-range spec by recording a **pricing-fraud attempt** against the account
rather than returning a helpful error.

| Option | Allowed values |
|---|---|
| `--cpu` | 1, 2, 4, 6, 8, 16 |
| `--ram` | 1G, 2G, 4G, 6G, 8G, 12G, 16G, 32G |
| `--storage` | 5G, 10G, 20G, 30G, 40G, 60G, 80G, 100G |
| `--bandwidth` | 20, 40, 60, 80, 100 |
| `--months` (extend) | 1, 3, 6, 12 |

`dalang price` still calculates any combination you ask for — it is a
calculator — but prints "Not orderable" under the total when the configuration
cannot actually be bought.

Bandwidth above the free 20 Mbps is charged per **whole** 20 Mbps block; a
partial block is free. 30 Mbps costs the same as 20.

### Create New VPS
```bash
# Basic VM — no --image means Ubuntu 26.04, the newest
dalang service create --name MyVM --cpu 2 --ram 1G --storage 10G

# Specify OS version
dalang service create --name WebServer --cpu 1 --ram 1G --image ubuntu:24.04
dalang service create --name DevBox --cpu 2 --ram 2G --image ubuntu:22.04
dalang service create --name Database --cpu 2 --ram 4G --image debian:12

# Always pin the version you want. A bare name follows the newest release, so
# the same command can give you a different OS after a cluster image update.
```

### Upgrade or Extend a VPS
```bash
# Upgrade specs (new values must be higher than current; paid from credits)
dalang service upgrade MyVM --cpu 4 --ram 4G --storage 50G

# Extend the subscription by N months (paid from credits)
dalang service extend MyVM --months 3
```

Both commands create an invoice that is settled from the account's credit balance and
prompt for confirmation (skip with `-y`).

## Available OS Images

The value passed to `--image` is matched loosely by the API (case-insensitive,
`:` or `-` as the separator), then resolved to a cluster image.

| `--image` value | You get |
|---|---|
| `ubuntu` | Ubuntu 26.04 (bare name = newest) |
| `ubuntu:26.04` | Ubuntu 26.04 |
| `ubuntu:24.04` | Ubuntu 24.04 LTS |
| `ubuntu:22.04` | Ubuntu 22.04 LTS |
| `debian` | Debian 13 (bare name = newest) |
| `debian:13` | Debian 13 (trixie) |
| `debian:12` | Debian 12 (bookworm) |
| `rocky` | Rocky Linux 9 |
| `rocky:10` | Rocky Linux 10 |
| `almalinux` | AlmaLinux 9 |
| `almalinux:10` | AlmaLinux 10 |
| `fedora` | Fedora 44 |

**An unrecognised value is not an error — it silently becomes Ubuntu 26.04.**
So does `centos`, which this guide used to list: there is no CentOS image on the
cluster. Ask for `centos` and you get Ubuntu without being told.

`ubuntu:20.04` and `ubuntu:18.04` are half-supported and best avoided: the order
is accepted and the VPS is *labelled* with that version, but the cluster has no
such image and provisions Ubuntu 26.04 instead, so the label lies.

**Note**: images include incus-agent, which is what `dalang shell`,
`dalang exec` and `dalang console` connect through.

## VPS Pricing

Pay-as-you-go pricing based on resources:

| Resource | Price |
|----------|-------|
| vCPU | Rp 20.000/vCPU/month |
| RAM | Rp 5.000/GB/month |
| Storage (SSD) | Rp 1.000/GB/month |
| Bandwidth | 20 Mbps included FREE |
| | +Rp 20.000 per additional 20 Mbps |

**Formula**: `Price = (vCPU × 20K) + (RAM_GB × 5K) + (Storage_GB × 1K) + Extra bandwidth`

**Example Configurations**:
- Starter (1 vCPU, 1GB, 5GB, 20Mbps) → Rp 30.000/month
- Basic (1 vCPU, 1GB, 10GB, 20Mbps) → Rp 35.000/month
- Standard (2 vCPU, 2GB, 20GB, 40Mbps) → Rp 90.000/month
- Pro (4 vCPU, 4GB, 50GB, 100Mbps) → Rp 230.000/month

## Run Commands (exec)

`dalang exec` runs a single command inside the VM and returns its output, without
opening an interactive terminal. It runs inside a **persistent tmux session**, so
state (working directory, exported environment variables) survives between calls.

```bash
dalang exec MyVM "whoami"
dalang exec MyVM "cd /app && npm install"      # cwd persists to the next exec
dalang exec MyVM "export TOKEN=abc"            # env persists to the next exec
dalang exec MyVM "df -h /" --json              # machine-readable output

# Reset the persistent session if it gets into a bad state
dalang exec MyVM "tmux kill-session -t dalang_shell"
```

## File Transfer (scp)

`dalang scp` uses the same `<vps-name>:<absolute-path>` syntax as OpenSSH's `scp`.
Direction is inferred from which operand carries the host prefix; the **last positional
argument is always the destination**.

```bash
# Upload a single file
dalang scp ./app.tar.gz MyVM:/opt/app.tar.gz

# Download a single file
dalang scp MyVM:/etc/nginx/nginx.conf ./nginx.conf

# Multiple sources into a directory
dalang scp file1.txt file2.txt MyVM:/tmp/

# Recursive upload of a directory tree
dalang scp -r ./project MyVM:/srv/project

# Recursive download, preserving mode + mtime
dalang scp -r -p MyVM:/var/log ./vm-logs

# Quiet mode (no progress bars)
dalang scp -q ./big.tar.gz MyVM:/tmp/big.tar.gz
```

Authorization mirrors `dalang shell`/`exec` — owner, group-shared, or admin. `cp` is an
alias for `scp`. The VM must be running.

### Legacy single-file transfer
The older single-file commands still work but `scp` is preferred for new use:
```bash
dalang upload <vps-name> ./app.tar.gz /opt/app.tar.gz   # alias: push
dalang download <vps-name> /var/log/app.log ./app.log   # alias: pull
```
- Maximum upload size: 500 MB
- A progress bar is shown during transfer
- The VPS must be running

## Tunnels (`dalang tunnel`)

Exposes a server already running on the local machine at a public HTTPS address.
Nothing is built, uploaded or deployed — requests arrive at the machine running
the command and the local server answers them.

```bash
dalang tunnel --url http://localhost:8000
# → https://cicak-memasak-taman.trydalang.io
```

`--url` is forgiving: `8000`, `:8000`, `localhost:8000` and a full URL all work.

**Addresses.** Three Indonesian words, `<subjek>-<predikat>-<objek>`. **Every run
gets a new one and you cannot choose it.** When a tunnel stops, its address is
held for **6 hours** for the machine that had it, and `--subdomain <label>` takes
it back within that window. After 6 hours it returns to the pool for anyone.
Reclaiming needs a token stored in `~/.dalang/tunnels.json`, so an address cannot
be taken by someone who merely knows its name — and cannot be reclaimed from a
different machine.

**Limits, and they are real.** 10 MB per request and per response; no streaming,
SSE or chunked responses; no WebSocket *through* the tunnel; 2 hours anonymous
and 8 hours signed in; 1 concurrent tunnel anonymous, 3 signed in. A streaming
endpoint does not fail fast — it times out after 60s with a body explaining why,
because bodies are buffered whole.

**What it is for:** showing someone work in progress, testing a webhook against
a real provider, demoing from a laptop. **What it is not:** hosting. A tunnel
lives only as long as the command is running.

If the local server is down, the caller gets a 502 naming the URL that failed
and the terminal says so too — the tunnel is fine, the app is not.

## Custom Domains
```bash
# Enable custom domain addon (paid feature)
dalang domain enable <vps-name>

# After payment, add domains
dalang domain add <vps-name> example.com
dalang domain verify example.com
dalang domain list <vps-name>
dalang domain remove example.com
```

## Top Up Credits
```bash
dalang credit add 50      # Top up 50K IDR
dalang credit add 100     # Top up 100K IDR
dalang credit add 500     # Top up 500K IDR
```

## Reading `dalang credit history`

Each row is coloured by transaction type. The amount carries its own sign —
outgoing rows are stored negative — so a deduction reads `Rp -30.000`.

| Type | Direction | Meaning |
|---|---|---|
| `topup` | in | Customer added credit |
| `commission` | in | Affiliate commission |
| `refund` | in | Refund credited back |
| `signup_bonus` | in | Signup or referral bonus |
| `admin_credit` | in | Granted by an admin |
| `spend` | out | Paid for a service |
| `admin_debit` | out | Taken back by an admin — a manual refund paid out by bank transfer, or a balance reset |
| `expired` | out | Credit lot expired (legacy; credits no longer expire) |

An unknown type still prints with its amount, uncoloured, rather than being
dropped — so a type added on the server side degrades quietly here.

## Command Reference

| Command | Description |
|---------|-------------|
| `dalang auth` | Authenticate with Dalang |
| `dalang auth status` | Show current login state |
| `dalang auth logout` | Clear stored credentials |
| `dalang credit` | Show current balance |
| `dalang credit history` | Show transaction history |
| `dalang credit add <N>` | Top up N thousand IDR |
| `dalang price` | Show VPS pricing table |
| `dalang app <list\|info\|repos\|create\|rebuild\|env\|port\|logs\|extend\|settings\|delete>` | GitHub apps (v1.22.1) |
| `dalang container <templates\|list\|info\|create\|start\|stop\|restart\|env\|recreate>` | Template containers (v1.22.1) |
| `dalang volume <list\|create\|attach\|detach\|resize\|delete>` | Extra storage for a VPS (v1.22.1) |
| `dalang price --cpu X --ram XG` | Calculate price for a config |
| `dalang service list` | List all services |
| `dalang service info <name>` | Show service details |
| `dalang service create` | Create new VPS |
| `dalang service upgrade <name>` | Upgrade specs (paid from credits) |
| `dalang service extend <name> --months N` | Extend subscription |
| `dalang shell <name>` | Open interactive shell to a VM, container or app |
| `dalang exec <name> "cmd"` | Run a command, return output |
| `dalang console <name>` | Open console to VM |
| `dalang start <name>` | Start a VM |
| `dalang stop <name>` | Stop a VM |
| `dalang delete <name>` | Delete a VM |
| `dalang domain enable <vps>` | Enable custom domains |
| `dalang domain list <vps>` | List custom domains |
| `dalang domain add <vps> <domain>` | Add custom domain |
| `dalang domain verify <domain>` | Verify DNS setup |
| `dalang domain remove <domain>` | Remove custom domain |
| `dalang tunnel --url <addr>` | Expose a local server at a public HTTPS URL |
| `dalang tunnel --url <addr> --subdomain <label>` | Reclaim an address this machine held |
| `dalang scp <src> <dst>` | Copy files to/from a VM (scp-style) |
| `dalang upload <vps> <local> <remote>` | Upload a single file (legacy) |
| `dalang download <vps> <remote> [local]` | Download a single file (legacy) |
| `dalang update` | Update CLI to latest version |
| `dalang version` | Show CLI version (also `dalang -V`) |
| `dalang help <command>` | Show command help |

Several commands have aliases the dispatcher accepts: `credits`, `services`,
`domains`, `pricing`, `push` (upload), `pull` (download), `cp` (scp), and
`ls`/`rm` inside `dalang domain`.

## Global Options

| Option | Description |
|--------|-------------|
| `--json` | Output in JSON format (useful for scripting) |
| `--quiet`, `-q` | Minimal output |
| `--yes`, `-y` | Skip confirmation prompts |
| `--no-color` | Disable colored output |
| `--verbose`, `-v` | Show debug output |
| `-V`, `--version` | Show version |

> Note: `-v` means **verbose**, not version — use `-V` or `dalang version` for the
> version. Colors are also disabled automatically when output is piped/redirected or
> when the `NO_COLOR` environment variable is set.

## Environment Variables

| Variable | Description |
|----------|-------------|
| `DALANG_API_URL` | Override API URL (default: https://api.dalang.io) |
| `NO_COLOR` | Disable colored output when set (any value) |

## Service Info Fields

When running `dalang service info <name>`, you get:

- **Auto-sync**: Automatically syncs specs and status from the cluster before displaying
- **Status**: RUNNING, STOPPED, CREATING, UNAVAILABLE
- **ID**: UUID of the VPS
- **Region**: ID-BANTEN-02
- **Node**: Physical server node (if assigned)
- **Specs**: CPU, RAM, Storage, Bandwidth
- **Network**: Public IP, Local IP
- **Domains**: Free public domain, Custom domain status
- **Subscription**: Price per month, Expiration date with days left

## Shell/Console Usage

When connected via `dalang shell` or `dalang console`:

- On connect, the shell prints a **resource panel** (uptime, CPU load, memory, disk)
- The shell runs in a **persistent tmux session** — if you disconnect (network drop,
  Ctrl+C, or `~.`), the session keeps running and reattaches on the next connect
- **Disconnect (keep session alive)**: press Enter, then type `~.` (tilde + period)
- **End the session entirely**: type `exit` (this kills the tmux session, not just the link)
- Ctrl+C is sent to the remote VM, not used to disconnect
- Terminal is in raw mode for full interactivity

## Installation & Updates

Linux / macOS / Termux (auto-detects the environment):
```bash
curl -fsSL https://dalang.io/install.sh | bash
```

Windows (PowerShell):
```powershell
irm https://dalang.io/install.ps1 | iex
```

Update in place:
```bash
dalang update            # downloads the latest release with a progress bar
sudo dalang update       # if installed system-wide; sudo not needed on Termux
```

Released binaries: `dalang-linux-amd64`, `dalang-linux-arm64`, `dalang-android-arm64`
(Termux), `dalang-darwin-amd64`, `dalang-darwin-arm64`, `dalang-windows-amd64.exe`.
On Windows, UTF-8 glyphs and ANSI colors render correctly in PowerShell/conhost.

## Error Handling

Common errors and solutions:

Most of these come from the API and are printed verbatim, so the exact wording
can change server-side; match on the gist, not the string.

| Error | Solution |
|-------|----------|
| "not authenticated" | Run `dalang auth` first |
| "VPS not found" | Check name with `dalang service list` (names are fuzzy-matched) |
| "VPS not running" | Start with `dalang start <name>` |
| "insufficient credits" | Top up with `dalang credit add <amount>` |
| "Custom domain feature is not enabled for this VPS" | Run `dalang domain enable <vps>` first (it is a paid add-on) |
| "new values must be higher than current" | `service upgrade` only scales up |

## AI Usage Tips

1. **Always check auth first**: If the user gets auth errors, suggest `dalang auth`
2. **Use --json for parsing**: When you need to parse output, add the `--json` flag
3. **Prefer `exec` over `shell` for automation**: `shell` is interactive; `exec` returns output
4. **Service names are case-insensitive**: the CLI suggests the closest match on a typo
5. **Credits are in IDR**: 50 = Rp 50.000 (50K IDR)
6. **Expiration warnings**: Alert the user if a service expires within 7 days

## Example AI Interactions

### User: "Connect to my server"
```bash
# First list available services
dalang service list

# Then connect (assuming the VM is running)
dalang shell <vm-name>
```

### User: "Run a command on my server"
```bash
dalang exec <vm-name> "uptime"
dalang exec <vm-name> "systemctl status nginx"
```

### User: "Check my balance and top up if low"
```bash
dalang credit
dalang credit add 100  # 100K IDR
```

### User: "Set up custom domain for my VPS"
```bash
dalang domain enable <vps-name>      # (user pays the invoice)
dalang domain add <vps-name> example.com
# user configures DNS records as shown
dalang domain verify example.com
```

### User: "Upload my app to the server"
```bash
# Copy the archive up, then extract it via exec
dalang scp ./app.tar.gz <vps-name>:/opt/app.tar.gz
dalang exec <vps-name> "cd /opt && tar xzf app.tar.gz"

# Or copy a whole project tree recursively
dalang scp -r ./project <vps-name>:/srv/project
```

### User: "Download logs from my VM"
```bash
dalang scp <vps-name>:/var/log/syslog ./syslog.txt
```

### User: "Give my VM more power"
```bash
dalang service upgrade <vm-name> --cpu 4 --ram 4G --storage 50G
```

### User: "Show me everything about my VM"
```bash
dalang service info <vm-name>
```

## Scripting Example

```bash
#!/bin/bash
# Check if a VM is running, start it if not, then run a command

STATUS=$(dalang service info MyVM --json | jq -r '.status')

if [ "$STATUS" != "RUNNING" ]; then
    dalang start MyVM --yes
    echo "Starting VM..."
    until [ "$(dalang service info MyVM --json | jq -r .status)" = "RUNNING" ]; do sleep 5; done
fi

dalang exec MyVM "uptime"
```

## MicroVM BloodOS

MicroVMs are tiny fixed-plan Linux-compatible VMs (0.5 vCPU, 512 MiB RAM, 1 GiB storage,
sku `bloodos_microvm`, two tiers: `micro` 0.5 vCPU/512 MiB/1 GiB at NET 1,000 IDR/hour and `pro` 1 vCPU/1 GiB/2 GiB at NET 2,000 IDR/hour, metered per second, 60 s minimum, plus PPN 11%).
Ordering/starting requires any positive wallet balance (at least Rp1); a zero balance
returns an `awaiting_topup` order with a 50,000 IDR Xendit invoice and provisions
automatically once paid. Prices and quotas always come from `dalang microvm catalog` —
never calculate them yourself.

```bash
dalang microvm catalog                          # plan, price, capacity, wallet
dalang microvm list --json                      # owned VMs
dalang microvm get <id|name> --json             # status, IPv6, web URL, ssh_host/ssh_port, key, billing
dalang microvm order --name web-1 --tier micro --ssh-key-file ~/.ssh/id_ed25519.pub --yes
dalang microvm start <id|name> --yes
dalang microvm stop <id|name> --yes             # settles metered billing
dalang microvm restart <id|name> --yes
dalang microvm rename <id|name> new-name
dalang microvm key <id|name> ~/.ssh/id_ed25519.pub   # set/rotate root SSH key (or --clear)
dalang microvm ssh <id|name> [--key ~/.ssh/id_ed25519]  # enter the VM (public key only)
dalang microvm shell <id|name>                  # serial-console terminal via API
dalang microvm usage <id|name>
dalang microvm delete <id|name> --yes           # destroy (settles billing, irreversible)
```

- **SSH**: set a key, then `ssh -p <ssh_port> root@<ssh_host>` (from `microvm get`);
  public key only, no password.
- **Web**: HTTP port 80 at `ipv4_web_url` (`https://<vm-host>.microvm.dalang.io`).
- **IPv6**: one /128 reserved per VM; `ipv6_ready=false` while the alpha kernel has no
  IPv6 transmit path. Never promise arbitrary IPv4 ports or IPv6 until ready.
- **MCP**: `dalang mcp` exposes `microvm_catalog`, `microvm_list`, `microvm_get`,
  `microvm_usage`, `microvm_order` and `microvm_action` (start/stop/restart/delete/
  rename/set_ssh_key); `microvm_order` and `microvm_action` require `confirm: true`
  and explicit owner approval first.


## OS choice

`dalang microvm order --os bleedos|wayangos|klenikos|nixos [--tier micro|pro]` (default `bleedos`, `micro`).
- `bleedos`: BloodyKernel v0.1.1; guest stack IPv4-only, `ipv6_ready=false`.
- `wayangos`: WayangOS 1.0.33 (Linux 7.4.0, BusyBox, Dropbear); IPv4 and direct
  public IPv6, `ipv6_ready=true`.
- `klenikos`: KlenikOS 15.2 (FreeBSD 15.2-RELEASE, OpenSSH); IPv4 and direct
  public IPv6, `ipv6_ready=true`.
- `nixos`: NixOS 25.11 (Linux, systemd, OpenSSH); IPv4 and direct public IPv6,
  `ipv6_ready=true`.
`dalang microvm catalog` lists `os_options`; `get`/`list` JSON include `os` and
`os_name`. MCP `microvm_order` accepts `os` with the same values and `tier` (`micro` default or `pro`).
