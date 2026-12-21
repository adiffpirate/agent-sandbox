/* monitor.js — the #/monitoring page: server health at a glance, host and
   per-sandbox history charts, range selection, and the retention control.
   Polls GET /api/monitor every 10s and updates numbers/charts in place so a
   poll never clobbers the retention select, a typed custom value, or a
   focused control. All rendering goes through el()/textContent. */

import { apiFetch, ApiError } from "/js/api.js";
import { el, clear } from "/js/ui.js";
import { lineChart } from "/js/charts.js";
import { formatBytes, formatPercent, formatLoad } from "/js/format.js";

const RANGES = [
  { key: "1h", label: "1 hour" },
  { key: "24h", label: "24 hours" },
  { key: "7d", label: "7 days" },
  { key: "30d", label: "30 days" },
  { key: "all", label: "All" },
];

const HEALTH_WORDS = {
  ok: "Healthy",
  warning: "Needs attention",
  critical: "Critical",
  unknown: "Waiting",
};

function valueBox(label) {
  const box = el("div", "monitor-value");
  box.appendChild(el("span", "monitor-value-label", label));
  const num = el("span", "monitor-value-number", "\u2014");
  box.appendChild(num);
  return { box, num };
}

function chartSlot(caption) {
  const wrap = el("div", "monitor-chart");
  wrap.appendChild(el("div", "monitor-chart-caption", caption));
  const body = el("div", "monitor-chart-body");
  wrap.appendChild(body);
  return { wrap, body };
}

function mountChart(slot, chart) {
  clear(slot.body);
  slot.body.appendChild(chart);
}

function diskFreeText(host) {
  if (host && typeof host.diskTotalBytes === "number" && host.diskTotalBytes > 0 && typeof host.diskFreeBytes === "number") {
    return Math.round((host.diskFreeBytes / host.diskTotalBytes) * 100) + "% disk free";
  }
  return "\u2014 disk free";
}

export function renderMonitor(ctx) {
  const view = document.getElementById("view");
  clear(view);

  let alive = true;
  let windowKey = "24h";
  let data = null;
  let settings = null;
  let pollTimer = null;
  let seq = 0;

  function cleanup() {
    alive = false;
    if (pollTimer) {
      clearTimeout(pollTimer);
      pollTimer = null;
    }
  }

  const layout = el("div", "monitor-layout");
  view.appendChild(layout);
  layout.appendChild(el("h1", "srv-title", "Monitoring"));

  /* --------------------------- retention controls ------------------------ */
  const controls = el("div", "monitor-controls");
  const retentionField = el("label", "field");
  retentionField.appendChild(el("span", "field-label", "Keep history"));
  const retentionSelect = el("select", "retention-select");
  retentionField.appendChild(retentionSelect);
  controls.appendChild(retentionField);

  const customField = el("label", "field");
  customField.appendChild(el("span", "field-label", "Custom days"));
  const customInput = document.createElement("input");
  customInput.type = "number";
  customInput.className = "retention-custom";
  customInput.min = "1";
  customInput.max = "365";
  customInput.step = "1";
  customField.appendChild(customInput);
  customField.hidden = true;
  controls.appendChild(customField);

  const saveButton = el("button", "btn btn-primary retention-save", "Save");
  saveButton.type = "button";
  controls.appendChild(saveButton);

  const retentionNote = el("p", "result-line is-muted");
  retentionNote.hidden = true;
  controls.appendChild(retentionNote);

  const retentionError = el("p", "error-line");
  retentionError.hidden = true;
  retentionError.setAttribute("role", "alert");
  controls.appendChild(retentionError);
  controls.appendChild(el("p", "panel-note retention-help",
    "Older samples are deleted. Shorter retention frees space immediately; a longer one applies from now on."));
  layout.appendChild(controls);

  const dataError = el("p", "error-line");
  dataError.hidden = true;
  dataError.setAttribute("role", "alert");
  layout.appendChild(dataError);

  /* ------------------------------ health strip --------------------------- */
  const healthBox = el("div", "monitor-health");
  const healthDot = el("span", "health-dot is-unknown");
  const healthWord = el("span", "health-word", "Waiting");
  const healthDetail = el("span", "health-detail", "Collecting the first sample\u2026");
  healthBox.appendChild(healthDot);
  healthBox.appendChild(healthWord);
  healthBox.appendChild(healthDetail);
  layout.appendChild(healthBox);

  /* ------------------------------ range chips ---------------------------- */
  const rangeBox = el("div", "range-chips");
  const rangeButtons = [];
  for (const range of RANGES) {
    const chip = el("button", "range-chip", range.label);
    chip.type = "button";
    chip.setAttribute("aria-pressed", range.key === windowKey ? "true" : "false");
    if (range.key === windowKey) chip.classList.add("is-active");
    chip.addEventListener("click", () => {
      windowKey = range.key;
      for (const entry of rangeButtons) {
        const active = entry.key === windowKey;
        entry.node.classList.toggle("is-active", active);
        entry.node.setAttribute("aria-pressed", active ? "true" : "false");
      }
      loadData();
    });
    rangeButtons.push({ key: range.key, node: chip });
    rangeBox.appendChild(chip);
  }
  layout.appendChild(rangeBox);

  /* ------------------------------ server card ---------------------------- */
  const serverCard = el("section", "card monitor-card monitor-server");
  serverCard.appendChild(el("h2", "card-title", "This server"));
  const serverValues = el("div", "monitor-values");
  const serverCPU = valueBox("CPU");
  const serverMem = valueBox("Memory");
  const serverDisk = valueBox("Disk");
  const serverLoad = valueBox("Load");
  for (const entry of [serverCPU, serverMem, serverDisk, serverLoad]) serverValues.appendChild(entry.box);
  serverCard.appendChild(serverValues);
  const serverChartsBox = el("div", "monitor-charts");
  const serverCharts = {
    cpu: chartSlot("CPU %"),
    mem: chartSlot("Memory %"),
    disk: chartSlot("Disk %"),
  };
  for (const entry of [serverCharts.cpu, serverCharts.mem, serverCharts.disk]) serverChartsBox.appendChild(entry.wrap);
  serverCard.appendChild(serverChartsBox);
  layout.appendChild(serverCard);

  /* ---------------------------- sandboxes section ------------------------ */
  const sandboxesSection = el("section", "monitor-sandboxes");
  sandboxesSection.appendChild(el("h2", "card-title", "Sandboxes"));
  const emptyNote = el("p", "panel-note", "No sandboxes yet.");
  emptyNote.hidden = true;
  sandboxesSection.appendChild(emptyNote);
  const cardsBox = el("div", "monitor-cards");
  sandboxesSection.appendChild(cardsBox);
  layout.appendChild(sandboxesSection);

  const sandboxCards = new Map(); // id -> parts

  function updateRangeChips() {
    for (const entry of rangeButtons) {
      const active = entry.key === windowKey;
      entry.node.classList.toggle("is-active", active);
      entry.node.setAttribute("aria-pressed", active ? "true" : "false");
    }
  }

  function applyRetention(days) {
    const presets = (settings && Array.isArray(settings.presets)) ? settings.presets : [];
    if (presets.includes(days)) {
      retentionSelect.value = String(days);
      customField.hidden = true;
    } else {
      retentionSelect.value = "custom";
      customField.hidden = false;
      customInput.value = String(days);
    }
    retentionNote.textContent = "History is kept for " + days + " days.";
    retentionNote.hidden = false;
  }

  async function loadSettings() {
    try {
      const dto = await apiFetch("/api/server/monitoring");
      if (!alive) return;
      settings = dto || {};
      clear(retentionSelect);
      const presets = Array.isArray(settings.presets) ? settings.presets : [];
      for (const days of presets) {
        const option = document.createElement("option");
        option.value = String(days);
        option.textContent = days + " days";
        retentionSelect.appendChild(option);
      }
      const customOption = document.createElement("option");
      customOption.value = "custom";
      customOption.textContent = "Custom\u2026";
      retentionSelect.appendChild(customOption);
      if (typeof settings.minDays === "number") customInput.min = String(settings.minDays);
      if (typeof settings.maxDays === "number") customInput.max = String(settings.maxDays);
      applyRetention(typeof settings.retentionDays === "number" ? settings.retentionDays : 7);
    } catch (err) {
      if (!alive) return;
      retentionError.textContent = err instanceof ApiError ? err.message : "Could not reach the server.";
      retentionError.hidden = false;
    }
  }

  retentionSelect.addEventListener("change", () => {
    customField.hidden = retentionSelect.value !== "custom";
  });

  saveButton.addEventListener("click", async () => {
    saveButton.disabled = true;
    retentionError.hidden = true;
    const raw = retentionSelect.value === "custom" ? customInput.value : retentionSelect.value;
    const days = Number(raw);
    try {
      const resp = await apiFetch("/api/server/monitoring", { method: "POST", body: { retentionDays: days } });
      if (!alive) return;
      if (settings) {
        settings.retentionDays = resp && typeof resp.retentionDays === "number" ? resp.retentionDays : days;
        if (resp && Array.isArray(resp.presets)) settings.presets = resp.presets;
      }
      applyRetention(settings ? settings.retentionDays : days);
      loadData();
    } catch (err) {
      if (!alive) return;
      retentionError.textContent = err instanceof ApiError ? err.message : "Could not reach the server.";
      retentionError.hidden = false;
    } finally {
      if (alive) saveButton.disabled = false;
    }
  });

  function paintHealth() {
    const latest = data && data.latest ? data.latest : null;
    let state = data && data.health && data.health.state ? data.health.state : "unknown";
    if (!latest) state = "unknown";
    if (!Object.prototype.hasOwnProperty.call(HEALTH_WORDS, state)) state = "unknown";
    healthDot.className = "health-dot is-" + state;
    healthWord.textContent = HEALTH_WORDS[state];
    if (state === "unknown") {
      healthDetail.textContent = "Collecting the first sample\u2026";
    } else if (state === "ok") {
      const host = latest.host || {};
      healthDetail.textContent =
        "CPU " + formatPercent(host.cpuPct) +
        " \u00b7 " + formatBytes(host.memAvailableBytes) + " memory free of " + formatBytes(host.memTotalBytes) +
        " \u00b7 " + diskFreeText(host);
    } else {
      const reasons = data && data.health && Array.isArray(data.health.reasons) ? data.health.reasons : [];
      healthDetail.textContent = reasons.join(" ");
    }
  }

  function paintServer() {
    const latest = data && data.latest ? data.latest : null;
    const host = latest ? latest.host || {} : null;
    if (!host) {
      serverCPU.num.textContent = "\u2014";
      serverMem.num.textContent = "\u2014";
      serverDisk.num.textContent = "\u2014";
      serverLoad.num.textContent = "\u2014";
    } else {
      serverCPU.num.textContent = formatPercent(host.cpuPct);
      serverMem.num.textContent = formatBytes(host.memUsedBytes) + " of " + formatBytes(host.memTotalBytes);
      serverDisk.num.textContent = formatBytes(host.diskUsedBytes) + " of " + formatBytes(host.diskTotalBytes);
      serverLoad.num.textContent = formatLoad(host.load1);
    }
    const hostSeries = data && Array.isArray(data.host) ? data.host : [];
    mountChart(serverCharts.cpu, lineChart({
      points: hostSeries.map((p) => ({ t: p.t, v: typeof p.cpuPct === "number" ? p.cpuPct : null })),
      max: 100,
      format: formatPercent,
      label: "CPU % history",
    }));
    mountChart(serverCharts.mem, lineChart({
      points: hostSeries.map((p) => ({
        t: p.t,
        v: (typeof p.memUsedBytes === "number" && typeof p.memTotalBytes === "number" && p.memTotalBytes > 0)
          ? (p.memUsedBytes / p.memTotalBytes) * 100
          : null,
      })),
      max: 100,
      format: formatPercent,
      label: "Memory usage % history",
    }));
    mountChart(serverCharts.disk, lineChart({
      points: hostSeries.map((p) => ({
        t: p.t,
        v: (typeof p.diskUsedBytes === "number" && typeof p.diskTotalBytes === "number" && p.diskTotalBytes > 0)
          ? (p.diskUsedBytes / p.diskTotalBytes) * 100
          : null,
      })),
      max: 100,
      format: formatPercent,
      label: "Disk usage % history",
    }));
  }

  function createSandboxCard(row) {
    const node = el("section", "card monitor-sandbox");
    node.setAttribute("data-sandbox-id", row.id);
    const head = el("div", "monitor-sandbox-head");
    const link = el("a", "monitor-sandbox-name", row.name || row.id);
    link.href = "#/s/" + encodeURIComponent(row.id);
    head.appendChild(link);
    const status = el("span", "monitor-sandbox-status");
    const dot = el("span", "status-dot is-stopped");
    const word = el("span", null, "Stopped");
    status.appendChild(dot);
    status.appendChild(word);
    head.appendChild(status);
    const memory = el("span", "monitor-sandbox-memory", row.memory || "");
    head.appendChild(memory);
    node.appendChild(head);

    const values = el("div", "monitor-values");
    const cpu = valueBox("CPU");
    const mem = valueBox("Memory");
    const disk = valueBox("Disk");
    for (const entry of [cpu, mem, disk]) values.appendChild(entry.box);
    node.appendChild(values);

    const chartsBox = el("div", "monitor-charts");
    const charts = {
      cpu: chartSlot("CPU %"),
      mem: chartSlot("Memory"),
      disk: chartSlot("Disk"),
    };
    for (const entry of [charts.cpu, charts.mem, charts.disk]) chartsBox.appendChild(entry.wrap);
    node.appendChild(chartsBox);

    const parts = { node, link, dot, word, memory, cpu, mem, disk, charts };
    cardsBox.appendChild(node);
    return parts;
  }

  function paintSandboxes() {
    const rows = data && Array.isArray(data.sandboxes) ? data.sandboxes : [];
    const seen = new Set();
    for (const row of rows) {
      if (!row || !row.id) continue;
      seen.add(row.id);
      let parts = sandboxCards.get(row.id);
      if (!parts) {
        parts = createSandboxCard(row);
        sandboxCards.set(row.id, parts);
      }
      parts.link.textContent = row.name || row.id;
      parts.link.href = "#/s/" + encodeURIComponent(row.id);
      const running = !!row.running;
      parts.dot.className = "status-dot " + (running ? "is-live" : "is-stopped");
      parts.word.textContent = running ? "Running" : "Stopped";
      parts.memory.textContent = row.memory || "";

      const latest = row.latest || null;
      if (!latest) {
        parts.cpu.num.textContent = "\u2014";
        parts.mem.num.textContent = "\u2014";
        parts.disk.num.textContent = "\u2014";
      } else if (running) {
        parts.cpu.num.textContent = formatPercent(latest.cpuPct);
        parts.mem.num.textContent = formatBytes(latest.memBytes);
        parts.disk.num.textContent = formatBytes(latest.diskBytes);
      } else {
        parts.cpu.num.textContent = "\u2014";
        parts.mem.num.textContent = "\u2014";
        parts.disk.num.textContent = formatBytes(latest.diskBytes);
      }

      const series = Array.isArray(row.series) ? row.series : [];
      const name = row.name || row.id;
      mountChart(parts.charts.cpu, lineChart({
        points: series.map((p) => ({ t: p.t, v: typeof p.cpuPct === "number" ? p.cpuPct : null })),
        max: 100,
        format: formatPercent,
        label: name + " CPU % history",
      }));
      mountChart(parts.charts.mem, lineChart({
        points: series.map((p) => ({ t: p.t, v: typeof p.memBytes === "number" ? p.memBytes : null })),
        format: formatBytes,
        label: name + " Memory history",
      }));
      mountChart(parts.charts.disk, lineChart({
        points: series.map((p) => ({ t: p.t, v: typeof p.diskBytes === "number" ? p.diskBytes : null })),
        format: formatBytes,
        label: name + " Disk history",
      }));
    }
    for (const [id, parts] of Array.from(sandboxCards)) {
      if (!seen.has(id)) {
        parts.node.remove();
        sandboxCards.delete(id);
      }
    }
    emptyNote.hidden = rows.length > 0;
  }

  function paint() {
    if (!alive || !data) return;
    paintHealth();
    paintServer();
    paintSandboxes();
  }

  function schedulePoll() {
    if (!alive) return;
    if (pollTimer) clearTimeout(pollTimer);
    pollTimer = setTimeout(() => {
      pollTimer = null;
      loadData();
    }, 10000);
  }

  async function loadData() {
    if (!alive) return;
    if (pollTimer) {
      clearTimeout(pollTimer);
      pollTimer = null;
    }
    const mine = ++seq;
    try {
      const resp = await apiFetch("/api/monitor?window=" + encodeURIComponent(windowKey));
      if (!alive || mine !== seq) return;
      data = resp;
      dataError.hidden = true;
      paint();
    } catch (err) {
      if (!alive || mine !== seq) return;
      dataError.textContent = err instanceof ApiError ? err.message : "Could not reach the server.";
      dataError.hidden = false;
    } finally {
      if (alive && mine === seq) schedulePoll();
    }
  }

  updateRangeChips();
  loadSettings();
  loadData();
  return cleanup;
}
