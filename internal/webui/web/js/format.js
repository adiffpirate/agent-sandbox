/* format.js — display formatters shared by the Monitoring page and the
   sandbox Usage card/modal. Pure functions; non-numeric input renders as an
   honest em dash (missing data is never shown as zero). */

function isNum(value) {
  return typeof value === "number" && Number.isFinite(value);
}

export function formatBytes(bytes) {
  if (!isNum(bytes) || bytes < 0) return "\u2014";
  const GiB = 1024 * 1024 * 1024;
  const MiB = 1024 * 1024;
  const KiB = 1024;
  if (bytes >= GiB) {
    const gb = bytes / GiB;
    return (gb >= 10 ? String(Math.round(gb)) : (Math.round(gb * 10) / 10).toFixed(1)) + " GB";
  }
  if (bytes >= MiB) return Math.round(bytes / MiB) + " MB";
  return Math.round(bytes / KiB) + " KB";
}

export function formatPercent(value) {
  if (!isNum(value)) return "\u2014";
  return Math.round(value) + "%";
}

export function formatLoad(value) {
  if (!isNum(value)) return "\u2014";
  return Number(value).toFixed(2);
}
