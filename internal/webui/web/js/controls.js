/* controls.js — reusable form controls shared across panel views (Plan C
   Task 4 review factoring; Task 5's "Internet change" and "Add-ons Manage"
   MUST import these rather than fork wizard copies).

   Everything here obeys the panel's XSS house rule: dynamic strings enter
   the DOM only via textContent / attribute setters — never innerHTML.
   Controls never own state: the calling view keeps its draft object, hands
   the current value (or a live getter) in, and reacts in its callback.
*/

import { el } from "/js/ui.js";

/* tile builds ONE selectable tile: a <label> wrapping a native radio
   (keyboard-reachable) plus title/desc. entry = {value,title,desc};
   checked/selected when entry.value === selected (selected tile carries
   the mockup's heavier border); onSelect(entry.value) fires on change.
   input.name is "wiz-" + name so radios in one group share a group. */
export function tile(name, entry, selected, onSelect) {
  const label = el("label", "wiz-tile" + (entry.value === selected ? " is-selected" : ""));
  const input = document.createElement("input");
  input.type = "radio";
  input.name = "wiz-" + name;
  input.checked = entry.value === selected;
  input.addEventListener("change", () => onSelect(entry.value));
  label.appendChild(input);
  label.appendChild(el("b", "tile-title", entry.title));
  label.appendChild(el("div", "tile-desc", entry.desc));
  return label;
}

/* tileGroup builds a whole radio-tile picker in one call: entries =
   [{value,title,desc}], selected marks the current one, onSelect(value)
   runs on every change (the owning view updates its draft and re-renders
   what depends on it). columns=false is the mockup's side-by-side row
   (.wiz-tiles); columns=true stacks the tiles (.wiz-tiles-col) for longer
   option labels (the internet step). Returns the container node. */
export function tileGroup({ name, entries, selected, onSelect, columns = false }) {
  const box = el("div", columns ? "wiz-tiles-col" : "wiz-tiles");
  for (const entry of entries) {
    box.appendChild(tile(name, entry, selected, onSelect));
  }
  return box;
}

/* Loose client-side domain sanity — the SERVER is the authority (its
   WriteWhitelist only trims whitespace and de-dupes; the host proxy
   matches whole hostnames or their suffixes), so this refuses only shapes
   that could never work. */
const DOMAIN = /^[a-z0-9]([a-z0-9-]*\.)+[a-z0-9-]+$/;
export function domainProblem(entry) {
  const value = entry.trim();
  if (value === "") return "Type a site name first.";
  if (/\s/.test(value) || value.includes("/")) return "That is not a site name. Try example.com.";
  if (!DOMAIN.test(value.toLowerCase())) return "That does not look like a site name. Try example.com.";
  return "";
}

/* siteFromInput reduces pasted text to the bare host the whitelist wants:
   trim + lowercase, drop a leading scheme ("http://"…, "//"), cut at the
   first "/", "?" or "#", drop userinfo ("user:pass@"), drop a trailing
   ":port", strip trailing dots, and drop a leading "www." ONLY when the
   remainder still contains a dot — whitelist entries match as suffixes
   (internal/net/hostproxy.go is_allowed: an entry covers itself and any
   subdomain, case-insensitively), so bbc.co.uk already carries
   www.bbc.co.uk, while "www.com" keeps its www. Returns "" when nothing
   host-shaped survives; the caller's domainProblem decides. */
export function siteFromInput(raw) {
  let value = String(raw).trim().toLowerCase();
  value = value.replace(/^[a-z][a-z0-9+.-]*:\/\//, "").replace(/^\/\//, "");
  value = value.split(/[/?#]/)[0];
  value = value.replace(/^.*@/, "");
  value = value.replace(/:\d+$/, "");
  value = value.replace(/\.+$/, "");
  if (value.startsWith("www.") && value.slice(4).includes(".")) value = value.slice(4);
  return value;
}

/* sitesEditor is the domain-chip editor the "Only these sites" mode shows:
   a labelled input + "+ add site" button, the chosen sites as removable
   chips, and a status line for refusals ("not a site name", "already on
   the list"). It accepts pasted full web addresses and saves just the
   domain — leading www. dropped when the remainder still has a dot, since
   whitelist entries match as suffixes — and blur auto-adds a valid,
   non-duplicate input, so paste-then-tab just works (an invalid blur text
   stays put silently; refusals only fire on an explicit add). It reads the
   live list through getDomains() and mutates it IN PLACE (push / splice —
   never reassign), calling onChanged() after every add and remove so the
   owning view re-validates/re-renders. Enter in the input adds, like the
   button. An optional third arg getLocked = () => string[] names the
   entries the OWNING view cannot remove (the web-browse provider's hosts
   while that add-on is on — the server re-unions them into the whitelist
   on every write, so removing one here would only have it bounce back):
   they render as chips WITHOUT the × and carry title "Added by web
   browse", and add/dedup treats them as already on the list (pasting a
   locked host gets the duplicate refusal, not a silent add). A locked
   name the live list does not carry yet still gets a chip, appended at
   the end, so the user always sees the full allowed set; locked names are
   only ever removed through the owning view's add-on toggle. Two-arg
   callers are unchanged. */
export function sitesEditor(getDomains, onChanged, getLocked = null) {
  const row = el("div", "wiz-inline");
  const field = el("label", "field");
  field.appendChild(el("span", "field-label", "Site address"));
  const input = document.createElement("input");
  input.type = "text";
  input.placeholder = "example.com or paste a full web address";
  input.autocomplete = "off";
  field.appendChild(input);
  row.appendChild(field);
  const add = el("button", "btn btn-outline", "+ add site");
  add.type = "button";
  row.appendChild(add);

  const box = el("div", "wiz-sites"); // styling hook only (no CSS of its own)
  box.appendChild(row);

  const locked = getLocked ? (getLocked() || []) : [];
  const lockedHere = new Set(locked.map((site) => String(site).trim().toLowerCase()));
  const lockedChip = (site) => {
    const chip = el("span", "chip-item", site);
    chip.setAttribute("title", "Added by web browse");
    return chip;
  };

  const chips = el("div", "chip-list");
  getDomains().forEach((site, index) => {
    if (lockedHere.has(String(site).trim().toLowerCase())) {
      // Provider host: no × — its removal belongs to the owning view's
      // add-on toggle, not the chip list.
      chips.appendChild(lockedChip(site));
      return;
    }
    const chip = el("span", "chip-item", site);
    const remove = el("button", "chip-x", "\u00d7");
    remove.type = "button";
    remove.setAttribute("aria-label", "Remove " + site);
    remove.addEventListener("click", () => {
      getDomains().splice(index, 1);
      onChanged();
    });
    chip.appendChild(remove);
    chips.appendChild(chip);
  });
  for (const site of locked) {
    // A provider host the live list does not carry yet (the add-on is on
    // and the union lands on the next save): still shown, still locked,
    // so the allowed set the proxy will actually carry is never hidden.
    const key = String(site).trim().toLowerCase();
    if (!getDomains().some((domain) => String(domain).trim().toLowerCase() === key)) {
      chips.appendChild(lockedChip(site));
    }
  }
  box.appendChild(chips);

  const line = el("p", "result-line is-muted");
  line.hidden = true;
  line.setAttribute("role", "status");
  box.appendChild(line);

  function addSite() {
    if (!box.isConnected) return // re-rendered since (e.g. blur already added it)
    const value = siteFromInput(input.value); // the chip shows what is SAVED
    const problem = domainProblem(value);
    if (problem) {
      line.className = "result-line is-bad";
      line.textContent = problem;
      line.hidden = false;
      return;
    }
    if (getDomains().includes(value) || lockedHere.has(value)) {
      line.className = "result-line is-muted";
      line.textContent = "That site is already on the list.";
      line.hidden = false;
      return;
    }
    getDomains().push(value);
    onChanged();
  }
  add.addEventListener("click", addSite);
  input.addEventListener("keydown", (event) => {
    if (event.key === "Enter") { event.preventDefault(); addSite(); }
  });
  input.addEventListener("blur", () => {
    // Paste-then-tab/click-away adds silently when the cleaned input is a
    // valid, new site; anything else (empty, invalid, duplicate) leaves
    // the text and shows nothing — nagging only belongs to an explicit add.
    if (!box.isConnected) return;
    const value = siteFromInput(input.value);
    if (value === "" || domainProblem(value) !== "" || getDomains().includes(value)
      || lockedHere.has(value)) return;
    getDomains().push(value); // NOW: a same-tick validation read (the
    // wizard's Next) must already see the domain in the live array...
    // ...but the RE-RENDER waits a task. A click the user already began
    // (mousedown on the owning view's button, mouseup after this blur)
    // would land on a button detached by a synchronous onChanged and be
    // LOST — one setTimeout(0), not an interval, so the cleanup contract
    // (route-scoped timers in views) is not implicated. If the deferred
    // click re-rendered/moved on already (box detached), skip: its own
    // path re-rendered with our pushed value.
    setTimeout(() => {
      if (box.isConnected) onChanged();
    }, 0);
  });
  return box;
}

/* selectField is one labelled native <select>: options =
   [{value,label}], selected picks the initial option, and
   onSelected(optionValue) fires on change. Returns the field node. */
export function selectField(labelText, options, selected, onSelected) {
  const field = el("label", "field");
  field.appendChild(el("span", "field-label", labelText));
  const select = document.createElement("select");
  for (const option of options) {
    const node = el("option", null, option.label);
    node.value = option.value;
    select.appendChild(node);
  }
  select.value = selected;
  select.addEventListener("change", () => onSelected(select.value));
  field.appendChild(select);
  return field;
}
