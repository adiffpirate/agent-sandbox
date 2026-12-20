/* assistant.js — the #/s/<id>/assistant stage (Task 3.2, plan §1.8).

   The same-tab destination behind every "Open assistant" anchor: the
   router hands this view (ctx, params) like any other, and the shell is
   already in autohide mode (data-shell="assistant": topbar/footer hidden,
   the sidebar an overlay drawer, main a full-viewport stage). What lives
   here:

   - A full-bleed <iframe> of the agent's web UI at
     http://<location.hostname>:<agentWebPort>/ — the port comes from
     ctx.state (the live GET /api/state DTO), never from a daemon-reported
     hostname, and the host is the one the browser already uses for the
     panel. The frame's sandbox attribute carries the exact token list
     below, and the referrer policy is same-origin. The panel NEVER reads
     or writes the frame's DOM and never messages it: all homebase→agent
     interaction is URL/navigation only (air-gap rule).
   - Honest non-iframe states: a sandbox that is missing, stopped, or has
     no agent web port yet gets a centered Homebase card with the reason
     and a way back — never a broken iframe. The STOPPED card additionally
     carries the shared Start door (interim MIN-1/D-4: the card names
     "Start it to open the assistant", so it offers it — the page header's
     handler shape, paired with the Back link).
   - The floating dock (Task 5): the Homebase pill — the only door to
     navigation while the topbar is hidden — plus, when this route's sandbox
     resolves, the gear that opens the FULL sandbox settings panel over the
     assistant. The pill toggles the shell's ONE drawer — shell.js owns the
     state, the backdrop, focus, Escape, and the aria-expanded sync on every
     [aria-controls="sidebar"] node (the pill included). The gear closes the
     drawer and opens the panel owned by js/views/sandboxpanel.js (the
     shared sandbox page renderer in embedded mode, inside an openOverlay
     sheet); this view only opens it and closes it on teardown or when its
     sandbox goes missing.
   - Reconciliation: the router's ctx.setState dispatches "asb:state" on
     every live-state refresh; this view re-resolves its sandbox and
     re-renders ONLY when the classification changed — a still-running
     frame is never reloaded underneath the user, and a sandbox that
     disappears or stops swaps in the matching card. An open settings panel
     is left alone by classification changes (the dock/stage re-render
     behind it); it closes only when its sandbox becomes MISSING, and then
     BEFORE the re-render, with no focus restore. No polling here — the ONE
     exception is the stopped card's Start door (interim MIN-1): the job it
     starts is followed over api.js's jobEventSource to its terminal frame so
     the card converges (started → frame; failed → re-armed door).

   Cleanup contract (plan decision 2): renderAssistant is SYNC and returns
   its cleanup directly; the router runs it before the next view. Cleanup
   is idempotent: it closes the settings panel (no focus restore — the
   route is going away), removes the state listener, closes the drawer
   (focus returns to the pill while it still exists), stops the frame
   (about:blank, then the node), and removes the dock.

   XSS house rule: el()/textContent/attribute setters only — the sandbox
   name (a server string) enters the frame title through a property
   setter, and the hash-borne id is encodeURIComponent-bound in every
   back link.
*/

import { el, clear, svgIcon, toast } from "/js/ui.js";
import { getState, startJob, jobEventSource, ApiError } from "/js/api.js";
import { openSandboxSettingsPanel } from "/js/views/sandboxpanel.js";
import { closeDrawer, toggleDrawer } from "/js/shell.js";

/* The exact iframe sandbox token list (plan §1.8): the agent UI may run
   scripts and forms within its own origin and open downloads, popups, and
   modals — but the top-navigation token is deliberately ABSENT (the panel
   must never be navigated away by the framed agent), and no pointer-lock
   or device-capture token is granted. Adding a token here is a security
   review event (the static pin lives in assistant_contract_test.go). */
const FRAME_SANDBOX = "allow-same-origin allow-scripts allow-forms allow-popups allow-downloads allow-modals";

/* The agent's web origin, built from the URL the BROWSER already uses.
   IPv6-safe: location.hostname can be a bare IPv6 literal, so naive
   string concatenation would produce an invalid host — URL parsing plus
   port assignment serializes the brackets correctly (http://[::1]:31000/).
   The port is the sandbox's published agent web port from the DTO; the
   hostname is never daemon-reported. */
export function assistantOrigin(port) {
  const url = new URL(location.href);
  url.protocol = "http:";
  url.port = String(port);
  url.pathname = "/";
  url.search = "";
  url.hash = "";
  return url.origin + "/";
}

export function renderAssistant(ctx, params) {
  const view = document.getElementById("view");
  clear(view);

  let alive = true; // route-epoch guard: late events die with the view
  let kind = null; // the last rendered classification (reconcile compares)
  let frame = null; // the framed agent node (null in state-card mode)
  let veil = null; // its loading veil (null once loaded or not framed)
  let dock = null; // the floating dock (pill + conditional gear)
  let pill = null; // the floating Homebase button (always present in the dock)
  let gear = null; // the settings gear (null when the sandbox is missing)
  let panel = null; // the open sandbox settings panel handle (or null)
  let onLoad = null; // the frame's load listener (removed on teardown)
  const sources = []; // live job streams the Start door follows (interim MIN-1)

  function resolveSandbox() {
    const list = (ctx.state && ctx.state.sandboxes) || [];
    for (const sb of list) {
      if (sb.id === params.id) return sb;
    }
    return null;
  }

  /* The honest classification the view renders: missing -> not in state;
     stopped -> not running; noport -> running but no agent web port yet;
     frame -> everything the iframe can show. */
  function kindFor(sb) {
    if (!sb) return "missing";
    if (sb.status !== "on") return "stopped";
    if (!sb.agentWebPort) return "noport";
    return "frame";
  }

  function currentKind() {
    return kindFor(resolveSandbox());
  }

  // The live job this sandbox owns, if any (interim MIN-1): the state card's
  // Start door reads the same gate the page header does — a job in flight
  // means the server would 409 a second one, so the door stays disabled.
  function activeJobFor(id) {
    const jobs = (ctx.state && ctx.state.jobs) || [];
    for (const j of jobs) {
      if (j.sandboxId === id) return j;
    }
    return null;
  }

  /* The shared Start door's tail (interim MIN-1/D-4): the stopped page
     header's handler shape in card form — POST the start job, disable while
     the request is in flight, the server's own refusal sentence in a toast,
     then a re-read. This route owns no poller of its own, so the job the
     door starts is followed over SSE to its terminal frame: started → the
     classification flips and reconcile swaps the card for the frame; failed
     → the toast carries the server's sentence and the door re-arms (the
     card is still stopped). EventSource reconnects on its own and Subscribe
     replays the latest snapshot, so a dropped stream cannot strand it. */
  async function startSandbox(button) {
    button.disabled = true;
    try {
      const job = await startJob("/api/sandboxes/" + encodeURIComponent(params.id) + "/start");
      if (!alive) return;
      refreshState();
      followStartJob(job, button);
    } catch (err) {
      toast(err instanceof ApiError ? err.message : "Could not reach the server.");
      refreshState();
      button.disabled = false; // a refusal (the 409 included) stays retryable
    }
  }

  // One re-read of the live state: ctx.setState dispatches "asb:state", the
  // reconcile below swaps the card the moment the box starts.
  async function refreshState() {
    try {
      const st = await getState();
      if (!alive) return;
      ctx.setState(st);
    } catch {
      // Unreachable: the door keeps the truth it has; the next interaction
      // (or the next state dispatch) converges.
    }
  }

  function followStartJob(job, button) {
    const es = jobEventSource(job.id);
    sources.push(es);
    es.onmessage = (event) => {
      if (!alive) return;
      let snap;
      try {
        snap = JSON.parse(event.data);
      } catch {
        return; // never act on a frame we cannot read
      }
      if (snap.status && snap.status !== "running") {
        es.close();
        refreshState();
        if (snap.status === "error") {
          toast(snap.error || "The server reported an error while starting this sandbox.");
          // The box is still stopped: re-arm the door on the node this
          // click created (a re-render would have rebuilt it disabled
          // against the job, which is gone by now).
          if (button.isConnected) button.disabled = false;
        }
      }
    };
  }

  /* Stop the framed agent before its node goes: about:blank first kills
     any in-flight streams, then the listener and the node itself. Safe to
     call with no frame mounted. */
  function stopFrame() {
    if (frame) {
      if (onLoad) frame.removeEventListener("load", onLoad);
      onLoad = null;
      frame.src = "about:blank";
      frame.remove();
      frame = null;
    }
    veil = null;
  }

  /* The copy table: exact sentences and back links per state (copy
     contract — pinned statically here and in the browser suite once
     Task 4.2's fake-agent scenario lands). */
  function copyFor(state) {
    if (state === "missing") {
      return {
        reason: "That sandbox was not found.",
        backLabel: "Back to sandboxes",
        backHref: "#/",
      };
    }
    if (state === "stopped") {
      return {
        reason: "This sandbox is not running. Start it to open the assistant.",
        backLabel: "Back to sandbox",
        backHref: "#/s/" + encodeURIComponent(params.id),
      };
    }
    return {
      reason: "This sandbox has no assistant web address yet. Try again after restarting it.",
      backLabel: "Back to sandbox",
      backHref: "#/s/" + encodeURIComponent(params.id),
    };
  }

  /* The honest non-iframe states: one centered card with the reason and
     one way back. Never a broken iframe (plan §1.8). Task 12 (audit m5):
     the card NAMES the sandbox when it resolves — the autohidden shell
     hides the sidebar, so an operator with two boxes could not tell which
     sandbox the card means — and carries a subtle status glyph from the
     existing inline sprite (a missing sandbox has no name to show; the
     warning glyph stands in). Every pinned sentence/label/href/heading
     below stays verbatim: the polish reorganizes the card AROUND the
     pins, never over them. */
  function stateCard(state) {
    const copy = copyFor(state);
    const sb = resolveSandbox();
    const stage = el("div", "assistant-stage");
    const box = el("div", "assistant-state");
    const card = el("section", "card assistant-state-card");
    const tile = el("div", "icon-tile assistant-state-icon");
    tile.setAttribute("aria-hidden", "true"); // decorative: the heading + reason carry the meaning
    tile.appendChild(svgIcon(state === "missing" ? "warning" : "cpu"));
    card.appendChild(tile);
    card.appendChild(el("h1", null, "Assistant"));
    if (sb && sb.name) {
      card.appendChild(el("p", "assistant-state-name", sb.name));
    }
    card.appendChild(el("p", "assistant-state-reason", copy.reason));
    const back = el("a", "btn btn-outline", copy.backLabel);
    back.href = copy.backHref;
    if (state === "stopped") {
      // Interim MIN-1/D-4: the card NAMES "Start it to open the assistant",
      // so it now carries the shared Start door (the stopped page header's
      // verb: same handler shape — POST the start job, disabled in flight,
      // the refusal in a toast, a re-read that converges) paired with the
      // Back link in one centered row. The reason sentence stays verbatim;
      // the missing/noport cards keep their single way back (nothing to
      // start there).
      const row = el("div", "assistant-state-actions");
      const start = el("button", "btn btn-primary", "Start");
      start.type = "button";
      start.disabled = !!activeJobFor(params.id);
      start.title = "Starts the sandbox.";
      start.addEventListener("click", () => startSandbox(start));
      row.appendChild(start);
      row.appendChild(back);
      card.appendChild(row);
    } else {
      card.appendChild(back);
    }
    box.appendChild(card);
    stage.appendChild(box);
    return stage;
  }

  /* The full-bleed frame stage: the iframe plus its loading veil. The
     veil covers the frame until the first load event (the view removes it
     then); the frame itself is styled by the agent UI, never by us (no
     DOM crossing — air-gap rule). */
  function frameStage(sb) {
    const stage = el("div", "assistant-stage");
    stage.setAttribute("aria-busy", "true");
    const iframe = document.createElement("iframe");
    iframe.id = "assistant-frame";
    iframe.className = "assistant-frame";
    iframe.title = "Assistant \u2014 " + (sb.name || "Sandbox");
    iframe.setAttribute("sandbox", FRAME_SANDBOX);
    iframe.setAttribute("referrerpolicy", "same-origin");
    // No feature-policy attribute is set on the frame (Phase 0 default:
    // none) — the sandbox tokens above are the whole grant.
    onLoad = () => {
      iframe.dataset.loaded = "true";
      stage.setAttribute("aria-busy", "false");
      if (veil) {
        veil.remove();
        veil = null;
      }
    };
    // The listener rides BEFORE src: a cached document can fire load
    // before the next statement runs.
    iframe.addEventListener("load", onLoad);
    iframe.src = assistantOrigin(sb.agentWebPort);
    const loadingVeil = el("div", "assistant-veil", "Loading assistant\u2026");
    loadingVeil.setAttribute("role", "status");
    stage.appendChild(iframe);
    stage.appendChild(loadingVeil);
    frame = iframe;
    veil = loadingVeil;
    return stage;
  }

  /* The floating Homebase pill — rendered in BOTH modes (the topbar is
     hidden, so even the state cards need this door to navigation), inside
     the dock. aria-expanded is shell.js's to sync (it walks every
     [aria-controls="sidebar"] node); this view only toggles. */
  function renderPill() {
    pill = el("button", "homebase-pill");
    pill.id = "homebase-pill";
    pill.type = "button";
    pill.setAttribute("aria-controls", "sidebar");
    pill.setAttribute("aria-expanded", "false");
    pill.setAttribute("aria-label", "Open Homebase menu");
    const mark = el("span", "wordmark-mark", "◆");
    mark.setAttribute("aria-hidden", "true");
    pill.appendChild(mark);
    pill.appendChild(document.createTextNode("Homebase"));
    pill.addEventListener("click", () => toggleDrawer());
    dock.appendChild(pill);
  }

  /* The settings gear (Task 5): opens the FULL sandbox settings panel over
     the assistant route (js/views/sandboxpanel.js owns the dialog; the
     panel syncs this gear's aria-expanded). Rendered ONLY when this
     route's sandbox resolves — a missing sandbox has no settings to open. */
  function renderGear() {
    gear = el("button", "homebase-gear");
    gear.id = "sandbox-settings-button";
    gear.type = "button";
    gear.setAttribute("aria-label", "Open sandbox settings");
    gear.setAttribute("aria-haspopup", "dialog");
    gear.setAttribute("aria-controls", "sandbox-settings-panel");
    gear.setAttribute("aria-expanded", "false");
    // The hover tooltip makes the gear's purpose unmistakable for pointer
    // users too; aria-label remains the accessible name (Task 12).
    gear.title = "Sandbox settings";
    // The dock re-renders on live-state changes while the panel can stay
    // open (a panel verb stopped/restarted the sandbox — Review Focus #3):
    // a rebuilt gear must announce the panel that is already open, or the
    // honest aria-expanded contract would silently drift until the next
    // close.
    if (panel && panel.isOpen()) gear.setAttribute("aria-expanded", "true");
    gear.appendChild(svgIcon("gear"));
    gear.addEventListener("click", () => {
      // One overlay at a time: the drawer never rides the panel. The opener
      // is the fallback focus target — the panel resolves the CURRENT gear
      // at close (the dock re-renders on live state).
      closeDrawer();
      panel = openSandboxSettingsPanel(ctx, params.id, { opener: gear });
    });
    dock.appendChild(gear);
  }

  /* The floating dock: the pill plus the conditional gear, rendered in
     BOTH modes and appended BEFORE the stage in renderAll (the iframe
     Tab-trap ordering, pinned in a11y_polish_test.go). */
  function renderDock() {
    dock = el("div", "assistant-dock");
    renderPill();
    if (resolveSandbox()) {
      renderGear();
    }
    view.appendChild(dock);
  }

  function renderAll() {
    clear(view);
    stopFrame(); // a re-render never leaves a stale frame's streams behind
    // A re-render rebuilds every door from the live state, so the previous
    // render's job followers die here (the new card recomputes its own
    // disabled gate from ctx.state.jobs — the dashboard's one-render rule).
    for (const es of sources) es.close();
    sources.length = 0;
    kind = currentKind();
    // Tab order follows DOM order, and the dock must precede the frame:
    // a focused iframe traps Tab inside its own document, so anything
    // appended after the frame stage would be keyboard-stranded behind
    // it. The dock keeps its floating position via z-index (46), so the
    // DOM order costs nothing visually; the state cards and cleanup are
    // unchanged.
    renderDock(); // always present in assistant mode
    if (kind === "frame") {
      view.appendChild(frameStage(resolveSandbox()));
    } else {
      view.appendChild(stateCard(kind));
    }
  }

  /* Reconcile against live state (the router's ctx.setState dispatches
     "asb:state" whenever a refresh lands): re-resolve the sandbox and
     re-render ONLY when the classification changed — a still-running
     frame is never reloaded on a mere re-render. If the sandbox
     disappears or stops, the matching card replaces the frame. An open
     settings panel is left alone by classification changes (the dock and
     stage re-render behind it); it closes ONLY when its sandbox becomes
     MISSING — and then BEFORE renderAll, with no focus restore, because
     the gear it would return focus to is about to be replaced. */
  function reconcile() {
    if (!alive) return;
    if (currentKind() === kind) return;
    if (!resolveSandbox() && panel) {
      panel.close(false);
      panel = null;
    }
    renderAll();
  }

  function cleanup() {
    if (!alive) return; // idempotent by contract
    alive = false;
    window.removeEventListener("asb:state", reconcile);
    // Close the settings panel FIRST, before the dock it lives in goes:
    // its close runs the page cleanup exactly once, drops #app inert, and
    // suppresses the focus restore (the route is going away anyway).
    if (panel) {
      panel.close(false);
      panel = null;
    }
    // Close the drawer while the pill it returns focus to still exists
    // (shell.js moves focus back to the opener on close).
    closeDrawer();
    stopFrame();
    // The Start door's job followers die with the route (cleanup contract).
    for (const es of sources) es.close();
    sources.length = 0;
    if (dock) {
      dock.remove();
      dock = null;
    }
    pill = null;
    gear = null;
    frame = null;
    veil = null;
    onLoad = null;
  }

  window.addEventListener("asb:state", reconcile);
  renderAll();
  return cleanup;
}
