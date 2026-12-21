# AGENTS.md — non-negotiable working rules for this repo

The product: **agent-sandbox** — a self-hosted home-server appliance (Go
daemon `agentsandboxd` + embedded web panel) that runs AI assistants inside
disposable KVM VM sandboxes. Read this whole file before changing anything.
The three core principles below are enforced by tests, not by vibes — when
you add a rule here, add its pin there.

## Core principle 1 — the entire app is user-level. Never sudo, never root.

Security is the number-one priority, and the strongest control we have is
*absence*: there is no privileged path to corrupt.

- Nothing in this app requires root — not the installer, not the daemon,
  not builds, not updates. If a change seems to need root, **redesign it**.
- `install.sh` refuses to run as root and never installs system packages.
  Prereq gaps and Docker/KVM guidance are PRINTED as exact `sudo` commands
  for the human to run and decide on. The script executes no sudo, ever
  (statically pinned). Everything it writes lands in the invoking user's
  account; root-mode leftovers get printed `chown` guidance, not a fix.
- The daemon runs as a systemd **user** service with lingering; self-update
  swaps a user-owned binary and restarts a user unit. `DOCKER_HOST` needs
  the `unix://` scheme (scheme-less paths parse as TCP — caught live).
- Host-side code never execs `sudo`/`su`/`pkexec`, never interpolates
  through `sh -c`/`bash -c` (exact argv vectors only), uses no setuid and
  no capabilities, and binds no port below 1024 (default ports live in
  `internal/config` and `internal/sandbox/paths.go`).
- KVM access is group membership (`kvm`), Docker is **rootless by
  recommendation** and auto-detected/wired; a rootful socket stays the
  user's informed choice, flagged as root-equivalent.
- The only places root-level things legitimately happen: prose we print
  for humans to run, and **inside a sandbox VM** — guests are disposable
  and isolated; their internal root proves nothing about the host.

Pins: `internal/update/install_contract_test.go` (root refusal behavioral +
static, exact guidance line, `unix://` scheme) and
`internal/build/security_hygiene_test.go` (forbidden exec patterns, no
innerHTML in the web UI, port floor). Add your new rule to those tests.

## Core principle 2 — every change gets a critical security review.

Any feature, rewrite, or bugfix must be reviewed — by author and reviewer —
for security *before* it is accepted. Not a checkbox: a written review that
walks the checklist below and adds pins for what it finds. History (the
`unix://` wiring bug, real-model-found production bugs) shows unreviewed
"small" changes are where appliances break.

Review checklist (each item names its existing defense — extend it):

- **Injection**: argv-only exec (hygiene test); path safety via
  `openat`+`O_NOFOLLOW` in the files API (pinned in
  `internal/api/files_routes_test.go`); no `innerHTML`/`insertAdjacentHTML`
  anywhere in the web UI — DOM only through `el()`/`textContent` (hygiene
  test + the XSS fixture named `<img src=x onerror=alert(1)>.png` is
  driven end-to-end in the browser suite with a JS-dialog tripwire).
- **Auth/authz**: every `/api/*` mutation requires the household session
  and the CSRF header (`internal/api/auth.go`); comparisons are constant
  time; the sign-in form and passphrase changes round-trip under test.
- **Network posture**: the panel page must never fetch outside its own
  origin (air-gap rule enforced per-tab in the browser suite). The ONE
  exception is the active assistant route: while `#/s/<id>/assistant` is
  framed, the browser tab may fetch only the panel origin plus the exact
  active sandbox agent origin `http://<same-host>:<AgentWeb>` — never a
  wildcard, host-only match, sibling port, https variant, or external
  host; the panel JS itself never fetches the agent origin, only the
  iframe does. The matcher is `tests/browser/airgap` (pure unit tests, no
  browser gate); the pins are `TestHomebaseAssistant`, the live OpenCode
  block in `TestSandboxPageFlows`, and `TestAssistantHermesLive` — each
  opts in via setAgentOrigin only while the route is framed — while every
  other scenario, the VM-free (a)/(d)/(e)/palette runs included, stays
  strict panel-only. `AgentWeb` is published only by the session/CSRF-gated
  `internal/agentproxy` (the household cookie rides the iframe; the agent
  credential is injected server-side), never by HAProxy. The guest proxy
  and web pipe enforce SSRF/allow-list rules
  (`internal/net/hostproxy_test.go`, `internal/webpipe/fetch_test.go`);
  the box fetches only URLs that came from its own SearXNG search results
  (fetch-admission rule — R-series design decisions in the Plan E spec).
- **Secrets**: never log them, never commit them; agent passwords are
  disposable per-VM secrets; the model key is never read back into the UI.
- **Isolation**: sandbox VMs are disposable and network-gated; the
  host→guest control channel (ssh) never widens the gate; KillMode=process
  keeps VMs out of the daemon's blast radius (pinned by the unit contract).
- **Supply chain**: Go stdlib only in the daemon module; the web UI has no
  third-party assets or runtime fetches; new exceptions must be explicit
  and reviewed (the current ones: the two test modules). The Hermes guest
  UI is the reviewed case that never becomes a runtime fetch: its CDN
  assets are vendored + sha256-pinned into the golden image at build time
  (`internal/build/hermes_vendor.go`, pinned by
  `internal/build/hermes_vendor_test.go`), so the framed Hermes UI makes
  ZERO `cdn.jsdelivr.net` requests at runtime — pinned by the build
  manifest/script tests and the live Hermes request audit in
  `TestAssistantHermesLive` (a golden image predating the vendoring fails
  that audit with "golden image predates Hermes asset vendoring — rebuild
  the golden image").

## Core principle 3 — browser E2E means the WHOLE app, or it isn't E2E.

`tests/browser/` (chromedp, separate module) is the acceptance gate. **A
green suite must mean 100% of the application works as the operator
experiences it** — every card, button, modal, field, empty state, honest
sentence, and minor thing like whether a log panel renders. Concretely:

- Every user-visible surface needs a browser pin. The scenario table and
  coverage list in `tests/browser/README.md` are the map: **if a surface
  is not on the map with a pin, the feature is NOT finished.**
- New feature → lands together with its browser scenario + matrix entry.
  Bugfix → pin the regression so it can never return silently.
  A rewrite → the same surfaces re-pin in the new implementation.
- Cross-cutting teeth stay in every scenario: the air-gap rule, the
  JS-dialog tripwire, and per-step screenshot evidence.
- "Tested e2e" may only be claimed after running the suite (the VM-free
  subset at minimum) and reading the verdict — not after a shell probe
  that mirrors intent instead of the artifact.

## Running instances for the human — always LAN-accessible

The human reviews the running panel from another device on the LAN. Every
instance you start or restart for them MUST be reachable on the LAN, always —
never loopback-only:

- The panel daemon listens on all interfaces (`0.0.0.0:<PanelPort>` in
  `cmd/agentsandboxd/main.go`); never bind a dev/demo server to `127.0.0.1`
  only.
- Verify through the machine's actual LAN address (`hostname -I`, e.g.
  `curl --noproxy '*' http://<lan-ip>:<port>/`), not just `127.0.0.1`, and
  report the LAN URL.
- When replacing a running instance, stop the old listener, rebuild, keep
  the agreed port (currently 7678 for the demo), and confirm the LAN URL
  answers before reporting done.
- Do not "fix" LAN access with sudo, firewall/root changes, or a port below
  1024 — plain HTTP on the LAN is the product's design (Core principle 1).

Pinned by `cmd/agentsandboxd/mount_test.go`
(`TestPanelBindsAllInterfacesForLANAccess`).

## Repo conventions

- Go 1.23, **stdlib only** in the daemon module. Exceptions: `tests/e2e`
  and `tests/browser` (chromedp) modules; the tests python venv.
- Web UI: plain ES modules (`internal/webui/web`), no framework, no Node
  build step, no third-party fonts/icons (air-gap rule).
- **Contract lockstep**: names and lines that cross tasks must change on
  every side at once — `internal/update/update.go` constants ↔
  `install.sh` ↔ `deploy/agentsandboxd.service` ↔
  `internal/update/install_contract_test.go`; `internal/build/prereqs.go`
  ↔ the apt-guidance line in `install.sh` ↔ the same test. If you touch
  one, run the pins.
- Never commit `docs/superpowers/` or `.superpowers/`.
- Gates: unit `go test ./...`; browser needs `ASB_BROWSER_E2E=1`
  (VM-free subset: `-run 'TestFirstRunSetup|TestServerPageFlows|TestServerChromeAndDialogs|TestMonitoringPage|TestStartFailureReason|TestHomebaseAssistant|TestHomebasePalette'`;
  full suite adds the live create + sandbox flows and BOTH live assistant
  scenarios — the real OpenCode block inside (c) and TestAssistantHermesLive's
  own 4 GB Hermes VM — and needs a golden image via `ASB_GOLDEN_FROM` and
  idle RAM); live e2e `E2E_LIVE=1`; real-model smoke additionally
  `E2E_REAL_MODEL=1` + the `E2E_LLM_*` env.
