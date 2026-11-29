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

/* sitesEditor is the domain-chip editor the "Only these sites" mode shows:
   a labelled input + "+ add site" button, the chosen sites as removable
   chips, and a status line for refusals ("not a site name", "already on
   the list"). It reads the live list through getDomains() and mutates it
   IN PLACE (push / splice — never reassign), calling onChanged() after
   every add and remove so the owning view re-validates/re-renders. Enter
   in the input adds, like the button. */
export function sitesEditor(getDomains, onChanged) {
  const row = el("div", "wiz-inline");
  const field = el("label", "field");
  field.appendChild(el("span", "field-label", "Site address"));
  const input = document.createElement("input");
  input.type = "text";
  input.placeholder = "example.com";
  input.autocomplete = "off";
  field.appendChild(input);
  row.appendChild(field);
  const add = el("button", "btn btn-outline", "+ add site");
  add.type = "button";
  row.appendChild(add);

  const box = el("div", "wiz-sites"); // styling hook only (no CSS of its own)
  box.appendChild(row);

  const chips = el("div", "chip-list");
  getDomains().forEach((site, index) => {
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
  box.appendChild(chips);

  const line = el("p", "result-line is-muted");
  line.hidden = true;
  line.setAttribute("role", "status");
  box.appendChild(line);

  function addSite() {
    const value = input.value.trim();
    const problem = domainProblem(input.value);
    if (problem) {
      line.className = "result-line is-bad";
      line.textContent = problem;
      line.hidden = false;
      return;
    }
    if (getDomains().includes(value)) {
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
