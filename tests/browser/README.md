# tests/browser — web panel browser end-to-end (Plan C Task 10, the acceptance gate)

This is a SEPARATE Go module (`asb-tests-browser`). chromedp lives here and
nowhere else — the daemon's module stays stdlib-only, and Go's nested-module
rule keeps this directory out of the root `go test ./...` automatically.

It drives the REAL `agentsandboxd` (compiled at TestMain time with plain
`go build -o` from the repo root, version stays `dev` on purpose) against a
fresh fixture state dir under `~/.local/share/asb-web-e2e-*` plus an
in-process stub OpenAI endpoint (`/v1/models` with two canned model names:
`stub-model-a`, `stub-model-b`).

## What runs (decision 10)

| Scenario | VM? | Drives |
|---|---|---|
| `TestFirstRunSetup` (a) | no | cold daemon → sign-in → "Set up this server" → model endpoint vs stub → passphrase → Settings-page checklist (honest absent-golden, live probe, done dots) |
| `TestCreateWizardLive` (b) | **one 4 GB VM** | 5-step wizard incl. the XSS name refusal, live model select, the Context-window field (number input, blank-by-default = detect from the server, editable + helper line pinned), web browse ON at step 5 as a plain pill on a **model-only** draft (row desc pinned verbatim; the interlock era is deleted — model-only + web creates), create progress, mid-job RELOAD → dashboard chip, Running card (clean status) |
| `TestSandboxPageFlows` (c) | reuses (b)'s | header Restart verb (running-only, strip narration + RUNNING again through state), Reveal/Hide, file named `<img src=x onerror=alert(1)>.png` end-to-end (text-render + dialog trap + encoded download href), delete confirm, logs, amber Stop, dashboard Start, final stop (doubles as the restore-armed gate's setup), restore gate armed side, a second dashboard Start (the Add-ons bounce pins need the live premise — the shipped modal's restart note is gated on the page running), Add-ons card line `Docker: off · Web browse: on`, Add-ons modal web-on pin (pill "On ▾", NO provider tiles, plain "Save"), Internet modal: selected tile still "Nothing but the model (default)" (web never moves the mode), then the site-chip draft walk with plain user chips only (every chip carries ×; pasted web addresses saved as suffix-host chips, dedup + refusal lines; modal CANCELLED, never Saved), Assistant modal Context-window field (prefilled with the stored context_size, editable, honest helper line; CANCELLED, never Saved — a context PATCH would bounce the live box), web-off toggle → live-box restart-job bounce (conditional restart note, "Restarting…" strip, RUNNING again through state, card flip; the next-start toast is stopped-box-only now), set-password modal (mismatch refuses inline and leaves the modal mounted; match sets verbatim through the bounce; the next Reveal shows exactly the set value — `c02b` evidence shot), Port forwarding card "None" + modal draft walk (loopback + all-interfaces + LAN-exposure notes pinned verbatim, LAN toggle walk — checking it arms the restart note and shows the warning, unchecking disarms both — restart note gated on live-and-differs, add 3000 → chip + note flips visible, 80-port client refusal line, × removes the chip and the note hides again, CANCELLED, never Saved — a forwards PATCH would bounce the live box), Global instructions card "Standard notice" + modal walk (read-only pre.notice-fixed shows the server-rendered fixed part via GET /api/sandboxes/{id}/notice, textarea EMPTY for the operator's own text — the fixed part is not in it, restart note gated on live-and-differs against the saved text, typing arms it, "Reset to default" clears and disarms, CANCELLED, never Saved) |
| `TestServerPageFlows` (d) | no | web browse card honest branch (three service rows when the host's docker answers, the absence sentence when it does not), model Test + Change modal prefill + two-step key arm, passphrase round trip (orig → temp → orig) with the session surviving, theme persistence, runtime SEMANTIC HUE pins (header live dot green-dominant in dark AND auto/light; outline-button ink ≠ hairline color), dev-build About honesty |
| `TestServerChromeAndDialogs` (e) | no | shell digest ("ready — 0 sandboxes") + header nav (wordmark / Sandboxes / Settings / New sandbox primary action), the server page's SEVEN-card roster in render order, seeded-golden Built line + Rebuild affordance (presence only, never clicked), Docker card branch honesty + Manage dialog (empty-name Pull refusal, its verbatim sentence, and NO job queued) + Close verified, Health card honest line + Details dialog report rows ("/dev/kvm", disk/RAM/app lines, advisory note) + Close verified |

## Coverage map (AGENTS.md principle 3 — binding)

A green suite must mean **100% of the application works as the operator
experiences it**: every card, button, modal, field, empty state, honest
sentence. The map below is the honest current state. If a surface is not
listed with a pin, treat that feature as NOT finished; every new feature,
rewrite, or fix lands with its browser pin AND its map line.

Pinned by scenario:
- (a) cold daemon → sign-in form → first-run setup → model endpoint vs stub → passphrase → checklist honesty
- (b) 5-step wizard (XSS name refusal, live model select, Context-window field —
  a number input, blank-by-default meaning "detect from the model server",
  editable, with its honest helper line pinned verbatim — web-browse pill),
  create job, mid-job RELOAD, Running card (clean status word)
- (c) sandbox page: everyday cards grouped apart from a visually separated danger group (Stop/Reset/Delete), clean Running/Stopped status, Restart/Stop/Start verbs + state strips, password Reveal/Hide, file upload/list/download/delete incl. the XSS-named file, logs panel visible + Refresh request proof, Add-ons card line + modal, Internet modal tile default + site-chip walk, Assistant modal Context-window prefill + editability (the existing-box PATCH surface), Port forwarding card + modal draft walk (notes, LAN toggle walk with conditional restart note, chip add/remove, client range refusal, Cancel), Global instructions card + modal walk (read-only server-rendered fixed part, empty editable textarea, conditional restart note, Reset to default clears, Cancel), web-off toggle bounce
- (d) dashboard header "Your sandboxes" + empty state, web browse card branches, model Test/Change modal (prefill, never-read-back key, two-step arm), passphrase round trip + session survival, theme auto→light→dark persistence, About dev honesty
- (e) shell chrome (digest, nav, auth-aware hide/show), create overlay (opens as a panel over the current page, steps, Cancel, Escape, ghost-tile door, and the route-change cleanup contract), 401 re-hides the auth-aware chrome, phone-viewport chrome (nav + primary action reachable, no horizontal overflow) + phone create overlay, empty dashboard's absent-golden Settings pointer, server card census in order, golden Built/Rebuild affordances, Docker card branches + Manage dialog refusal pin, Health line + Details dialog + Closes verified

Known gaps — open work, each needs a scenario pin before its surface is
"done": the VM-bound sandbox-page modals for Reset and
Delete-sandbox are unpinned (Delete's folder question is the most dangerous
copy in the app and wants a pin first); also unpinned: the password/Address
Copy verbs, the stopped-box "applies at the next start" toast, the "Sandbox
not found." redirect, the wizard Back verb and its create-failure block,
files folder-browsing, the log-tab switching and the logs page's back-link
(the files→logs sibling link IS clicked in c), the
first-run Save refusal, the active-nav marker, the Rebuild dialog body, and
overlay backdrop-click dismissal; wizard option-copy not yet pinned (Hermes
tile desc, the three internet-mode description lines, the Large tile,
Folder-writes labels); the sandbox-page log tab labels rendering non-empty;
the update flow on a NON-dev stamped build (Check → latest verdict → install
confirm) — needs a versioned fixture; wrong-passphrase sign-in refusal; the
"Open assistant" affordance (external target — only its label is pinned in b;
neither its href nor whether the link is ever followed is asserted).

Order matters: **(b) and (c) share one fixture in one process** — run the
whole suite unfiltered (no `-run` that drops (b)). (a) and (d) are VM-free by
construction (they never seed a golden image and never post a VM verb).

Cross-cutting pins every tab enforces: the **air-gap rule** (every http(s)
request the page made must hit the panel's own host:port) and the **JS-dialog
tripwire** (any `alert()`/`prompt()` firing fails the scenario — that is the
XSS pin's teeth — asserted in all five scenarios, not just (c)).
Request-audit pins too: the logs Refresh proof in (c) demands a second
`GET .../logs` within 3 s of the button click. Every step writes a
screenshot `NN-<slug>.png` into `$ASB_SHOTS_DIR/<runid>/` (runid = UTC
stamp taken at TestMain start), so consecutive runs never interleave
mixed evidence in one directory; old run dirs are kept.

**Caution:** the screenshots dir of a full (b)/(c) run can contain a
REVEALED disposable VM password (`c02-password-revealed.png`-style shots
are intentional — the secret belongs to a throwaway fixture sandbox and
dies with the fixture dir at teardown). Look before you publish a shots
dir.

## Running

Gate (mandatory): without `ASB_BROWSER_E2E=1` the whole suite prints why it
is skipped and exits 0.

VM-free subset (safe anywhere a browser is allowed, ~250 MB peak):

```sh
cd tests/browser
ASB_BROWSER_E2E=1 go test -count=1 -v -timeout 10m \
  -run 'TestFirstRunSetup|TestServerPageFlows|TestServerChromeAndDialogs'
```

Full suite including the live create (boots ONE 4 GB sandbox VM; needs a
built golden image and ≥ 5500 MB MemAvailable — the scenario self-gates and
fails loudly naming the cause, never a soft skip). Controller recipe, as a
systemd scope so the unit's lifecycle owns the VMs (run it with no other
VMs on the host):

```sh
systemd-run --user --unit=asb-web-e2e --collect --pipe --wait \
  --setenv=ASB_BROWSER_E2E=1 \
  --setenv=ASB_GOLDEN_FROM=/home/agent/.local/share/agent-sandbox-e2e-live \
  --property=WorkingDirectory=/home/agent/repos/agent-sandbox/tests/browser \
  go test -count=1 -v -timeout 90m
```

`ASB_GOLDEN_FROM` points at a state dir holding `vm-golden-image.qcow2` +
`vm-image.stamp` (+ `vm-base-image.qcow2` if present). The images are
hardlinked into the fixture dir (same-filesystem; copy fallback) — the
source dir is never written to and never booted from. Free host memory
first (stop the live bash VM / other sandboxes), else (b) fails its memory
gate by design.

## Environment

- `ASB_BROWSER_E2E=1` — enable the suite.
- `ASB_BROWSER` — chrome executable; default
  `~/.cache/ms-playwright/chromium-1255/chrome-linux64/chrome` (verified on
  this host). Flags: `--headless --no-sandbox --disable-gpu
  --disable-dev-shm-usage`.
- `ASB_SHOTS_DIR` — screenshot dir; default `/tmp/opencode/browser-shots`.

## Selection strategy (documented decision)

No `data-testid` attributes were added to the production UI. Every lookup is
text-based through a small JS helper injected with each evaluation
(`tests/browser/helpers.go`): buttons/links/tiles by their verbatim visible
copy, cards scoped by `.card-title`, modal actions scoped to `.modal`,
fields by their `.field-label`. The panel's copy strings ARE the contract
(mockup digest), so pinning them in the acceptance gate is the point, not an
incidental coupling.
