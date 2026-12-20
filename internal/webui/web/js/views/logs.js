/* logs.js — the activity/log tails at #/s/<id>/logs (Plan C Task 6).

   Routing: like files.js, the sandbox route carries the /logs sub-hash to
   renderSandbox, which dispatches here with params = {id, sub}.

   API facts (internal/api/logs_routes.go, consumed only):
   GET /api/sandboxes/{id}/logs → {logs:[{name,text}]} in the FIXED API
   order (boot, proxy, registry, fs, net); logs that are missing or empty
   are omitted by the server, so the tab list only ever shows what exists.
   Each text is the file's last 64 KiB, UTF-8-sanitized and run through
   jobs.Redact — still untrusted bytes, so they enter the DOM through
   textContent only (XSS house rule; Task 10 pins it).

   Household labels (describe-only per the copy rules: they name which
   part writes the file, nothing more):
     boot → "System startup"     proxy → "Web proxy"
     registry → "Docker registry" fs → "Shared folder"
     net → "Model proxy"
   The raw server name stays visible-but-quiet in the block caption (and
   in each tab's title attr) for support parity. A name the map does not
   know is shown as-is — an honest fallback, never a guess.

   Refresh: a manual button plus a 10s auto-refresh ONLY while the view is
   mounted — the setInterval is created inside this view and cleared in
   the returned cleanup hook (the app.js cleanup contract; navigation runs
   cleanupView before any next render). Scroll bookkeeping: the tail block
   sits at its bottom on load and whenever the operator was already at the
   bottom; if they scrolled up to read, their position survives the
   auto-refresh.

   A 404 (sandbox gone — deleted from another tab, or a bad deep link)
   renders the server's honest sentence plus a back link and stops the
   timer: a dead sandbox has no new lines to poll for.
*/

import { apiFetch, ApiError } from "/js/api.js";
import { el, clear } from "/js/ui.js";

const AUTO_REFRESH_MS = 10000;

// Fixed household label map (implementer choice, honest descriptions of
// the source; the API order itself comes from the server, never sorted).
const LOG_LABELS = {
  boot: "System startup",
  proxy: "Web proxy",
  registry: "Docker registry",
  fs: "Shared folder",
  net: "Model proxy",
};

function logLabel(name) {
  return LOG_LABELS[name] || name;
}

function isAtBottom(node) {
  return node.scrollHeight - node.scrollTop - node.clientHeight < 24;
}

export function renderLogs(ctx, params) {
  const view = document.getElementById("view");
  clear(view);

  const encId = encodeURIComponent(params.id);
  const base = "/api/sandboxes/" + encId;

  let alive = true; // route-epoch guard: late arrivals die with the view
  let logs = null; // last {name,text}[] in the server's order
  let errorLine = ""; // honest sentence when the logs GET refused
  let selected = ""; // raw name of the shown log (survives refreshes by name)
  let timer = null; // the 10s auto-refresh, while mounted
  let block = null; // the current tail block (scroll bookkeeping across renders)

  function cleanup() {
    alive = false;
    if (timer) {
      clearInterval(timer);
      timer = null;
    }
  }

  async function load() {
    try {
      const data = await apiFetch(base + "/logs");
      if (!alive) return;
      logs = (data && data.logs) || [];
      errorLine = "";
      // Keep the operator's tab if it still exists; else follow the
      // server's order to the first entry.
      if (!logs.some((entry) => entry.name === selected)) {
        selected = logs.length ? logs[0].name : "";
      }
      render();
    } catch (err) {
      if (!alive) return;
      errorLine = err instanceof ApiError ? err.message : "Could not reach the server.";
      render();
      if (err instanceof ApiError && err.status === 404 && timer) {
        clearInterval(timer); // sandbox gone: stop polling it
        timer = null;
      }
    }
  }

  function render() {
    if (!alive) return;
    // Scroll truth BEFORE tearing down the old block (detached nodes stop
    // measuring), then restore it on the new one.
    const atBottom = block ? isAtBottom(block) : true;
    const prevTop = block ? block.scrollTop : 0;
    const firstPaint = block === null;

    clear(view);
    block = null;

    // Header: ← back to the sandbox page · "Activity & logs" · quiet Files
    // sibling + the manual Refresh (no filled accent on this screen).
    const head = el("div", "sb-head");
    const back = el("a", "back-link", "\u2190");
    back.href = "#/s/" + encId;
    back.setAttribute("aria-label", "Back to the sandbox page");
    head.appendChild(back);
    head.appendChild(el("h1", "sb-name", "Activity & logs"));
    // m10: the sibling Files link rides the header band's right cluster
    // (with Refresh) instead of floating on its own row above the tabs.
    const side = el("div", "sb-side sb-side-group");
    const filesLink = el("a", "btn btn-outline", "Files");
    filesLink.href = "#/s/" + encId + "/files";
    side.appendChild(filesLink);
    const refresh = el("button", "btn btn-outline", "Refresh");
    refresh.type = "button";
    refresh.addEventListener("click", load);
    side.appendChild(refresh);
    head.appendChild(side);
    view.appendChild(head);

    if (errorLine) {
      // Honest line + back affordance (the sandbox-page pattern).
      view.appendChild(el("p", "error-line", errorLine));
      const home = el("a", "btn btn-outline", "Back to dashboard");
      home.href = "#/";
      view.appendChild(home);
      return;
    }

    if (!logs) {
      view.appendChild(el("p", "panel-note", "Reading the logs\u2026"));
      return;
    }

    if (!logs.length) {
      view.appendChild(el("p", "panel-note", "Nothing logged yet."));
      return;
    }

    // Tabs in the server's fixed order; the raw name rides in title attr.
    const tabs = el("div", "log-tabs");
    for (const entry of logs) {
      const tab = el("button", "log-tab" + (entry.name === selected ? " is-active" : ""),
        logLabel(entry.name));
      tab.type = "button";
      tab.title = entry.name;
      tab.addEventListener("click", () => {
        if (selected === entry.name) return;
        selected = entry.name;
        block = null; // a freshly chosen log starts at its tail
        render();
      });
      tabs.appendChild(tab);
    }
    view.appendChild(tabs);

    const shown = logs.find((entry) => entry.name === selected);
    if (shown) {
      // Support parity (final-review m6 + A-MIN-5): the source is a QUIET
      // caption sentence in the same household label as the tab ("Source:
      // System startup"); the raw server name stays in the tab's title attr.
      view.appendChild(el("div", "log-caption", "Source: " + logLabel(shown.name)));
      block = el("div", "log-block logs-tail");
      block.textContent = shown.text; // sanitized-but-untrusted: textContent only
      view.appendChild(block);
      block.scrollTop = firstPaint || atBottom ? block.scrollHeight : prevTop;
    }
  }

  // First paint, then the server truth; the 10s auto lives exactly as long
  // as this view does (cleanup clears it).
  render();
  load();
  timer = setInterval(load, AUTO_REFRESH_MS);
  return cleanup;
}
