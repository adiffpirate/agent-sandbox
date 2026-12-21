# agent-sandbox

A home-server appliance for running AI agents safely. One Go daemon turns a
Ubuntu box into a small private cloud of VM sandboxes, each with its own
assistant (OpenCode or Hermes), folder, and network policy — and everything
about it is run from a web panel: no terminal, no flags, no config files.

Running AI agents directly on your computer is crazy: agents execute shell
commands, edit files, and do whatever they want. agent-sandbox puts each one
inside its own KVM virtual machine, shares only the one folder you give it,
and — by default — lets it talk to exactly one thing: your own model
endpoint.

## How it works

```
┌─────────────────────────────── home server (Ubuntu) ────────────────────────────┐
│                                                                                 │
│  agentsandboxd — one user-owned daemon + web panel (http://<host>:7678)          │
│  It is the sole supervisor of everything below, per sandbox:                     │
│                                                                                 │
│  ┌─────────────────────────────────────────┐   ┌──────────────────────────────┐  │
│  │ QEMU/KVM VM (Ubuntu Minimal)            │   │ your model endpoint          │  │
│  │  one agent at a time (OpenCode|Hermes)  │◄─►│ (OpenAI-compatible, on your  │  │
│  │  + Docker wrapper + SSH                 │   │  LAN, e.g. Ollama)           │  │
│  └──────┬──────────┬───────────┬───────────┘   └──────────────▲───────────────┘  │
│         │          │           │                              │                  │
│  virtiofsd     HAProxy     registry (OCI)          host CONNECT/DNS proxy        │
│  (folder in)   (model      (images for the        (domain whitelist only)        │
│                bridge       Docker add-on)                                         │
│                only)                                                               │
└─────────────────────────────────────────────────────────────────────────────────┘
```

- **Sandboxes are named projects**, created in the panel. Each owns a folder
  the panel creates for it (under `~/.local/share/agent-sandbox/projects/`)
  and shares it into the VM at `/home/agent/workdir`; each has a stable
  port family, its own secrets, and its own VM session disk. A sandbox keeps
  its working state (assistant homes, installed packages, Hermes memory)
  across stop/start/restart; only Reset, Rebuild, or Delete end it — each
  offering a backup of the assistant's home first.
- **A golden system image** is built once from the panel (This-server →
  System image). Every sandbox boots a throwaway overlay on top of it, so a
  sandbox can always be returned to a clean state.
- **The assistant experience is a web UI that opens inside Homebase** —
  OpenCode or Hermes, one at a time per sandbox. **Open assistant** frames
  the agent's own UI in the same tab; the household passphrase is the only
  sign-in you need — the daemon authenticates the agent server-side, so no
  agent password prompt ever appears. The per-sandbox agent password still
  exists (sandbox page: Reveal · Copy · Change): it is the disposable
  per-VM secret the proxy injects and direct API access uses — not a
  browser sign-in.
- **Air-gapped by default**: sandbox network mode "Nothing but the model"
  (the default) gives the VM no internet at all — only the model endpoint,
  the local image registry, and the shared folder.

## Host requirements

Ubuntu 22.04 or 24.04, one service user, KVM-capable CPU (`/dev/kvm`).
Reference hardware: ≥ 8 cores and ≥ 10 GB RAM to run the Standard (4 GB)
sandboxes comfortably — the daemon refuses to start a VM the host cannot
afford and says so in a human sentence.

## Install (once, as your own user — never root)

```bash
curl -sL https://raw.githubusercontent.com/adiffpirate/agent-sandbox/main/install.sh | bash
```

Run it as the account that should own the panel — never as root. The
no-sudo run is a deliberate security choice: the installer never
installs anything system-wide, and any system package it needs has to
be installed by you, from a command you chose to run. So the installer:

1. **probes** the host against the daemon's own prereq list (qemu,
   ovmf, virtiofsd, haproxy, socat, xorriso, uidmap, …) and, when
   anything is missing, prints the exact command — the whole
   `sudo apt-get install …` line, ready to copy — then exits. You run
   it, you re-run the installer. Same for `/dev/kvm` group membership.
2. drops the **sha256-verified** daemon binary and the OCI registry
   binary into `~/.local/bin` — owned by you, always;
3. installs a systemd **user** unit (`agentsandboxd.service`) with
   `KillMode=process` (VMs outlive daemon restarts), enables it, turns
   on lingering (only printing a sudo fallback if system policy refuses
   self-service), and prints the panel URL.

Docker is *detected, never installed*: the installer recommends
**rootless Docker** for security and prints the pointer to Docker's
rootless docs — <https://docs.docker.com/engine/security/rootless/>;
re-run it after installing and it wires `DOCKER_HOST` into the
service's drop-in by itself. A system (rootful) Docker also works, but
using its socket means joining the `docker` group — say it plainly:
**that group is root-equivalent on this host**. The Docker *add-on*
for sandboxes and the web-pipe services need a Docker; nothing else
does.

After this, nothing else ever needs root: the daemon runs as your user
service, and it self-updates from the panel without sudo.

### Install from a checkout (dev mode — any branch)

GitHub Release assets exist only once a release is tagged. To run a
branch — or to install before the first release exists — build from
source instead: clone it and let the installer build the daemon from the
checkout it lives in, using `--dev`:

```bash
git clone --branch <branch> https://github.com/adiffpirate/agent-sandbox.git
cd agent-sandbox
./install.sh --dev
```

Everything else — the prereq probe, the registry binary, the systemd
user unit, lingering, the panel URL — is exactly the one-liner's job.
The dev build needs a Go toolchain (>= 1.21; an older Go auto-fetches
the repo's pinned 1.23 line). It looks on your `PATH` first, then in
the usual places — `/usr/local/go/bin/go` (the official tarball from
<https://go.dev/dl>), apt's `go-*`, snap, `~/go/bin/go` — or point it
straight at yours with `--go /path/to/go`.

The dev binary is deliberately stamped version **`dev`**: the panel's
update card answers **"Development build — update unavailable"**, so a
dev box is never silently replaced by a release. Update it yourself:

```bash
git pull
./install.sh --dev   # rebuilds and restarts the service
```

## First run — all in the browser

Open the URL the installer printed: `http://<this-server>:7678/`.

1. The panel asks you to **set up the server**: enter where your model server
   lives (host, port, optional API key — **Test connection** proves it), then
   choose the **household passphrase** — the one password everyone in the
   house uses for this page.
2. **This server** then shows the setup checklist: prereq probes, the model
   (live probe answers), and the system image. Press **Build** on the System
   image card. Building provisions one VM headlessly and **takes 15–25
   minutes**; the progress view shows steps, an honest estimate, and the log
   tail, and it keeps working when you navigate away or close the tab.

If the machine already carries a **Go-built** system image (an upgraded
appliance), the checklist says the image is ready and you can skip straight
to creating sandboxes. A bash-era image is never mixed in: the daemon
recognises it, says so, and asks for that one rebuild.

## Every day

- **+ New sandbox** — a 5-step wizard: Name, Assistant (OpenCode: *a coding
  agent made for software development*; Hermes: *a general-purpose agent for
  chat, writing, questions and everyday tasks*), Internet
  (*Nothing but the model* / *Only these sites* / *Everything*), Sizing
  (Standard 4 GB / Large 8 GB) + model, Add-ons (Docker, Web browse — each
  off by default).
  Creating runs as a live job and lands on the sandbox's card.
- **Open assistant** — on a running card and in the sandbox page header,
  one filled anchor; it opens the agent's own web UI inside Homebase, in
  the same tab — no reload, no new tab. The topbar steps aside while it is
  open; the sidebar becomes a narrow fixed left-hand rail showing just the
  home icon. Resting the pointer on the rail for about 0.3 seconds expands
  it into the same sidebar the homepage shows (the sandbox settings gear
  sits inside the active sandbox row's box at the far right), with the
  agent resizing beside it, while a pointer merely passing over the rail
  leaves it folded. Keyboard focus expands it immediately. On a phone,
  tapping the home icon opens that sidebar as an overlay drawer.
  No agent password prompt: the household session plus the daemon's
  server-side proxy authenticate OpenCode/Hermes for you, and the sandbox
  page's agent password card still reveals/changes the per-sandbox
  credential the proxy injects (and direct API access uses). v1 is plain
  HTTP on your home LAN, end to end: the framing requires the same scheme
  — an HTTPS panel could never frame an HTTP assistant (browsers block
  mixed content) — and HTTPS/remote access remain explicit non-goals.
- **Monitor** — the **Monitoring** page shows a server health verdict (OK /
  needs attention / critical) plus host and per-sandbox CPU, memory and disk
  history charts; each sandbox page carries a read-only **Usage** card with
  its own history modal. The daemon samples host-side numbers every 10
  seconds (no root, no SSH), keeps history for **7, 15, 30 or 90 days** or a
  custom **1–365 days** set from the page, and drops old samples when the
  retention is shortened.
- **Files** — browse, upload (≤ 2 GiB per file), download, delete the folder
  the assistant works in. **Activity & logs** — boot console, proxy,
  registry, and network tails.
- **Stop · Start · Restart** — Stop says it plainly: *The assistant goes
  offline. Nothing is lost.* Restart bounces the sandbox in place (session
  state survives). Memory-tight host? Starting refuses and names what to
  stop first.
- **Change anytime** — internet mode and domain chips, assistant
  (OpenCode ⇄ Hermes, the folder stays), Docker add-on images, agent
  password (Reveal · Copy · Change).
- **This server** — the model (Test/Change), Docker images (pull by name on
  the host), system image (Rebuild, with the honest "everything restarts
  fresh" confirmation and a backup-every-home checkbox), household
  passphrase, health & diagnostics, About & updates.

## Keeping it up to date

This-server → **About & updates** → **Check for updates** → **Install
update**. The daemon downloads the release asset, verifies its **sha256**
against `SHA256SUMS.txt`, swaps its own user-owned binary, and restarts the
user unit. The panel is down for a few seconds; **running sandboxes keep
running** — their VMs are separate processes (`KillMode=process`), and the
panel reconnects them when it is back. Updates only work when the daemon
runs as the installed user service (plain dev runs say so honestly). Host
prereq changes: re-run the install one-liner — it re-probes and prints
the apt command for you.

**Upgrading from before the integrated assistant?** Two things happen on
the first restart, and one thing is on you:

- Each sandbox's raw agent listener is retired automatically at daemon
  startup (self-update restarts the user unit): the legacy HAProxy agent
  frontend is stopped and the port re-published behind the household
  session by the daemon's agent proxy — fail-closed, the daemon refuses to
  serve rather than run alongside a possible raw bypass. Old raw-port
  bookmarks now land back inside Homebase.
- **Rebuild the golden image** (This server → System image → Rebuild) so
  the framed Hermes UI loads its assets from the image, vendored at build
  time. An old golden's Hermes UI still references `cdn.jsdelivr.net`, so
  the framed UI makes external requests from your browser tab — outside
  the panel origin + exact agent origin the air-gap rule allows — and the
  browser acceptance suite fails it with the explicit message "golden
  image predates Hermes asset vendoring — rebuild the golden image".

## Building from source

To run a build on a machine, use the dev install (previous section):
`./install.sh --dev` builds from the checkout and wires the service. The
raw build below is what you'd script for a **release** asset — stamp
`main.version` and nothing else; `internal/api/version.go` explains why
stamping any other place silently breaks `--version`, the About card,
and self-update (an unstamped build is a dev build, and refusing
self-update is the correct behaviour for it):

```bash
go build -ldflags "-X main.version=vX.Y.Z" -o agentsandboxd ./cmd/agentsandboxd
```

Run `./agentsandboxd --version` to check the stamp; `agentsandboxd serve`
runs the panel in the foreground (dev only — do not run it beside the
installed service).

## Testing

- **Unit tests** (hermetic; no VM can boot in unit mode): `go test ./...`
- **Live VM matrix** (boots real VMs; run on a free host, results recorded
  honestly in [`tests/live-matrix.md`](tests/live-matrix.md)):

  ```bash
  E2E_LIVE=1 DOCKER_HOST=unix://$XDG_RUNTIME_DIR/docker.sock go test -count=1 ./tests/e2e/
  ```

  Caveat, recorded in the matrix: scenario 8 (`TestBackupRestoreRoundTrip`)
  is host-capacity-blocked on 8 GB no-swap machines (the backup/restore
  streams OOM a 4 GB guest); pass
  `-skip TestBackupRestoreRoundTrip` there. Everything else is green.
- **Browser acceptance suite** (its own Go module — the root suite never
  compiles it; full recipe in [`tests/browser/README.md`](tests/browser/README.md)):

  ```bash
  cd tests/browser && go test ./airgap -count=1   # pure air-gap matcher (no browser, no gate)
  cd tests/browser
  ASB_BROWSER_E2E=1 go test -count=1 -v -timeout 15m \
    -run 'TestFirstRunSetup|TestServerPageFlows|TestServerChromeAndDialogs|TestMonitoringPage|TestStartFailureReason|TestHomebaseAssistant|TestHomebasePalette'   # VM-free subset
  ```

  The full suite also drives one real 4 GB create and BOTH live assistant
  scenarios — the real OpenCode UI inside (c), and TestAssistantHermesLive,
  which boots and tears down its own 4 GB Hermes VM first; run it with
  `ASB_GOLDEN_FROM=<state dir with a built golden image>` on a memory-free
  host (it self-gates and fails loudly otherwise). **Screenshots caution:**
  the shots dir of a full run can contain a revealed disposable-VM agent
  password — look before you publish a shots directory.

## FAQ

- **Leftovers from the bash era.** The bash script and its per-directory
  instances are retired. To reclaim the disk:

  ```bash
  rm -rf ~/.local/share/agent-sandbox/instances/<old>
  ```

  (The panel deliberately does not offer a purge button for these — recorded
  product ruling; this line is the affordance.)
- **Migrating from the bash era.** No state migrates. The system image
  counts only when its stamp says the Go daemon built it (`builder=go`) — a
  bash-era golden image is detected and refused as a mixed-engine image, so
  the checklist asks for the one rebuild. Re-create sandboxes in the wizard:
  the shared folder of a Go-era sandbox is a fresh one, so bring the old
  files along by moving them into the new sandbox's folder (or upload them
  through the Files page). **Passwords do not carry over** — every agent
  password and the household passphrase are set fresh.
- **A sandbox is stuck at "STOPPED" after a crash?** Stop, then Start; the
  session disk survives. Diagnostics on This-server list what the daemon can
  and cannot reach.
- **Can a bad web page trick the assistant?** A page can try to give it
  instructions. The sandbox keeps the assistant inside its box — at worst it
  misbehaves in there, and "Reset to clean state" gives you a fresh one.
  Share only folders it should touch.
- **Can I whitelist a site on my home network?** No — whitelisting a
  home-network address (a LAN name, or DDNS to a CGNAT address) is
  unsupported: the whitelist proxy refuses private and CGNAT addresses, so
  the sandbox never reaches your LAN. Your other devices stay invisible to
  it. The web browse pipe enforces the same rule on its own fetches
  (refused private address — the guard runs before any network call), so
  the add-on cannot reach your LAN either.
- **What does web browse send, and who sees it?** Search text leaves from
  your own machine: the sandbox asks its web pipe, and the pipe runs the
  search through **your** self-hosted SearXNG instance (a pinned container
  on this server). The engines see that instance — your home IP — and
  nothing else about you: no accounts, no cookies, no profile. Page reads
  are fetched by the appliance itself, not by the sandbox: the pipe tries
  Tor first, then a direct fetch, then a public archive copy. And a box
  only ever reads pages that showed up in its **own** searches, or sites
  you whitelisted for it.
- **How web browse works** — the whole loop, in three steps:
  - **Search:** the assistant's search tool hits the sandbox's own pipe;
    your SearXNG answers with titles, URLs and snippets.
  - **Results:** those URLs are the box's short-lived "recently searched"
    set — this is what makes a later read legal.
  - **Read:** the read tool asks the pipe for one of those URLs (or a
    whitelisted site); the pipe admits it, fetches it Tor-first through
    its own guarded ladder, and hands the assistant the page text.

## Hardening (parity with the bash-era guarantees — all enforced by the Go daemon)

What the system image and every running sandbox enforce:

- **Base image**: Ubuntu Minimal cloud image — no snapd, no docs, no build
  toolchain; agents are fetched and **pinned at build time** (pins are
  edited only in the Rebuild dialog's advanced section). Provisioning counts
  as successful only when the guest prints both proof markers
  (`agent-sandbox-provision-ok` + `AS-HERMES-VERSION`) on the serial
  console; a half-built image is thrown away, never adopted — and a failed
  rebuild never destroys the last good image (stash + quarantine rules in
  `internal/build`).
- **Accounts (guest)**: the base image's default user is locked with
  `nologin`; SSH accepts only `agent` and `root`, publickey only,
  `MaxAuthTries 3`, no password auth, no tunneling.
- **Agents (guest)**: exactly one agent unit runs per VM, as an
  unprivileged systemd service with `ProtectSystem=full`,
  `ProtectKernelTunables`, `ProtectKernelLogs`, `PrivateTmp`; their
  passwords live in root-owned guest env files the agent user cannot read.
- **Identity**: the guest agent account is pinned to uid 1001 / gid 1002,
  and virtiofsd maps it onto the host user (`--uid-map=:1001:<host uid>:1:`)
  — writes in the shared folder land on the host owned by you, and the VM
  can never touch anything else on the host.
- **Secrets (host)**: each sandbox keeps its agent passwords and model key
  in a `0600` `.env` inside its instance dir — never in the shared folder,
  never printed by any log tail. The panel returns the agent password only
  to an explicit single-sandbox reveal, never re-populates key fields on
  read, and update downloads are sha256-verified before the swap.
- **Network (VM)**: QEMU's user-mode NIC runs with `restrict=on` in every
  mode *except* Everything (which by design grants outbound through the
  user-mode NIC); in all other modes no outbound connection exists except
  the explicit `hostfwd`/`guestfwd` channels (SSH, the agent port, the
  model proxy, the registry, the whitelist proxy).
- **Guest firewall (sites mode)**: the nftables ruleset sets input policy
  `drop`, DNATs outbound 80/443 to the host's domain-whitelist proxy, masks
  `systemd-resolved` and pins `resolv.conf` — and it **fails closed**: if
  the ruleset does not load and verify, the daemon refuses to start the
  agent ("Refusing to start the agent with no firewall in place").
- **One host listener per agent port**: QEMU binds every hostfwd to
  `127.0.0.1`; the daemon's agent proxy (`internal/agentproxy`) is the
  single host listener for each sandbox's agent port — published on the
  LAN behind the household session + CSRF gate, with the agent credential
  injected server-side and every upstream `Set-Cookie`/framing header
  sanitized. HAProxy keeps only the model bridge. The panel itself listens
  on one port (default 7678).
- **Panel perimeter**: one household passphrase (PBKDF2-HMAC-SHA256,
  200 000 iterations, salted) gates the whole app; the LAN is the boundary
  and the panel speaks plain HTTP — HTTPS and remote access are explicit
  non-goals. Sessions ride an HttpOnly SameSite=Lax cookie with a 30-day
  sliding expiry; sign-in is rate-limited (5 attempts/minute/IP, `429 Too
  many attempts. Wait a minute.`); every mutating API request must carry
  the `X-Requested-With` header (CSRF double-submit), enforced centrally.
- **Honest budget**: starting a sandbox charges a 2 GB baseline per VM
  (running + requested, with a 512 MB web-container reserve when cold)
  against 85% of the host's `MemAvailable` and refuses with a sentence
  naming what to stop; each VM's configured 4G/8G remains its guest
  ceiling. The golden build gates on ≥ 4.6 GB free before it touches anything.

Live proof of these guarantees on real hardware (this machine) is recorded
in [`tests/live-matrix.md`](tests/live-matrix.md) — including the
security-relevant rows: the API basics row (401s, CSRF refusal), the
whitelist round trip (github.com allowed, example.com refused, model-only
blocks both), the memory refusal message, and the Docker add-on running
`docker run --rm alpine:3.20` inside a fully offline guest. The browser
suite additionally pins that **no panel page ever fetches anything outside
its own origin** (the air-gap rule — the one exception is the exact active
assistant origin while its route is framed, matched by
`tests/browser/airgap` and pinned by the assistant scenarios), that
injected markup in names and file names renders as harmless text, and that
a JS dialog never fires anywhere in the UI.
