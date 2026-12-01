# Live E2E matrix — Go control-plane core

All scenarios run on this machine (`feat/web-ui-replaces-cli`) with
`E2E_LIVE=1 go test -count=1 -v -timeout 2400s -run <scenario> ./tests/e2e/`.
The suite is a no-op with a printed reason unless `E2E_LIVE=1` is set (and is
also skipped under `-short`). Stdlib-only harness; no production config is
edited by hand except the generated fixture's own `config.json`.

## Environment facts (prepared by the controller; no install commands needed)

| Fact | Value on this host |
| --- | --- |
| KVM | `/dev/kvm` is `rw` for the agent user (uid 1001, groups `agent`, `kvm`) |
| virtiofsd | `/usr/libexec/virtiofsd` plus `/usr/lib/qemu/virtiofsd` symlink |
| OCI registry | `~/.local/bin/registry` (executable) |
| uid mapping | `/usr/bin/newuidmap` present |
| UEFI firmware | `/usr/share/OVMF/OVMF_CODE_4M.fd` and `OVMF_VARS_4M.fd` |
| ISO tool | `xorriso` (`genisoimage`/`mkisofs` are absent) |
| Co-resident bash VM | `inst-6ae3f257` on ports 2937/19805/5715/12149/14715 — **never touched** |
| Occupied LLM port | 8080 is held by an existing `python3 tests/dev/stub-llm.py` stub — the harness picks its own free port and writes it into `ModelPort` |
| Base image | `~/.local/share/agent-sandbox/vm-base-image.qcow2` (248 MB, valid qcow2) — copied into the fixture state dir to skip the download |
| Host memory | ~4.27 GB `MemAvailable` with the bash VM using 3 G; host total 7.8 GB |
| Disk | `/tmp` is a 2.3 GB tmpfs, so the fixture state dir lives at `~/.local/share/agent-sandbox-e2e-live` (real disk, 79 GB free) |
| E2E ports | slot bases 2222/11434/9090/19090/5000/14000 were verified free |
| Host rootless docker | live: the rootless dockerd systemd --user unit is active and its socket is `/run/user/1001/docker.sock`; `DOCKER_HOST=unix:///run/user/1001/docker.sock docker images` lists images, but the CLI's own `rootless` context default (`~/.docker/run/docker.sock`) misses the socket, so the harness/daemon env must export that `DOCKER_HOST` (row 10's pull job failing is the honest guard) |

Panel UI flows are a separate suite: the chromedp harness in
`tests/browser/` (its own nested Go module) — environment, gates and the
controller run recipe live in `tests/browser/README.md`; its evidence row
is row 12 below.

## Adaptations made for this machine

1. **Memory budget fixture.** With 4.27 GB available, `CanStart`'s 85% rule
   (4096 MB > 0.85 × 4271 MB) refuses even a first 4 G VM. The original brief's
   8 G-twice variant refuses the first start for the same reason. The e2e
   daemon is therefore built with
   `-ldflags -X github.com/adiffpirate/agent-sandbox/internal/vm.memInfoPath=<fixture>`
   where the fixture says `MemAvailable: 6144000 kB`. One 4 G VM fits 85% of
   6000 MB; a second does not, so `TestMemoryRefusalMessage` still proves the
   "Stop <name> first." message against the real production `CanStart` code.
   No runtime flag or environment variable changes the production budget.
2. **Base image reuse.** The cached base image is copied into the fixture's
   state dir; `BuildGolden` still provisions a fresh golden VM from it.
3. **Fixture reuse.** The state dir has a stable path so each scenario (run
   with its own `-run` flag) can reuse the golden image; stale sandboxes are
   purged at setup and all fixture processes are killed at teardown.
4. **Golden image preservation (production fix).** A failed rebuild now puts
   the last valid qcow2 golden image back instead of deleting it; a malformed
   Hermes-webui pin is rejected on the host so the failure is fast and names
   Hermes resolution rather than spending a full guest boot. A build killed
   mid-flight keeps its stash safe too: the next build never clobbers a valid
   `.previous` pair, quarantining unproven artefacts (a bare qemu-img overlay
   is indistinguishable from a provisioned image by magic bytes alone, so
   provisioning proof is the accompanying complete stamp) under a timestamped
   `.crashed` suffix instead.
5. **Unit-test leak guard (production-side fix).** `TestBuildRefusesWhileRunning`
   in `internal/api` was the api-package test whose service is wired with real
   default seams; a missed stub had let a real `build.Exec` boot qemu on slot 0
   (port 2222) and outlive the test. `newBuildHarness` now overrides `build.Exec`
   with a failing guard (restored via `t.Cleanup`), so an unstubbed test fails
   instead of leaking a VM. The controller killed the leaked qemu; the harness
   never touched the bash VM.
6. **Create already boots.** `POST /api/sandboxes` queues the boot job itself,
   so a follow-up `start` returns 409 `job_running`. The harness uses
   `createSandboxWithJob` and waits on the create job everywhere a booted VM
   is needed.
7. **SSH output chatter.** The SSH transport returns stdout+stderr combined, so
   OpenSSH's "Permanently added …" banner and the PTY "Connection to … closed."
   footer surround command output (and used to poison the parsed Hermes
   build-info path, exit 127 — fixed in production by `parsedValue`, commit
   c8d20e7). The harness parses guest statuses with `guestHTTPStatus`, which
   ignores the same chatter.
8. **OpenCode V2 session shape.** `POST /session` answers
   `{"data":{"id":"ses_…"}}`; the agents scenario accepts that and the older
   top-level `id`. The message list is shape-divergent too, which cost one
   strict-mode re-run: the v2 page payload discriminates messages by
   `type:"user"/"assistant"` inside `{"data":{"items":[…],"cursor":…}}`
   with text in `content:[{type:"text",…}]`, while v1 uses
   `[{info:{role},parts:[…]}]`. `assistantTexts` accepts both (plus the flat
   v1 `{role,parts}` form), pinned by shape regressions in
   `tests/e2e/parser_test.go`, and the failure path dumps the last raw
   payload so any future drift is diagnosable from the retained log.
9. **Operator audit trap.** The suite's stray-process audit (and the setup/
   teardown `killStateProcesses`) match any `/proc` cmdline containing the
   fixture state-dir path. A monitoring shell whose own command line embeds
   that path (e.g. `tail …/<state-dir>/build-serial.log`) is therefore caught
   as a "leftover process" (or SIGKILLed). One `TestRebuildFlow` run failed
   exactly this way at 177.29s with the scenario itself complete; the rerun
   passed. While the suite runs, monitor only via the harness log copies under
   `/tmp/opencode/e2e-live-logs` and never type the state-dir path literally.
10. **Virtiofs delete visibility.** The Go port launches virtiofsd exactly
    like the bash reference (`start_virtiofsd`, no `--cache` flag → auto
    coherence), so a host-side delete in the shared folder can remain
    invisible to a live guest until the guest's dentry/page caches are
    dropped or the VM restarts — bash-era parity behavior, not a Go bug. The
    files scenario therefore asserts host-side removal with a direct
    `os.Stat` from the test process, then drops the guest caches as root
    (`sync && echo 2 > /proc/sys/vm/drop_caches`, a test-only step) before
    requiring the guest `cat` to return ENOENT.

## Production bugs found by the live run (fixed with unit regressions)

- Failed rebuild deleted the last good golden image and its stamp, leaving
  `/api/state` without a usable image (commits 587e095, 5dc72b0; regressions
  in `internal/build/build_test.go`).
- `preservePreviousGolden` deleted any existing `.previous` before rotating
  the current image in, so a build killed mid-provision left its good image
  one failed rebuild away from destruction — and the qcow2 magic-byte gate
  cannot tell a bare qemu-img overlay from a provisioned image (commit
  3a50ab8; regressions `TestBuildGoldenDoesNotClobberStashFromCrashedBuild`
  and `TestPreservePreviousGoldenQuarantinesUnprovenImage`).
- An invalid `hermesWebuiPin` was only noticed after a 40-minute guest boot;
  malformed pins are now rejected on the host before provisioning (commit
  587e095; regression in `internal/build/download_test.go`).
- SSH banner/footer chatter was concatenated into parsed guest values: Hermes
  install died with exit 127 and the one-agent invariant could read an empty
  unit status (commit c8d20e7; regressions `TestReadBuildInfoIgnoresSSHChatter`
  and `TestEnsureAgentDownSeesActiveThroughSSHChatter`).
- `TestBuildRefusesWhileRunning` leaked a real qemu on port 2222; the api
  package's build harness seam now fails closed on an unstubbed Exec
  (commit 587e095).

## Results

| # | Scenario | Result | Duration | Notes |
| --- | --- | --- | --- | --- |
| 1 | `TestAPIBasics` | PASS | 0.00s | health, 401s, first-run flag, CSRF, bad name, stub model list; re-run 2026-11-28 with the full scenario-end audit wired in (suite total 2.77s, slot sweep green) |
| 2 | `TestPortsStableAcrossTwoSandboxes` | PASS | 52.64s | re-run 2026-11-28 after fixing its vacuity — the old 0.51s row was meaningless (no golden image, every job terminalised instantly, restart error tolerated); now `ensureGolden` plus three real boots (A hermes → stop → B opencode → stop → restart A), every job `done`; slot 0/1 port families disjoint; ports stable across the restart |
| 3 | `TestBuildGoldenLive` | PASS | 152.56s | first run provisions the full golden image; every later scenario reuses it (re-run of this scenario then takes 0.01s); bogus-pin refusal names the Hermes tag resolution; post-fix re-run 2026-11-28: PASS 0.01s on the reuse path with the build gate active (6.0 GB free) — the full-provision path post-fix is row 9 |
| 4 | `TestRunBothAgentsRoundTrip` | PASS | 36.76s | Hermes `/health` 200, switch to OpenCode, prompt "PING" answered by an assistant-role message carrying the stub LLM's negative reply line (`stub-llm: no PONG in last user message`) — a real LLM round trip, not a self-fulfilling sentinel echo; 2026-11-28 strict re-run (the old 34.79s row predated the strict assertion) |
| 5 | `TestWhitelistRoundTrip` | PASS | 55.52s | sites mode: github.com=200, example.com refused (curl exit 6); model-only blocks both |
| 6 | `TestResetDeleteSemantics` | PASS | 31.08s | folder survives reset/keep; purge removes it |
| 7 | `TestMemoryRefusalMessage` | PASS | 16.55s | refusal names "Memory First" and says Stop … first (meminfo fixture, see adaptation 1) |
| 8 | `TestBackupRestoreRoundTrip` | PASS | 157.68s | marker in VM home survived reset(backupFirst)+restore-home; backup streamed via `guest.StreamOut`, restore via refuse-live → temp agentless boot → `CopyToVM` → extract → stop. Post-fix live re-runs (2026-11-28, 3 attempts) could not complete on this host: each ended in a kernel OOM (journald result `oom-kill`) during the backup/restore tar-streaming phase while a 4 G agent-sandbox filled its guest — forensics under "Known host side effect"; the restore boot-gate change itself is unit-regressed (final-review fix report) |
| 9 | `TestRebuildFlow` | PASS | 170.07s | re-run 2026-11-28 after the final-review fixes (the row's first full build+boot with the gate in place; pre-fix 167.48s): the build's memory gate passed at 6.0 GB free before any backup/stop/boot; 409 `sandboxes_running` names the live sandbox; `stopAll` rebuild does the suite's second full provision; session overlay wiped, folder file kept, next start recreates a non-empty overlay |
| 10 | `TestDockerAddonEndToEnd` | PASS | 17.78s | `POST /api/server/docker/pull` of `alpine:3.20` reaches `done`; create (model-only, 4 G) with `addons.docker` echoes the selection; boot-time sync pushed it to the slot registry; inside the model-only guest (no internet) `docker run --rm alpine:3.20 echo offline-ok` answers `offline-ok` and `docker images --format …` lists `10.0.2.100:5000/alpine:3.20` — daemon env must export `DOCKER_HOST=unix:///run/user/1001/docker.sock` (see Environment facts); standalone run 19.79s, full-suite run 17.78s |
| 11 | `TestFilesAndLogsRoundTrip` | PASS | 15.98s | files upload → guest sees the marker in `/home/agent/workdir` (virtiofs) → byte-identical download → listing entry with exact size → `.evil` upload 400 → `logs` route returns a non-empty `boot` tail (names only from boot/proxy/registry/fs/net) → delete → host file gone, guest (after `drop_caches`, see adaptation 10) reports it gone, content GET 404; standalone 16.01s, full-suite 15.98s |
| 12 | `browser panel flows (a)-(d)` | PASS | 59.979s (suite) | tests/browser chromedp suite against the real daemon, full live run 2026-12-01 18:20 UTC on tree `d34cd0b` (supersedes the equally-green 2026-11-29 runs on `ae246ad`/`76b5eab`): (a) `TestFirstRunSetup` 1.07s — sign-in/first-run wizard end-to-end with the stub model endpoint, air-gap request interception pin; (b) `TestCreateWizardLive` 13.33s — five-step wizard creates a real 4 G VM that boots to RUNNING (XSS-name refusal shot, mid-job reload re-attaches the dashboard job chip from server state); (c) `TestSandboxPageFlows` 39.16s — header Restart verb live (card returns to RUNNING), password reveal/hide, XSS-named file upload/listing with dialog tripwire (no `img` element, zero dialogs) through the openat-hardened file routes, download href, delete flow, logs tabs + refresh, amber stop modal, dashboard Start again, restore-backup modal gates pinned BOTH directions (Restore disabled while running, armed when stopped — never clicked), URL-tolerant site-whitelist input (pasted `https://www.bbc.co.uk/news/` saves the chip as `bbc.co.uk` per the suffix-match whitelist semantics; dedup on the extracted value; bad input keeps the honest refusal); (d) `TestServerPageFlows` 4.15s — model Test/Change with the two-step key arm, passphrase change round trip with the empirical session truth, theme persistence across reload, About-card dev-build honest refusal. Evidence: 45 screenshots `/tmp/opencode/browser-shots/20261201-182001Z/`, log `/tmp/opencode/planc-browser11.log`. Honest interim failures on the way: run 2 `(b)` "VM SSH did not come up" (fixture missing the golden's SSH keypair — fixed by seeding it, `53831fc`), runs 6/7 harness races on disabled buttons and the `call()` OK contract (fixed, `f85d83f`/`ae246ad`), run 10 a bogus ready-marker flake (fixed by making `cardClick` poll until the button is enabled, `d34cd0b`); the browser harness VM-memory floor was aligned to this spec's 5.5 G gate (`a48ff20`). Run recipe: `tests/browser/README.md` |

Scenario-end audit (harness `auditScenario`, registered before any sandbox
so it runs last via LIFO cleanups, and runs even when the scenario failed
early): a `/proc` sweep — no process whose cmdline contains the fixture state
dir may survive — plus a bind-probe sweep of all six port families for every
registry slot (60 slot ports, 15 s grace each). Each created sandbox also
gets its six ports re-probed right after its own stop+delete cleanup, and
`TestMain`'s teardown re-runs the slot sweep and fails the run if any slot
port is still bound. The co-resident bash VM's ports are outside the slot set
and it remains alive.

Audit coverage of the rows below: rows 1, 2 and 4 were re-run 2026-11-28 with
this full port+process audit wired in. Rows 3 and 5–9 were recorded before
the per-scenario port sweep existed — those runs did the `/proc` audit at
scenario end (and row 2's old 0.51s duration was itself the vacuity the
re-run fixed), and their slot ports were confirmed free by the full-suite
teardown; the port-check addition does not invalidate those rows, but no
per-scenario port sweep was recorded for them.

Full-suite confirmation run (2026-11-28, after rows 8 and 9 went green):
`E2E_LIVE=1 go test -count=1 -timeout 2400s ./tests/e2e/` →
`ok github.com/adiffpirate/agent-sandbox/tests/e2e 504.248s` — all 9
scenarios green in one process, golden image reused for every scenario except
the rebuild flow's deliberate second provision. Teardown audits confirmed:
no qemu/virtiofsd/fixture-haproxy left (only the host's own system haproxy
master/worker from `/etc/haproxy/haproxy.cfg` remains, as it did before the
suite), all slot-base ports free, bash VM untouched.

The suite is 11 scenarios now (rows 10 and 11 add the docker add-on and the
files/logs round trip). Plan B regression confirmation (2026-11-29):
`E2E_LIVE=1 DOCKER_HOST=unix:///run/user/1001/docker.sock go test -count=1
-timeout 2400s -skip TestBackupRestoreRoundTrip ./tests/e2e/` →
`ok … 405.757s` — 10 of 11 scenarios green in one process after every Plan B
change (docker add-on, files, logs, boot-sync step); row 8 stays skipped as
the documented host-capacity block (three post-Plan-A reruns all `oom-kill`
in the restore phase on this 7.8 G no-swap host — see Known host side
effect); rows 10–11 also ran standalone green (19.79s / 16.01s).

Suite is now browser-covered: plan C's acceptance adds the chromedp panel
suite in `tests/browser/` (row 12) — first-run, wizard-live-create, sandbox
page (incl. the task-11 Restart verb) and server page flows, screenshots as
evidence — run per `tests/browser/README.md`.

## Known host side effect (recorded after the final review)

During the first e2e window, a leaked 4 G test VM (the `internal/api`
harness leak, see adaptation 5) co-existed with the 3 G bash VM and a 4 G
golden-build VM; the 7.8 G host over-committed and the bash sandbox VM
`inst-6ae3f257` died — likely OOM-killed (no harness audit ever matched it:
its cmdline names the bash state dir, outside the audit's scope). It could
be restarted with `./agent-sandbox run` in its project directory
(historical: Plan C's final commit deleted the bash script, so that path no
longer exists — the Go panel now owns this machine). The Go side
can no longer cause this: `POST /api/server/build` now gates on
`vm.MemAvailableMB() >= 4600 MB` (`buildMemoryFloorMB`, internal/api) before
any backup, stop or boot.

The 2026-11-28 post-fix re-runs refined that picture. This host has no swap
at all and a ~1.8 G resident baseline (OpenCode, docker, system), so scenario
8's 4 G agent-sandbox — whose guest home grows to gigabytes of opencode data —
plus the tar streams of `reset(backupFirst)` and `restore-home` (dirty page
cache, invisible to per-process RSS) exhaust `MemAvailable` mid-job: three
consecutive runs died in that phase with journald result `oom-kill` under a
2 s RSS/avail sampler (host evidence at `/tmp/opencode/e2e-sampler2.log`,
`avail` 6048→79 MB in 90 s, then 3559→34 MB in the restore phase). Boot-time
budget checks cannot see streaming-cache pressure that lands after the VM is
up; recorded as a Plan C production finding (per-VM overhead allowance in the
budget, and host-sizing guidance: the 4 G preset wants a ≥10 G host with no
swap).
