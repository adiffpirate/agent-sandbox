/* dashboard.js — the #/ console grid (Plan C Task 3).

   Layout: mockup dashboard-layout.html choice A ("Console grid") with
   choice C's borrowed trick — a running card's Open assistant button is
   oversized and filled (the one filled accent per screen); Start on stopped
   cards stays outline. A dashed "+ New sandbox" ghost tile closes the grid.
   Stop is deliberately NOT here: the sandbox page owns it (mockup inventory).

   State flow (plan decision 2): the router hands this view the live
   GET /api/state DTO in ctx.state. Job truth rides in state.jobs (running
   jobs only): a job with a sandboxId attaches to that card as an activity
   chip followed over SSE (jobEventSource); a job with an EMPTY sandboxId is
   server-wide (kind build/pull) — it gets an honest strip above the grid
   instead, because it blocks every start/stop with a 409 and the strip says
   so (Plan B carry-in (b)). After a job ends we re-read state; while ANY
   job runs a 5s poll re-reads it too (belt for dropped SSE frames). The
   returned cleanup closes every EventSource and clears the poll timer.

   Reload resilience follows from all of this: navigate away mid-start and
   back, or reload the page — cards re-attach to their jobs purely from
   state.jobs. The panel remembers nothing client-side beyond live SSE
   handles.
*/

import { getState, startJob, jobEventSource, ApiError } from "/js/api.js";
import { el, clear, toast } from "/js/ui.js";

/* job kind -> household words (the API's machine kinds, translated). */
const CARD_WORDS = {
  create: "Setting up",
  start: "Starting",
  stop: "Stopping",
  restart: "Restarting",
  reset: "Resetting",
  delete: "Deleting",
  "rotate-password": "Changing the password",
  restore: "Restoring",
};
const SERVER_WORDS = {
  pull: "pulling a Docker image",
  build: "rebuilding the system image",
  "update-check": "checking for updates",
  "update-install": "installing an update",
};

function cardWord(kind) {
  return CARD_WORDS[kind] || SERVER_WORDS[kind] || "Working";
}

export function renderDashboard(ctx) {
  const view = document.getElementById("view");
  clear(view);

  let alive = true; // route-epoch guard: late arrivals die with the view
  const followers = new Map(); // jobId -> { es, chip } live SSE handles (deduped)
  const failures = new Map(); // sandboxId -> server error sentence shown on the card
  let pollTimer = null;

  function cleanup() {
    alive = false;
    if (pollTimer) {
      clearTimeout(pollTimer);
      pollTimer = null;
    }
    for (const rec of followers.values()) rec.es.close();
    followers.clear();
  }

  // One re-read of state, then a full re-render: the single source of truth
  // after any job event, any 409 surfacing, or the 5s belt.
  async function refresh() {
    if (!alive) return;
    try {
      const state = await getState();
      if (!alive) return;
      ctx.setState(state); // keeps the header and the next route render honest
      render(state);
    } catch {
      // 401 already swapped the shell to sign-in (asb:unauthorized); other
      // errors: the next poll — or the next navigation — tries again.
    }
  }

  // Finish a job that ended in error or done: a failure keeps the server's
  // reason visible on the card and in a toast (GET /api/state lists RUNNING
  // jobs only, so a fast failure — the memory budget refuses in milliseconds
  // — would otherwise vanish between the POST and the next state read).
  function finishJob(job, snap) {
    if (!alive) return;
    if (snap.status === "error") {
      const msg = snap.error || "The server reported an error while working on this sandbox.";
      if (job.sandboxId) failures.set(job.sandboxId, msg);
      toast(msg);
    } else if (job.sandboxId) {
      failures.delete(job.sandboxId);
    }
    refresh();
  }

  function paintChip(kind, snap, chipNode) {
    if (!chipNode || !chipNode.isConnected) return;
    const step = snap && snap.steps && snap.steps.length
      ? snap.steps[snap.steps.length - 1]
      : "";
    chipNode.textContent = cardWord(kind) + (step ? " \u00b7 " + step : "\u2026");
  }

  // Follow one job over SSE, updating a chip's text from the latest step.
  // Followers are keyed by job id so a re-render (or a click that already
  // followed the POST's returned snapshot) never stacks duplicate streams;
  // the latest snapshot is replayed onto a freshly rendered chip so it never
  // waits for the next update.
  // On a terminal status the stream is closed and state is re-read, so the
  // grid re-renders from the server's truth, not from SSE leftovers.
  function follow(job, chipNode) {
    if (!job || !job.id) return;
    const existing = followers.get(job.id);
    if (existing) {
      if (chipNode && chipNode.isConnected) {
        existing.chip = chipNode;
        paintChip(job.kind, existing.snap, chipNode);
      }
      return;
    }
    // The job may already have finished before the POST response landed:
    // handle that terminal snapshot directly instead of waiting on a stream.
    if (job.status && job.status !== "running") {
      finishJob(job, job);
      return;
    }
    const rec = { es: jobEventSource(job.id), chip: chipNode || null, snap: job };
    followers.set(job.id, rec);
    paintChip(job.kind, job, rec.chip);
    rec.es.onmessage = (event) => {
      if (!alive) return;
      let snap;
      try {
        snap = JSON.parse(event.data);
      } catch {
        return; // never act on a frame we cannot read
      }
      rec.snap = snap;
      paintChip(job.kind, snap, rec.chip);
      if (snap.status && snap.status !== "running") {
        rec.es.close();
        followers.delete(job.id);
        finishJob(job, snap);
      }
    };
    // es.onerror is deliberately unwired: EventSource reconnects on its own,
    // Subscribe replays the latest snapshot on (re)subscribe, and the 5s
    // poll is the belt if the stream never comes back.
  }

  function sandboxCard(sb, job) {
    const running = sb.status === "on";
    // Task 3.3: the card carries its running state as a class so the CSS
    // can hang the healthy-green edge cue off the same truth the dot reads.
    const card = el("section", "card card-dash" + (running ? " is-running" : ""));
    // Task 3's deferred link, taken up by Task 5: the name is the way into
    // the sandbox page (chevron marks it); the action buttons keep their own
    // click targets, so nothing else on the card navigates.
    const title = el("h2", "card-title");
    const nameLink = el("a", "dash-name", sb.name + " \u203a");
    nameLink.href = "#/s/" + encodeURIComponent(sb.id);
    title.appendChild(nameLink);
    card.appendChild(title);

    // Status reads as a colour dot plus one clean word — no mono mini-label,
    // no dot-joined meta string (the dated tell this redesign removes). Which
    // assistant a box runs is stated on the sandbox page, not crowding here.
    const meta = el("div", "dash-meta" + (running ? " is-running" : ""));
    meta.appendChild(el("span", "status-dot " + (running ? "is-live" : "is-stopped")));
    meta.appendChild(el("span", null, running ? "Running" : "Stopped"));
    card.appendChild(meta);

    if (job) {
      // Busy: no action affordances — a second action mid-job gets a 409
      // anyway, and the chip says what is already going on.
      const chip = el("div", "dash-job", cardWord(job.kind) + "\u2026");
      card.appendChild(chip);
      follow(job, chip);
    } else if (running && sb.agentWebPort) {
      // Choice C's oversized Open — now a SAME-TAB hash route (Task 3.2):
      // #/s/<id>/assistant renders js/views/assistant.js through the hash
      // router in place, no new tab and no reload. The frame inside that
      // route is the only consumer of the agent web port, and it builds
      // its URL from the HOST THE BROWSER ALREADY USES for the panel (the
      // same machine on the LAN), never from a daemon-reported address.
      const open = el("a", "btn btn-primary btn-open", "Open assistant");
      open.href = "#/s/" + encodeURIComponent(sb.id) + "/assistant";
      card.appendChild(open);
    } else if (!running) {
      // The stopped card's one obvious action: full-width outline Start,
      // pinned to the card floor like the running card's Open (Task 9).
      const start = el("button", "btn btn-outline btn-start", "Start");
      start.type = "button";
      start.addEventListener("click", async () => {
        start.disabled = true;
        failures.delete(sb.id);
        try {
          const job = await startJob("/api/sandboxes/" + encodeURIComponent(sb.id) + "/start");
          if (!alive) return;
          follow(job, null); // a fast failure must not vanish before refresh sees it
          refresh(); // state.jobs now carries the job: the card re-renders attached
        } catch (err) {
          // The server's honest sentence, verbatim (409: "A job is already
          // running for this sandbox. Wait for it to finish.").
          const msg = err instanceof ApiError ? err.message : "Could not reach the server.";
          failures.set(sb.id, msg);
          toast(msg);
          start.disabled = false;
          // Show it immediately even if the converging re-read fails too;
          // the re-render replaces this node with the same failure line.
          const stale = card.querySelector(".error-line");
          if (stale) stale.remove();
          card.appendChild(el("p", "error-line", msg));
          // A refusal means this view's picture is stale (another tab owns
          // the job, or a server-wide job appeared): re-read state so the
          // card converges on the truth.
          refresh();
        }
      });
      card.appendChild(start);
      if (failures.has(sb.id)) {
        const line = el("p", "error-line", failures.get(sb.id));
        line.setAttribute("role", "alert");
        card.appendChild(line);
      }
    }
    return card;
  }

  function render(state) {
    if (!alive) return;
    clear(view);
    // Followers outlive a render on purpose: the card nodes change, but a
    // started job's stream must keep listening until its terminal frame.
    // render() re-attaches each live job's chip via follow() (deduped by id).
    if (pollTimer) {
      clearTimeout(pollTimer);
      pollTimer = null;
    }

    // The page's one heading: welcoming, honest, no tagline (spec copy rule).
    view.appendChild(el("h1", "page-title", "Your sandboxes"));

    const jobs = state.jobs || [];

    // Server-wide jobs (empty sandboxId) are not card business.
    for (const job of jobs) {
      if (job.sandboxId) continue;
      const strip = el("div", "job-strip");
      strip.appendChild(el("p", null,
        "The server is busy: " + (SERVER_WORDS[job.kind] || cardWord(job.kind)) + "\u2026"));
      strip.appendChild(el("p", "panel-note",
        "Sandboxes cannot start or stop until it finishes."));
      view.appendChild(strip);
      follow(job, null); // its end triggers a refresh through the follow-through
    }

    const sandboxes = state.sandboxes || [];
    if (!sandboxes.length) {
      // Empty screens invite action (spec copy rule): one honest line and
      // one big dashed tile — no pitch, no feature tour.
      view.appendChild(el("p", "panel-note empty-note", "No sandboxes yet."));
      // A fresh server has no system image to run a sandbox from — the one
      // place a family member stalls. Orient them at System Settings, only
      // when the server truth says the image is genuinely absent
      // (state.golden), and make "System Settings" a link so the sentence
      // that names the fix leads there.
      if (!(state.golden && state.golden.present)) {
        const hint = el("p", "panel-note empty-hint");
        hint.appendChild(document.createTextNode(
          "The server has no system image yet — build one in "));
        const settings = el("a", null, "System Settings");
        settings.href = "#/server";
        hint.appendChild(settings);
        hint.appendChild(document.createTextNode(" first."));
        view.appendChild(hint);
      }
    }

    const grid = el("div", "grid");
    for (const sb of sandboxes) {
      grid.appendChild(sandboxCard(sb, jobs.find((j) => j.sandboxId === sb.id)));
    }
    const ghost = el("button", "card card-dash dash-ghost", "+ New sandbox");
    ghost.type = "button";
    // The create wizard lives in the overlay (app.js); dashboard.js can't
    // import it (cycle), so the tile rings a bell the shell listens for.
    ghost.addEventListener("click", () => {
      window.dispatchEvent(new CustomEvent("asb:create-sandbox"));
    });
    grid.appendChild(ghost);
    view.appendChild(grid);

    if (jobs.length) pollTimer = setTimeout(refresh, 5000); // the belt
  }

  render(ctx.state || { sandboxes: [], jobs: [] });
  return cleanup;
}
