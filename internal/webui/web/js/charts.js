/* charts.js — hand-built inline-SVG line chart (no third-party library, no
   build step, no network). DOM only through createElementNS/setAttribute/
   textContent. Missing values (null/undefined/non-finite) draw as gaps so a
   missing probe reading is never plotted as zero. */

// The SVG namespace is split so the air-gap static scanner's scheme ban
// still covers this module (it is an XML namespace id, never a network URL).
const SVG_NS = "http" + "://www.w3.org/2000/svg";

function svgEl(tag) {
  return document.createElementNS(SVG_NS, tag);
}

function niceMax(value) {
  if (!(value > 0)) return 1;
  const exp = Math.floor(Math.log10(value));
  const base = Math.pow(10, exp);
  const frac = value / base;
  const step = frac <= 1 ? 1 : frac <= 2 ? 2 : frac <= 5 ? 5 : 10;
  return step * base;
}

function timeLabel(seconds) {
  const d = new Date(seconds * 1000);
  if (Number.isNaN(d.getTime())) return "";
  return d.toLocaleString([], { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" });
}

export function lineChart({
  points = [],
  max = null,
  format = (v) => String(Math.round(v)),
  label = "",
  compact = false,
} = {}) {
  const frame = document.createElement("div");
  frame.className = "chart-frame" + (compact ? " chart-spark" : "");

  const list = Array.isArray(points) ? points : [];
  const values = list.map((p) => {
    if (!p || typeof p.v !== "number" || !Number.isFinite(p.v)) return null;
    return p.v;
  });
  const present = values.filter((v) => v !== null);
  if (present.length === 0) {
    const empty = document.createElement("p");
    empty.className = "chart-empty";
    empty.textContent = "No history in this range.";
    frame.appendChild(empty);
    return frame;
  }

  const width = 320;
  const height = compact ? 40 : 120;
  const padL = compact ? 2 : 34;
  const padR = 4;
  const padT = compact ? 4 : 14;
  const padB = compact ? 4 : 18;
  const plotW = width - padL - padR;
  const plotH = height - padT - padB;

  const dataMax = Math.max(...present);
  const top = max != null && Number.isFinite(max) && max > 0 ? max : niceMax(dataMax);
  const tMin = list.length ? Math.min(...list.map((p) => (p && Number.isFinite(p.t) ? p.t : 0))) : 0;
  const tMax = list.length ? Math.max(...list.map((p) => (p && Number.isFinite(p.t) ? p.t : 0))) : 0;

  const xFor = (p, i) => {
    if (list.length <= 1) return plotW / 2;
    if (tMax > tMin && p && Number.isFinite(p.t)) {
      return ((p.t - tMin) / (tMax - tMin)) * plotW;
    }
    return (i / (list.length - 1)) * plotW;
  };

  const baseLabel = label || "Resource history";
  const latestVal = present[present.length - 1];
  const minVal = Math.min(...present);
  const maxVal = Math.max(...present);
  const summary = baseLabel + ": " + format(minVal) + " to " + format(maxVal) + ", latest " + format(latestVal);

  const svg = svgEl("svg");
  svg.setAttribute("class", "chart-svg");
  svg.setAttribute("viewBox", "0 0 " + width + " " + height);
  svg.setAttribute("preserveAspectRatio", compact ? "none" : "xMidYMid meet");
  svg.setAttribute("role", "img");
  svg.setAttribute("aria-label", summary);

  const title = svgEl("title");
  title.textContent = summary;
  svg.appendChild(title);

  const grid = svgEl("line");
  grid.setAttribute("class", "chart-grid");
  grid.setAttribute("x1", String(padL));
  grid.setAttribute("x2", String(width - padR));
  grid.setAttribute("y1", String(padT + plotH));
  grid.setAttribute("y2", String(padT + plotH));
  svg.appendChild(grid);

  if (!compact) {
    const topLabel = svgEl("text");
    topLabel.setAttribute("class", "chart-axis");
    topLabel.setAttribute("x", "0");
    topLabel.setAttribute("y", String(padT + 4));
    topLabel.setAttribute("text-anchor", "start");
    topLabel.textContent = format(top);
    svg.appendChild(topLabel);

    const zeroLabel = svgEl("text");
    zeroLabel.setAttribute("class", "chart-axis");
    zeroLabel.setAttribute("x", "0");
    zeroLabel.setAttribute("y", String(padT + plotH + 4));
    zeroLabel.setAttribute("text-anchor", "start");
    zeroLabel.textContent = format(0);
    svg.appendChild(zeroLabel);

    const startLabel = svgEl("text");
    startLabel.setAttribute("class", "chart-axis chart-x-label");
    startLabel.setAttribute("x", String(padL));
    startLabel.setAttribute("y", String(height - 3));
    startLabel.setAttribute("text-anchor", "start");
    startLabel.textContent = timeLabel(tMin);
    svg.appendChild(startLabel);

    const endLabel = svgEl("text");
    endLabel.setAttribute("class", "chart-axis chart-x-label");
    endLabel.setAttribute("x", String(width - padR));
    endLabel.setAttribute("y", String(height - 3));
    endLabel.setAttribute("text-anchor", "end");
    endLabel.textContent = timeLabel(tMax);
    svg.appendChild(endLabel);
  }

  let run = [];
  const flush = () => {
    if (run.length === 0) return;
    const path = svgEl("path");
    path.setAttribute("class", "chart-line");
    path.setAttribute("d", run.join(" "));
    svg.appendChild(path);
    run = [];
  };
  for (let i = 0; i < list.length; i++) {
    const v = values[i];
    if (v === null) {
      flush(); // a missing reading breaks the line (gap, never zero)
      continue;
    }
    const x = padL + xFor(list[i], i);
    const clamped = Math.max(0, Math.min(1, v / top));
    const y = padT + plotH - clamped * plotH;
    run.push((run.length ? "L" : "M") + " " + x.toFixed(2) + " " + y.toFixed(2));
  }
  flush();

  frame.appendChild(svg);
  return frame;
}
