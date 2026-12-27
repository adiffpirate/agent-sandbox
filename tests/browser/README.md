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
| `TestAssistantHermesLive` | **one 4 GB VM (own fixture)** | the LIVE Hermes assistant story (Task 4.4), run FIRST (the file sorts lexically before `browser_test.go`; guarded against a running `vmFixture`; own fixture + deferred teardown so the VM is gone before (b)): API create (no wizard) → dashboard `Open assistant` same-tab/no-reload/autohide/exact iframe/fixed-left hover rail → the REAL hermes-webui UI ready in an isolated-world in-frame eval (titlebar/composer/session list, NO login form) → sanitized document headers (no XFO; upstream CSP preserved minus `frame-ancestors`; separate added `frame-ancestors <panelOrigin>`; report-only passes through) → vendored-assets air-gap pin (strict `checkAirGap`, zero `cdn.jsdelivr.net` requests — an old golden fails with "golden image predates Hermes asset vendoring — rebuild the golden image" — in-frame `/static/vendor/` refs, zero CDN URLs) → real cookie/CSRF proof (proxy jar invisible: no `Set-Cookie`, no `hermes_session` in the CDP cookie jar or `document.cookie`; `/api/auth/status` `logged_in:true`; the page-delivered 64-hex CSRF token powers `POST /api/session/new` → 2xx JSON) → logout neutralization (`POST /api/auth/logout` answers the proxy's local 204, no upstream dial, and re-entering the route still loads the UI with no login form) → Hermes SSE-through-proxy carry-over (`/api/sessions/events` 200 `text/event-stream`, first event observed via a session mutation) → fixed left sidebar hover-expand/fold over the live frame (expando marker, frame shrinks in flow, no new document response, pointer-away fold, `Sandboxes` restore) → strict air-gap + dialog tripwire. |
| `TestFirstRunSetup` (a) | no | cold daemon → sign-in (Homebase guest chrome: minimal wordmark/theme strip, hidden sidebar nav + topbar + palette trigger + New sandbox, and a REAL Ctrl+K refused by the session gate; the footer honesty line pinned in-viewport with a non-vacuous rect on sign-in AND first-run; BOTH guest screens pinned horizontal-overflow-free at 390px) → "Set up this server" → model endpoint vs stub → passphrase → System Settings-page checklist (honest absent-golden, live probe, done dots) + the authed shell returns (nav visible, trigger visible, active System Settings nav marker) |
| `TestCreateWizardLive` (b) | **one 4 GB VM** | 5-step wizard incl. the XSS name refusal, live model select, the Context-window field (number input, blank-by-default = detect from the server, editable + helper line pinned), web browse ON at step 5 as a plain pill on a **model-only** draft (row desc pinned verbatim; the interlock era is deleted — model-only + web creates), create progress, mid-job RELOAD → dashboard chip, Running card (clean status) |
| `TestSandboxPageFlows` (c) | reuses (b)'s | LIVE OpenCode assistant block (Task 4.4, before the Restart step): the `.sb-head` `Open assistant` anchor (same-tab hash, no target) → shell autohide + exact iframe contract → the REAL OpenCode UI mounted (in-frame isolated-world eval: app root + chrome, NO password prompt) with no 401/`www-authenticate`/login-path/`Set-Cookie` anywhere → sanitized document headers (inline `sha256-` script hash preserved + separate `frame-ancestors <panelOrigin>` policy, no XFO) → the UI's `/api/event` SSE channel 200 `text/event-stream` → the terminal carry-over: session created via the spike-recorded API route, opened in the UI, `ctrl+`` fires the UI's terminal.toggle → the real UI's WebSocket through the proxy (`/api/experimental/persistent-pty/<pty>/connect?…attachment_id…takeover…input_protocol…`, upgrade 101, agent-origin-only) → fixed left sidebar hover-expand/fold over the live frame (expando marker, frame shrinks in flow, no new document response, pointer-away fold, `Sandboxes` restore) → re-enter via the dashboard card and continue. Then: header Restart verb (running-only, strip narration + RUNNING again through state), Reveal/Hide, file named `<img src=x onerror=alert(1)>.png` end-to-end (text-render + dialog trap + encoded download href), delete confirm, logs, amber Stop, dashboard Start, final stop (doubles as the restore-armed gate's setup), restore gate armed side, a second dashboard Start (the Add-ons bounce pins need the live premise — the shipped modal's restart note is gated on the page running), Add-ons card line `Docker: off · Web browse: on`, Add-ons modal web-on pin (pressed toggle pill "On" with aria-pressed, no dropdown chevron; NO provider tiles, plain "Save"), Internet modal: selected tile still "Nothing but the model (default)" (web never moves the mode), then the site-chip draft walk with plain user chips only (every chip carries ×; pasted web addresses saved as suffix-host chips, dedup + refusal lines; modal CANCELLED, never Saved), Assistant modal Context-window field (prefilled with the stored context_size, editable, honest helper line; CANCELLED, never Saved — a context PATCH would bounce the live box), web-off toggle → live-box restart-job bounce (conditional restart note, "Restarting…" strip, RUNNING again through state, card flip; the next-start toast is stopped-box-only now), set-password modal (mismatch refuses inline and leaves the modal mounted; match sets verbatim through the bounce; the next Reveal shows exactly the set value — `c02b` evidence shot), Port forwarding card "None" + modal draft walk (loopback + all-interfaces + LAN-exposure notes pinned verbatim, LAN toggle walk — checking it arms the restart note and shows the warning, unchecking disarms both — restart note gated on live-and-differs, add 3000 → chip + note flips visible, 80-port client refusal line, × removes the chip and the note hides again, CANCELLED, never Saved — a forwards PATCH would bounce the live box), Global instructions card "Standard notice" + modal walk (read-only pre.notice-fixed shows the server-rendered fixed part via GET /api/sandboxes/{id}/notice, textarea EMPTY for the operator's own text — the fixed part is not in it, restart note gated on live-and-differs against the saved text, typing arms it, "Reset to default" clears and disarms, CANCELLED, never Saved) |
| `TestServerPageFlows` (d) | no | web browse card honest branch (three service rows when the host's docker answers, the absence sentence when it does not), model Test + Change modal prefill + two-step key arm, passphrase round trip (orig → temp → orig) with the session surviving, theme persistence (toggle now lives in the sidebar footer — pinned in place and visible before it is cycled), the shell's active-nav marker points at System Settings, runtime SEMANTIC HUE pins (header live dot green-dominant in dark AND auto/light; outline-button ink ≠ hairline color), dev-build About honesty |
| `TestServerChromeAndDialogs` (e) | no | shell digest (honest setup state: "setting up — 0 sandboxes" VM-free, "ready — 0 sandboxes" with a seeded golden — final-review m3) visible in the sidebar footer + nav placement (Sandboxes/Monitoring/System Settings in #sidebar-nav, New sandbox in #topbar) + the zero-sandbox sidebar sandbox list present-but-hidden (guest AND authed-empty) + the palette trigger's desktop label/kbd, the server page's SEVEN-card roster in render order, the create overlay's no-golden gate (final-review m2: step 1 carries the blocking notice + System Settings link when no system image exists; absent when one is seeded; interim MIN-3: the footer verb is DISABLED on every step while the gate shows and the notice's link is the exit — navigates AND dismisses the overlay — so the step-1 name-refusal + walk pins run in the seeded regime), seeded-golden Built line + Rebuild affordance + both Build/Rebuild dialogs opened-and-cancelled, never committed (coverage I-2; the no-image regime pins the "Build" door in (a) — interim D-1), Docker card branch honesty + Manage dialog (empty-name Pull refusal, its verbatim sentence, and NO job queued) + Close verified, Health card honest line + Details dialog report rows ("/dev/kvm", disk/RAM/app lines, advisory note) + Close verified, the seven-card checklist carries a state chip (dot + clear word) on every dotted card (m7), phone drawer opens as a FULL-WIDTH TOP SHEET with a PAINTED backdrop (the topbar toggle OR a tap on the bar's title area), closes via its VISIBLE X button (final-review m10: painted, wired, backdrop hidden, focus back on the opener) and Escape hides it again, and a mid-session 401 re-hides the auth-aware chrome (nav, trigger, drawer toggle), plus the branch-tracking upgrade surface (deploy-manifest flow): tracked-branch line + pre-check note, Check branch verdict naming the deployed commit, amber confirm opened-and-cancelled (never committed), manifest-less card unchanged |
| `TestMonitoringPage` | no (seeded fake running box + stopped box + seeded history fixture) | nav Monitoring (between Sandboxes and System Settings) + active state + context title; health strip `Healthy` + seeded server values (20%, 6.0 GB of 16 GB, 40 GB of 100 GB, load 0.42); 3 server charts with role/aria-label and the CPU chart split into 2 `path.chart-line` segments by the omitted-sample gap; 2 sandbox cards in registry order (alpha Running 12%/2.0 GB/3.0 GB, beta Stopped —/—/1.0 GB, links, 3 charts each); range chip `7 days` issues `window=7d`; retention preset round trip (7→15→7) and custom round trip (invalid 999 refusal verbatim, valid 5, restore 7) persisted in `config.json`; 10s poll preserves a typed custom draft; sandbox Usage card ordered after Add-ons and before Files with `CPU 12% · Memory 2.0 GB · Disk 3.0 GB`, Usage modal charts/30d range/Escape/route teardown (no leftover modal); 390×844 monitoring page fits without horizontal overflow; strict air-gap + JS-dialog tripwire. NO VM. |
| `TestMonitoringPageEmpty` | no (fresh fixture, no sandboxes, no history) | the honest empty monitoring states: `Collecting the first sample…` health strip, four em-dash server values, three `No history in this range.` chart lines, `No sandboxes yet.` with zero sandbox cards, strict air-gap + JS-dialog tripwire. NO VM. |
| `TestStartFailureReason` | no (seeded stopped sandbox with no golden image — the boot refuses before any VM can spawn) | fast-failing Start jobs surface the server's reason instead of vanishing between the POST and the next state read: the dashboard card shows `Build the system image first.` in a persistent `.error-line` + toast with Start re-enabled and status still Stopped, then the sandbox page header does the same on `.sb-start`; strict air-gap + JS-dialog tripwire. NO VM. |
| `TestHomebaseAssistant` | no (FAKE VM) | the assistant route on a seeded fake pair: alpha "runs" via a copied sleep process (cmdline satisfies vm.Running) + a recording loopback fake agent on its AgentVM; beta stopped (files only). Same-tab hash nav from the dashboard/sandbox-page Open assistant (exact href, no target), shell autohide, the exact iframe contract (src/title/sandbox token list/referrerpolicy/fill beside the folded rail), the SIDEBAR SANDBOX LIST (two rows in nav order with honest live/stopped dots, exact same-tab hrefs, no target, no active row on the dashboard; the route's row active on `#/s/<id>` and on the assistant sub-route; the list present-but-hidden in guest chrome and hidden-empty with zero sandboxes — (e)), the FIXED LEFT SIDEBAR RAIL + the SANDBOX SETTINGS PANEL (the shared homepage sidebar fixed left folded to a 56px rail showing ONLY the home-icon wordmark with the full shell content + gear hidden and the stage reserving the rail width; no arrow/quick rail/floating dock; desktop hover-intent (a brief pointer pass does NOT expand it; resting ~0.3 s does) / keyboard-focus expands it to the exact homepage sidebar with the gear mounted inside the active sandbox row's box aligned far right, before the frame in DOM order; on phones the same DOM is a slim 48px full-width TOP strip (wordmark text + menu hint; gear hidden) and tapping ANYWHERE on it — the empty area included, not only the house — opens a full-width top-sheet drawer with backdrop/X/Escape close while the framed agent stays full width below it with its bottom pinned to the viewport bottom; gear dialog ARIA, full card roster in embedded mode — no back arrow, no Open assistant — `.sb-name`, `Sandbox settings` bar, close button, iframe expando marker surviving every open/close, `#app` inert, focus inside the sheet, X/real-Escape/backdrop close paths each restoring focus to the CURRENT gear with `aria-expanded=false`, the nested Internet-access modal layering over the panel with one Escape per layer, the Files card's Open link navigating to `#/s/<beta>/files` with clean panel teardown + a successful reopen, palette refusing Ctrl+K over the panel, the sidebar controls inert + backdrop-covered behind it, the stopped beta route's gear + honest Stopped panel (its header band carries the shared Start door — M2 — on both the page and the embedded panel) AND the stopped assistant STATE CARD carries the shared Start door paired with Back to sandbox (interim MIN-1: presence + enabled pinned, never clicked), the Global instructions modal's Task 10 structure (editable textarea first AND focused on open, fixed notice collapsed behind the pinned summary, wide dialog, filled Save, quiet Reset-to-default, honest "Right now" status line), the Address card's `.addr-url` ink + the danger modals' neutral Cancel (Delete: Cancel border ≠ red commit + the two folder radios default-checked "Keep the folder" with the exact dangerous copy; Reset: pinned copy, red paper, checked backup-first, neutral Cancel ≠ danger Reset commit — both opened and cancelled, never committed), the Set-password modal's honest copy on BOTH boxes (running: "Set restarts the box briefly to install the value"; stopped: "Set starts the sandbox to install this password and leaves it running" — one disclosure only, opened and cancelled, never committed), the stopped Address card's "Available while the sandbox is running." caveat, the Files delete-file dialog opened on the seeded notes.txt and torn down by the route change (central cleanup — modal gone, #app not inert; never committed), the Address Copy fallback with navigator.clipboard stubbed away (a plain-HTTP LAN insecure context: a temporary textarea + document.execCommand("copy") still reports "Address copied."), the phone Files page's folder/breadcrumb 44px targets (rendered from seeded beta `docs/`), the route-teardown modal cleanup (a modal opened over the sandbox page never survives navigation), the missing-sandbox route carrying NO gear, and the 390px phone fit with internal scroll + the 44px phone touch floor asserted on computed rects (panel buttons + gear, dashboard links, drawer toggle + palette trigger + sidebar rows/nav)), proxied round trip (injected Basic auth on every request, browser Cookie stripped, no X-Forwarded-*/Proxy-Auth, same-origin POST proof, SSE payload posted back, upstream framing bait neutralized, upstream Set-Cookie stripped from the panel), fixed left sidebar hover-expand/fold WITHOUT unmounting the iframe (expando marker, expanded sidebar matches the exact homepage sidebar style and the frame shrinks beside it, no overlay backdrop, main live), pointer-away fold, home-icon wordmark + expanded nav-link navigation, the shell context surfaces (topbar contextual title — sandbox name on `#/s/<id>`, "Sandboxes" on `#/`, "System Settings" on `#/server`), the real daemon gate (401 cookie-less, 403 no-CSRF, 200 proven, sanitized document), honest stopped/missing states (Task 12: stopped card names the sandbox + status glyph, missing card carries only the glyph, loading veil snapshotted mid-mount with role + pinned sentence, gear `title="Sandbox settings"`). NO real VM boots. |
| `TestHomebasePalette` | no | the command palette on a seeded STOPPED beta (files only): trigger label + platform kbd hint, dialog role/aria-modal + focused combobox, grouped list (Go to Sandboxes/Go to Monitoring/Go to System Settings, New sandbox, Theme, Open beta — NO Open assistant for the stopped beta), real ArrowDown/ArrowUp active-option walk (aria-activedescendant), real typing filter ("sett" → exactly Go to System Settings) + real Enter navigation, real Ctrl+K open (no stray chord text), honest "No matches." empty state, real Escape + backdrop close with focus restore to the trigger, the create action opening the existing wizard overlay (real Escape closes, route unchanged), the beta action landing on the stopped sandbox page (no assistant frame), the theme action cycling auto→light through the real shared mechanism, phone-viewport palette fit (dialog inside the viewport, Esc kbd visible, trigger kbd collapsed, no horizontal overflow, scrollable list), strict panel-only air-gap. NO VM, NO agent origin. |

## Coverage map (AGENTS.md principle 3 — binding)

A green suite must mean **100% of the application works as the operator
experiences it**: every card, button, modal, field, empty state, honest
sentence. The map below is the honest current state. If a surface is not
listed with a pin, treat that feature as NOT finished; every new feature,
rewrite, or fix lands with its browser pin AND its map line.

Pinned by scenario:
- (a) cold daemon → sign-in form (Homebase guest chrome: minimal wordmark/theme
  strip; hidden nav/topbar/trigger/New sandbox; real Ctrl+K refused — the
  guest sidebar sandbox list is pinned in (e)) → first-run setup → model endpoint vs stub → passphrase →
  checklist honesty → the authed shell returns with the active System
  Settings nav. Guest footer pins: the honesty footer must sit inside the
  viewport on sign-in AND first-run, with a non-vacuous rect (width>0 AND
  height>0 — a collapsed/zero-size footer fails); guest phone pins: both
  guest screens must have zero horizontal overflow at 390x844
- (b) 5-step wizard (XSS name refusal, live model select, Context-window field —
  a number input, blank-by-default meaning "detect from the model server",
  editable, with its honest helper line pinned verbatim — web-browse pill),
  create job, mid-job RELOAD, Running card (clean status word)
- Start refusal honesty (TestStartFailureReason, VM-free): a job that fails before the panel can re-read state still shows the server's exact sentence on the dashboard card and the sandbox page header (persistent `.error-line` + toast), leaves the sandbox Stopped, and re-arms Start for retry
- (c) sandbox page: everyday cards grouped apart from a visually separated danger group (Stop/Reset/Delete), clean Running/Stopped status, Restart/Stop verbs + dashboard Start + state strips (the stopped sandbox-page/panel/assistant Start door is pinned in TestHomebaseAssistant), password Reveal/Hide, file upload/list/download/delete incl. the XSS-named file, logs panel visible + Refresh request proof, Add-ons card line + modal, Internet modal tile default + site-chip walk, Assistant modal Context-window prefill + editability (the existing-box PATCH surface), Port forwarding card + modal draft walk (notes, LAN toggle walk with conditional restart note, chip add/remove, client range refusal, Cancel), Global instructions card + modal walk (read-only server-rendered fixed part, empty editable textarea, conditional restart note, Reset to default clears, Cancel), web-off toggle bounce
- (d) dashboard header "Your sandboxes" + empty state, authed chrome returns
  after sign-in, active-nav marker on System Settings (Sandboxes not active), web
  browse card branches, model Test/Change modal (prefill, never-read-back key,
  two-step arm), passphrase round trip + session survival, theme toggle in the
  sidebar footer (pinned in place) cycling auto→light→dark with persistence
  across reloads, About dev honesty
- (e) shell chrome (sidebar-footer digest — honest "setting up" until a system
   image exists, final-review m3 — + sidebar-nav/topbar placement,
   sidebar sandbox list hidden-empty with zero sandboxes (guest AND authed),
   palette trigger label/kbd, auth-aware hide/show), create overlay (opens as a
   panel over the current page, steps, Cancel, Escape, ghost-tile door, the
   no-golden gate's step-1 blocking notice + System Settings link (final-review
   m2; interim MIN-3: the footer verb disabled on every step under the gate,
   the link the exit that navigates AND dismisses), and the route-change
   cleanup contract), 401 re-hides the auth-aware
   chrome (nav, trigger, drawer toggle included), phone-viewport chrome (nav +
   primary action reachable, drawer opens as a FULL-WIDTH TOP SHEET with a
   painted backdrop (toggle OR title-area tap), closes via
   its visible X button (final-review m10) or Escape, no
   horizontal overflow) + phone create overlay, empty dashboard's absent-golden
   System Settings pointer, server card census in order, server checklist state
   chips (dot + clear word on every dotted card, m7), golden Built/Rebuild
   affordances, Docker card branches + Manage dialog refusal pin, Health line +
   Details dialog + Closes verified, the Health Details dialog opened and then
   torn down by a route change (central modal cleanup, final confirmation M2)
- Homebase shell: the sidebar (wordmark, Sandboxes/System Settings nav with the
  active marker, the sandbox list under Sandboxes, sidebar-footer digest +
  theme toggle), the topbar (drawer toggle, contextual title, palette trigger,
  New sandbox), the guest-minimal chrome (auth-aware hide, real-Ctrl+K
  refusal), the authed return after sign-in and after first-run setup, and the
  401 swap re-hiding everything auth-aware
- sidebar sandbox list (Phase A, TestHomebaseAssistant + (e)): two rows in nav
  order with honest live/stopped dots, exact same-tab hrefs
  (`#/s/<id>/assistant`), no target machinery; NO active row on the dashboard,
  the route's row active (`.is-active` + `aria-current="page"`) on `#/s/<id>`
  and on the assistant sub-route; present-but-hidden in guest chrome and
  hidden-empty with zero sandboxes ((e)); clicking a row navigates in the same
  tab (the beta row from the dashboard lands on the honest stopped card)
- assistant sidebar + sandbox settings panel (Phase A,
  TestHomebaseAssistant): the shared homepage sidebar, folded to a 56px
  DESKTOP left rail with only the home-icon wordmark + the active sandbox
  row's gear inside that row's box aligned far right (full shell content
  hidden, stage reserves the rail width, no arrow/quick rail/floating
  dock), only the home-icon wordmark visible when folded; desktop
  hover-intent (a brief pointer pass leaves the rail folded; resting
  ~0.3 s expands it) and keyboard focus expand in flow to the EXACT
  homepage sidebar geometry/style while
  the framed agent shrinks beside it (no backdrop, main live); on phones
  the same DOM is a slim 48px full-width TOP strip (wordmark WITH text +
  menu hint; gear hidden) whose WHOLE surface — the empty area included,
  not only the house — opens a full-width top-sheet drawer (backdrop,
  X/Escape/backdrop close, focus to the opener) while the framed agent
  stays full width below it, its bottom pinned to the viewport bottom;
  rail DOM order (gear inside the active row box before the frame), the
  gear's dialog ARIA contract
  (`aria-haspopup`/`aria-controls`/`aria-expanded` sync), the panel
  over the assistant with the FULL card roster in embedded mode (no back
  arrow, no Open assistant), `.sb-name` + `Sandbox settings` bar + close
  button, the iframe expando marker surviving every open/close (the framed
  document is never unmounted), `#app` inert while open, focus inside the
  sheet on open and back on the CURRENT gear on every close path (X, real
  Escape, backdrop press), the nested Internet-access modal layering above
  the panel (elementFromPoint + computed z-order) with one Escape closing
  exactly one layer, the Files card's Open link navigating to the sandbox's
  files page with the panel fully torn down and a successful reopen,
  exclusivity (the palette refuses Ctrl+K over the panel; the sidebar
  controls sit inert + backdrop-covered behind the panel, so the rail cannot
  open over it), the stopped route's gear + honest Stopped panel, and
  the 390px phone fit (full-width 48px top strip with wordmark text + menu
  hint and the wordmark's synced aria-controls opener, gear hidden until the
  tap-opened full-width top sheet shows it in the active row at 44px; a tap
  on the strip's EMPTY area opens the sheet; hover expansion disabled;
  backdrop + main inert; frame full width with its bottom at the viewport
  bottom; no horizontal overflow; sheet inside the
  viewport, internal body scroll, and
  — self-eval round 1 Minor-1 — the Password
  card's three verbs riding in ONE flush-right `.card-actions` group with no
  loose button sibling, so a phone row can never strand a lone left-aligned
  verb under the icon column)
- shell context surfaces (TestHomebaseAssistant, VM-free): the topbar
  contextual title (`#context-title` — the sandbox's name on `#/s/<id>`,
  "Sandboxes" on `#/`, "System Settings" on `#/server`). The static export
  half is pinned by `internal/webui/shell_contract_test.go` (shellExports +
  the setSidebarSandboxes call-site pins).
- assistant noport state ("This sandbox has no assistant web address yet…"):
  WAIVED from browser coverage, deliberately — the state is unreachable
  through seeded state because the state DTO always publishes
  `agentWebPort` (asserted in all three assistant scenarios), so a browser
  pin would require production changes made only for the test. The
  defensive branch's copy is pinned statically by
  `internal/webui/assistant_contract_test.go`.
- assistant route (TestHomebaseAssistant, fake VM — no real VM boot): same-tab
  hash nav (dashboard + sandbox page), shell autohide, the exact iframe
  contract (src/title/sandbox/referrerpolicy/fill beside the 56px folded
  rail), the fixed left sidebar rail — folded home-icon wordmark only (gear
  hidden until expanded), desktop hover-intent (brief pass stays folded,
  then resting ~0.3 s expands) / keyboard-focus expanding to the exact
  homepage sidebar with the gear in the active row at far right and the iframe never
  unmounted/shrinking beside it, pointer-away fold; phone tap-open full-width
  top-sheet drawer (backdrop, X/backdrop/Escape close, hover disabled),
  home-icon + nav-link exit — honest stopped/missing
  states (Task 12: the stopped card NAMES the sandbox via `.assistant-state-name`
  + carries the status glyph; the missing card has no name line, only the
  glyph; the loading veil is snapshotted mid-mount with its role + pinned
  sentence before the load event removes it), fake-agent auth injection + cookie strip + CSRF same-origin proof +
  SSE, the ONE exact-origin air-gap exception while the route is framed, the
  gear's `title="Sandbox settings"` tooltip alongside the aria-label (Task 12), the
  stopped page's and stopped panel's Start door (M2), the Address card's
  `.addr-url` ink (computed color differs from the muted `.card-desc`,
  Task 10 review M-1), the Global instructions modal's Task 10 structure
  (textarea first AND focused on open, collapsed fixed notice behind the
  pinned summary, wide, primary Save, quiet Reset-to-default, honest
  "Right now" status line — browser-asserted, and typing a draft does not flip
  it), the danger modals' neutral Cancel (Delete: Cancel's border differs from
  the red commit, review M-5, + the two folder radios default-checked Keep
  with the exact dangerous copy; Reset: pinned copy, red paper, checked
  backup-first, neutral Cancel vs danger Reset commit — both opened-and-
  cancelled, never committed, coverage I-2), the missing-sandbox route
  carrying NO gear, 44px phone touch-floor computed-rect assertions (panel
  buttons + gear, palette options + trigger, dashboard controls + drawer
  chrome), and the route-teardown modal cleanup (security-phase-a: a modal
  opened over the sandbox page never survives navigation)
- LIVE assistant scenarios (Task 4.4 — real agent UIs through the real
  agentproxy):
  - live OpenCode (inside (c), real 4 GB box from (b)): the `.sb-head`
    `Open assistant` anchor (same-tab hash, no target), shell autohide +
    exact iframe contract, the REAL OpenCode UI mounted (isolated-world
    in-frame eval: app root + chrome, NO password prompt) with no
    401/`www-authenticate`/login-path/`Set-Cookie` anywhere, sanitized
    document headers (inline `sha256-` script hash preserved + separate
    `frame-ancestors <panelOrigin>` policy, no XFO), the UI's
    fetch-streamed `/api/event` SSE channel (200 `text/event-stream`), the
    terminal carry-over (session opened in the UI, `ctrl+`` fires the UI's
    terminal.toggle, the real UI's WebSocket through the proxy:
    `/api/experimental/persistent-pty/<pty>/connect` with
    `attachment_id`/`takeover`/`input_protocol` params, upgrade 101,
    agent-origin-only), and the fixed left sidebar hover-expand/fold over
    the live frame (expando marker, frame shrinks in flow, no new document
    response, pointer-away fold, `Sandboxes` restore)
  - live Hermes (TestAssistantHermesLive, own 4 GB VM, runs BEFORE (a)-(e)):
    API create → dashboard `Open assistant` same-tab/no-reload/autohide/
    exact iframe/fixed-left hover rail → the REAL hermes-webui ready in-frame (titlebar/
    composer/session list, NO login form) → sanitized document headers (no
    XFO; upstream CSP preserved minus `frame-ancestors`; separate added
    `frame-ancestors <panelOrigin>`; report-only passes through) →
    vendored-assets air-gap pin (strict `checkAirGap`; zero
    `cdn.jsdelivr.net` requests — an old golden fails with "golden image
    predates Hermes asset vendoring — rebuild the golden image"; in-frame
    `/static/vendor/` refs, zero CDN URLs) → real cookie/CSRF proof (no
    `Set-Cookie`, no `hermes_session` in the CDP jar or `document.cookie`;
    `/api/auth/status` `logged_in:true`; the page-delivered 64-hex CSRF
    token powers `POST /api/session/new` → 2xx JSON) → logout
    neutralization (`POST /api/auth/logout` → the proxy's local 204, no
    upstream dial; re-entering the route still loads the UI, no login form)
    → Hermes SSE-through-proxy carry-over (`/api/sessions/events` 200
    `text/event-stream`, first event observed through a session mutation) →
    fixed left sidebar hover-expand/fold over the live frame → strict air-gap + dialog tripwire
- command palette (TestHomebasePalette): trigger click + real Ctrl/⌘+K open,
  grouped filtered list, real arrow-key active-descendant walk, real Enter
  actions (navigate / create overlay / theme cycle), the honest "No matches."
  empty state, real Escape + backdrop close with focus restore to the trigger,
  guest refusal (a), one-dialog-at-a-time over the create wizard, phone fit +
  the visible Esc kbd chip, and the 44px phone touch floor asserted on the
  palette options + trigger
- monitoring page + sandbox Usage (TestMonitoringPage, VM-free): the sidebar
  Monitoring destination (`#/monitoring`, active marker, context title), the
  server health strip (healthy + reasons), host current values and three
  charts (0–100% with the omitted-reading gap drawn as separate path
  segments), the per-sandbox cards (Running/Stopped, values, charts, links to
  the sandbox page), range chips (1 hour / 24 hours / 7 days / 30 days / All)
  driving the API window, the Keep history retention control (presets
  7/15/30/90 + Custom days, server refusal verbatim, config persistence,
  pruned/lengthened handler behavior in Go unit tests), the 10s poll keeping
  a typed custom draft intact, the sandbox page Usage card (after Add-ons,
  before Files · Activity & logs) and its wide Usage modal (three charts,
  range chip, Escape/route-change teardown), phone 390×844 fit, and the
  strict panel-only air-gap + JS-dialog tripwire; the empty/no-history
  states pinned separately in `TestMonitoringPageEmpty` (collecting strip,
  em-dash values, three honest empty chart lines, no sandbox cards) — the
  browser daemon links a long sampler interval so seeded/empty fixture state
  stays deterministic while the panel's 10s poll is still exercised
- phone drawer/backdrop/overlay (e): the topbar toggle OR a title-area tap
  opens the full-width top-sheet drawer with a painted backdrop, Escape
  closes it (focus back to the opener),
  nav from inside closes it, no horizontal overflow, and the create overlay
  stays usable near-fullscreen
- the legacy raw agent port's gate is also pinned OUTSIDE this module, so
  the map stays complete: `tests/e2e/agents_test.go`
  (`TestRunBothAgentsRoundTrip`) proves the public `AgentWeb` port answers
  a cookie-less GET with the session gate's 401 (the session-ended page
  copy verbatim) and proxies a household-session GET through to the guest
  agent (200), while its protocol probes use the loopback `AgentVM`
  upstream; `internal/agentproxy`'s hermetic unit tests pin the same
  fail-closed gate (401/403/503 shapes, zero upstream dials on rejects)
  without any VM

- polish surfaces (branch Task 8–13 + final-gate fixes; already browser-covered
  surfaces whose styling/copy is regression-pinned STATICALLY and shown in the
  visual gallery): files folder glyph + phone two-column meta grid + crumb
  separator contrast + phone-wrapping long names + Delete danger-outline
  (`finalfix_polish_test.go`, `residual_round5_test.go`, `task11_polish_test.go`,
  `finalgate_polish_test.go`); logs household caption "Source: System startup"
  + Files/Refresh header cluster + accent-underline active tab
  (`finalfix_polish_test.go`, `finalgate_polish_test.go`, `task11_polish_test.go`);
  Docker images count/"scroll for more" cue (`finalfix_polish_test.go`); server
  state-chip wrap + fixed-paper contrast/ink/focus-ring/native-control tokens
  (`finalfix_polish_test.go`, `color_contract_test.go`); first-run Save primary
  (`finalfix_polish_test.go`) + two-section setup + footer viewport rect
  (`entry_polish_test.go`, (a));
  head-of-phone 44px floor static CSS pins (`finalfix_polish_test.go`,
  `finalgate_polish_test.go`, `task12_polish_test.go`); add-on modal
  descriptions + pressed toggle pills (`finalgate_polish_test.go`);
  neutral Cancel on every fixed-paper confirm (`finalgate_polish_test.go`);
  danger-trio consequence-class ramp (`task10_polish_test.go`, `interim_polish_test.go`).
- phone 44px touch targets (coverage I-1 + final-confirmation M4): `TestHomebaseAssistant`
  (panel buttons + gear, dashboard `.dash-name`/`#new-sandbox`/`#sidebar-toggle`/
  `.command-trigger`, drawer `.nav-link`/`.sidebar-sandbox-link`, files
  `.name-btn` + `.crumb a`/`.crumb-btn` at 390x844 — shot h15b-phone-files),
  plus the phone `.notice-details summary` min-height pin in
  `finalconfirm_polish_test.go`,
  `TestServerChromeAndDialogs` (drawer toggle, close X, nav links) and
  `TestHomebasePalette` (palette options + trigger) assert computed rect >= 44px
  at 390x844; CSS floor pinned in `finalfix_polish_test.go`,
  `finalgate_polish_test.go`, `finalconfirm_polish_test.go`,
  `task12_polish_test.go`.
- final-confirmation functional fixes (DeepSeek final reviews B M1-M4 and
  round 2 M1-M3): the Internet-access modal omits `domains` when switching
  away from "Only these sites" so the saved whitelist is preserved — static
  pin `finalconfirm_polish_test.go` + server behavioral pin
  `internal/api/sandbox_routes_test.go::TestPatchNetworkModeWithoutDomainsPreservesWhitelist`;
  the Set-password modal's running/stopped copy branches browser-pinned on
  both alpha (running) and beta (stopped) in `TestHomebaseAssistant`; the
  Address Copy insecure-context fallback browser-pinned with stubbed
  clipboard + `execCommand`; files folder/breadcrumb 44px targets above; the
  base danger-outline button follows the theme ramp (`--danger` + color-mix
  hover) while `.card-red` keeps the fixed paper pair — pinned in
  `color_contract_test.go::TestDangerOutlineThemeAwareContrast` and
  `finalconfirm_polish_test.go`; the router's `cleanupView()` centrally calls
  `closeAllModals({ restoreFocus: false })` so Files delete and System
  Settings dialogs die on route change / 401 (static pin + browser pins in
  `TestHomebaseAssistant` and (e)); wizard step-4 copy narrowed to what is
  actually editable later (Memory + Folder writes fixed); stopped Address
  caveat; tokenized input placeholders; phone disclosure summary 44px;
  password modal states its consequence once; modal card descriptions wrap
  at word boundaries; dark amber hover ink + red-paper danger-outline hover
  wash.

Known gaps — open work, each needs a scenario pin before its surface is
"done": the VM-bound sandbox-page modals for Reset-to-clean-state and
Delete-sandbox are now opened-and-cancelled in the VM-free acceptance browser
(`TestHomebaseAssistant`: Reset copy/paper/checked backup/neutral Cancel vs
danger commit; Delete's two folder radios, Keep default, exact dangerous copy
— neither committed, so the actual reset/delete lifecycle runs stay VM-bound
by design); also unpinned: the password
Copy verb (the Address Copy verb + the insecure-context copy fallback are
pinned in TestHomebaseAssistant; password Reveal/Hide stays VM-bound in (c)),
the stopped-box "applies at the next start" toast, the "Sandbox not
found." redirect, the wizard Back verb and its create-failure block,
the log-tab switching and the logs page's back-link
(the files→logs sibling link IS clicked in c; files folder navigation is
pinned on phone in TestHomebaseAssistant — h15b-phone-files), the
first-run Save refusal, and the create overlay's backdrop-click dismissal
(the settings panel's backdrop press IS pinned in TestHomebaseAssistant);
wizard option-copy not yet pinned (Hermes
tile desc, the three internet-mode description lines, the Large tile,
Folder-writes labels); the sandbox-page log tab labels rendering non-empty;
the update flow on a NON-dev stamped build (Check → latest verdict → install
confirm) — needs a versioned fixture; wrong-passphrase sign-in refusal; the
Build/Rebuild dialog is opened-and-cancelled in (e) in both regimes (the
actual build job stays out of the VM-free gate); clicking the alpha sidebar
row (a running box) is covered by the same-anchor beta row click + alpha
href/active-row pins rather than a second framed click.
(The old "Open assistant" affordance gap is closed: TestHomebaseAssistant
pins the exact same-tab hash href, the fixed left hover sidebar, and the proxy story against
a FAKE agent, and the LIVE OpenCode/Hermes iframe content is now pinned by
(c)'s live assistant block and TestAssistantHermesLive (Task 4.4). The old
"active-nav marker" gap is closed:
(d) pins the System Settings marker and the non-active Sandboxes link.)

Order matters: **TestAssistantHermesLive runs FIRST** (its file sorts
lexically before `browser_test.go`) and owns its own fixture + VM — it
defers `teardown()` so the 4 GB VM is gone before (b) starts, and it fails
loudly if the shared `vmFixture` is already running (the two VMs never
overlap). **(b) and (c) share one fixture in one process** — run the whole
suite unfiltered (no `-run` that drops (b)). (a), (d), (e),
TestMonitoringPage/TestMonitoringPageEmpty, TestStartFailureReason, TestHomebaseAssistant and TestHomebasePalette are VM-free by construction —
no VM can boot from any of them: none posts a VM verb, (e) seeds the golden
image into its fixture ONLY when `ASB_GOLDEN_FROM` is set and that is a file
copy it never boots from (its Build/Rebuild dialogs are opened-and-cancelled only, never committed), and the
assistant scenario's "running" box is a seeded fake process, not a VM.

Cross-cutting pins every tab enforces: the **air-gap rule** (every http(s)
request the page made must hit the panel's own host:port — the ONE exception
is the exact-origin agent allowance in the `tests/browser/airgap` policy
package, opted into only while an assistant route is framed via
setAgentOrigin/clearAgentOrigin (TestHomebaseAssistant and the live
OpenCode/Hermes scenarios — (c)'s live assistant block and
TestAssistantHermesLive); every other
scenario, TestHomebasePalette included, stays strict panel-only) and the
**JS-dialog tripwire** (any `alert()`/`prompt()` firing fails the scenario —
that is the XSS pin's teeth — asserted in every scenario, not just (c)).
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

## Visual gallery (evidence harness, NOT an acceptance pin)

`TestVisualGallery` (visual_gallery_test.go) walks every user-visible surface
on VM-free fixtures and writes one screenshot per surface — the inventory the
Phase B UI audits read. It carries no new coverage pins: the only assertions
are setup sanity (including the danger-Cancel hover-landing readback below),
the JS-dialog tripwire and the air-gap policy, so it is deliberately absent
from the scenario matrix above. Gated twice:
`ASB_BROWSER_E2E=1` AND `ASB_VISUAL_GALLERY=1` (it skips otherwise).

```sh
cd tests/browser
ASB_BROWSER_E2E=1 ASB_VISUAL_GALLERY=1 \
  ASB_SHOTS_DIR=/tmp/opencode/ui-gallery ASB_SHOTS_RUNID=gallery-baseline \
  go test -count=1 -run TestVisualGallery -v -timeout 8m
```

Writes `/tmp/opencode/ui-gallery/<label>/NN-<slug>.png` — 106 shots on the
round-5 baseline: 48 desktop-light (cold sign-in/first-run/empty
dashboard/checklist, populated + empty dashboard, wizard step 1 under the
create gate (the cold/main fixtures seed no golden, so interim MIN-3 blocks
their walk — the gate notice + the disabled Next IS the honest shot there),
stopped +
running sandbox pages, all ten sandbox modals
opened-then-cancelled (interim D-2: the Restore modal on its red destructive
paper with the danger-outline commit; interim D-3: the Stop modal's commit in
its amber paper's outline, matching its door) + the Reset/Delete danger
dialogs' neutral-Cancel hover shots, files, logs, the seven System Settings
cards + a
scrolled lower-cards shot + its five dialogs, the Monitoring page + the
sandbox Usage modal, the palette
open/filtered/empty, the framed assistant + folded rail + expanded sidebar + settings panel top/danger
+ nested modal, honest stopped/missing assistant states, and the
wizard-walk fixture's UNGATED wizard walk — steps 1-5 + the name refusal
(w01-w05, see below); 44 dark-theme
recaptures of every distinct page/modal/panel (the cold sign-in guest screen
— Task 9 review minor — dashboard, wizard step 1 under the gate, both
sandbox pages, all ten sandbox modals + the danger-Cancel hover shots — the
ramp where the theme-flipped hover wash used to swallow the fixed paper ink
at ~1.01:1 (Task 10 fix round I-2), stop modal, files, logs, server +
scrolled + all five server dialogs, Monitoring + its Usage modal, framed
assistant + folded rail + expanded sidebar + panel top/danger,
stopped/missing states, palette, the wizard-walk fixture's
ungated wizard step 1 (w06) plus its steps 2-5 (w08-w11, round-5 GAP-2 —
the dark ramp carries the whole ungated walk's tail) and the amber commit's
hover on the fixed paper (k10b, round-5 RES-3 — the ramp where the
theme-flipped wash used to leak a dark slab under fixed-light paper ink));
and 19 phone-390x844 (dashboard,
drawer, palette, wizard under the gate, sandbox page, server, monitoring,
files — the
frame carrying the MIN-5/CAR-1 verb-attachment tripwire, the verbs pinned to
the name row — logs, Internet +
instructions modals, panel over the frame, the assistant top strip with the
framed agent full-width under it (m13) and its tap-opened top sheet (m14),
the assistant-stopped frame
(m12, round-5 GAP-1 — the Start door's phone rendering), the phone-DARK
pair (m15 dashboard, m16 drawer — review round 1's evidence gap #6), and
the wizard-walk fixture's ungated wizard step 1 (w07) plus its tallest step
on a phone, step 4 Sizing (w12, review round 1's gap #7)).

The wizard-walk fixture ("gallery-wizard-walk", round 4) exists because
interim MIN-3 gates the create wizard while `golden.present` is false: the
gate shots above honestly record that regime, but the wizard steps are a
real product surface and must stay in the evidence set. Its `BeforeDaemon`
hook seeds the minimum honest golden state the daemon reads for the present
flag (`seedGalleryGolden`): a `vm-image.stamp` in `build.WriteStamp`'s
key=value shape — a READABLE stamp is all `GET /api/state`/diagnostics need
to report `golden.present=true`, no field is required — plus a placeholder
file under `vm-golden-image.qcow2`'s name that says it is a placeholder. No
API response is faked, no VM verb is POSTed (Create is never clicked; no
code path ever opens the placeholder), and the test verifies `present`
flipped via the state DTO before walking and that the gate notice is absent
whenever the wizard opens.

The hover shots park a REAL CDP
pointer on the modal's Cancel (fixed-light red/amber papers) and on the Stop
dialog's amber commit (k10b) and fail unless the button's computed background
is the resolved paper tile wash (`--red-tile` / `--amber-tile`) — a dead hover
can never pass itself off as evidence. At start the harness removes the
previous run's `*.png` from the resolved run dir (scoped to
`$ASB_SHOTS_DIR/$ASB_SHOTS_RUNID`) and logs the count, so a reused label
never keeps stale evidence.
`ASB_SHOTS_RUNID` overrides the run-id subdir so consecutive gallery
iterations are comparable (omit it and the UTC stamp applies, as everywhere
else). Safety contract: no real golden image (the wizard-walk fixture's
dummy stamp + placeholder are never booted), no sandbox lifecycle verb, no
Reveal click, no external URL; the agent origin is opted into only while an
assistant route is framed. Like every shots dir, it may contain secrets from
other scenarios' runs — look before publishing.

## Running

Gate (mandatory): without `ASB_BROWSER_E2E=1` the whole suite prints why it
is skipped and exits 0.



The air-gap policy's pure unit tests need no browser and no gate:

```sh
cd tests/browser && go test ./airgap -count=1
```

VM-free subset (safe anywhere a browser is allowed, ~250 MB peak; includes
the two Homebase scenarios — no real VM boots from any of them):

```sh
cd tests/browser
ASB_BROWSER_E2E=1 go test -count=1 -v -timeout 15m \
  -run 'TestFirstRunSetup|TestServerPageFlows|TestServerChromeAndDialogs|TestMonitoringPage|TestStartFailureReason|TestHomebaseAssistant|TestHomebasePalette'
```

Full suite including the live create and BOTH live assistant scenarios
(TestAssistantHermesLive boots ONE 4 GB Hermes VM of its OWN first and tears
it down before (b); (b) boots ONE 4 GB sandbox VM that (c) reuses; needs a
built golden image and ≥ 5500 MB MemAvailable — the scenarios self-gate and
fail loudly naming the cause, never a soft skip). Controller recipe, as a
systemd scope so the unit's lifecycle owns the VMs (run it with no other
VMs on the host):

```sh
systemd-run --user --unit=asb-web-e2e --collect --pipe --wait \
  --setenv=ASB_BROWSER_E2E=1 \
  --setenv=ASB_GOLDEN_FROM=/home/agent/.local/share/agent-sandbox-e2e-live \
  --property=WorkingDirectory=/home/agent/repos/agent-sandbox/tests/browser \
  go test -count=1 -v -timeout 90m
```

Standalone Hermes live scenario (same golden + memory requirements; run it
with no other VM on the host — it owns its fixture and tears the VM down
before returning):

```sh
cd tests/browser && ASB_BROWSER_E2E=1 ASB_GOLDEN_FROM=/home/agent/.local/share/agent-sandbox-e2e-live go test -count=1 -v -timeout 30m -run '^TestAssistantHermesLive$'
```

An OLD golden image (built before the Hermes asset vendoring, Tasks
2.1/2.2) fails TestAssistantHermesLive with the explicit message
"golden image predates Hermes asset vendoring — rebuild the golden image"
(the framed UI requests `cdn.jsdelivr.net`); rebuild the golden and rerun.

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
- `ASB_SHOTS_RUNID` — overrides the run-id subdir inside `ASB_SHOTS_DIR`
  (the visual gallery uses it for a deterministic directory per iteration;
  unset, the TestMain UTC stamp applies).
- `ASB_VISUAL_GALLERY=1` — additionally enables TestVisualGallery (the
  screenshot evidence harness); without it the gallery skips even with the
  suite gate on.

## Selection strategy (documented decision)

No `data-testid` attributes were added to the production UI. Every lookup is
text-based through a small JS helper injected with each evaluation
(`tests/browser/helpers.go`): buttons/links/tiles by their verbatim visible
copy, cards scoped by `.card-title`, modal actions scoped to `.modal`,
fields by their `.field-label`. The panel's copy strings ARE the contract
(mockup digest), so pinning them in the acceptance gate is the point, not an
incidental coupling.
