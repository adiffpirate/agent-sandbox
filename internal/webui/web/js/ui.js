/* ui.js — the panel's tiny DOM helpers.

   XSS house rule (Task 10 pins it in the browser): dynamic values never
   reach innerHTML. Everything here builds real DOM nodes; strings from the
   server (error messages, names) enter the document only via textContent
   or attribute setters. Views import el/svgIcon/clear from here instead of
   each carrying their own copy.
*/

export function el(tag, className, text) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (text !== undefined) node.textContent = text;
  return node;
}

export function svgIcon(name) {
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  svg.setAttribute("class", "icon");
  const use = document.createElementNS("http://www.w3.org/2000/svg", "use");
  use.setAttribute("href", "#icon-" + name);
  svg.appendChild(use);
  return svg;
}

export function clear(node) {
  while (node.firstChild) node.removeChild(node.firstChild);
}

/* ------------------------------- modals -------------------------------- */
/* openModal builds one modal over the .modal-backdrop/.modal CSS contract:
   role=dialog + aria-modal, an aria-labelledby heading, body nodes (one or
   an array), action buttons right-aligned. variant is "" or an existing
   card-variant class (card-amber / card-red) so a confirm dialog is
   colour-coded like its card; the CSS pairs .modal with the variant tokens.
   Close affordances: Esc, backdrop click, and the returned close() — and
   focus lands on the first control at open and returns to the opener at
   close (the brief's minimum viable trap). Returns { node, close }; close()
   is idempotent, so a view may call it from an async handler after the
   user Esc'd. XSS rule: the view passes nodes built with el()/textContent.
*/

let modalSeq = 0;

export function openModal({ title, body, actions = [], variant = "" } = {}) {
  const previous = document.activeElement;
  const backdrop = el("div", "modal-backdrop");
  const modal = el("div", "modal" + (variant ? " " + variant : ""));
  const titleId = "asb-modal-" + ++modalSeq;
  modal.setAttribute("role", "dialog");
  modal.setAttribute("aria-modal", "true");
  modal.setAttribute("aria-labelledby", titleId);
  modal.tabIndex = -1;

  const heading = el("h2", "card-title", title);
  heading.id = titleId;
  modal.appendChild(heading);

  const bodyBox = el("div", "modal-body");
  for (const node of Array.isArray(body) ? body : [body]) {
    if (node) bodyBox.appendChild(node);
  }
  modal.appendChild(bodyBox);

  if (actions.length) {
    const row = el("div", "modal-actions");
    for (const action of actions) row.appendChild(action);
    modal.appendChild(row);
  }
  backdrop.appendChild(modal);

  let closed = false;
  function onKeydown(event) {
    if (event.key === "Escape") {
      event.preventDefault();
      handle.close();
    }
  }
  const handle = {
    node: modal,
    body: bodyBox,
    close() {
      if (closed) return;
      closed = true;
      document.removeEventListener("keydown", onKeydown, true);
      backdrop.remove();
      if (previous && previous.isConnected && typeof previous.focus === "function") {
        previous.focus();
      }
    },
  };
  backdrop.addEventListener("mousedown", (event) => {
    if (event.target === backdrop) handle.close();
  });
  document.addEventListener("keydown", onKeydown, true);
  document.body.appendChild(backdrop);

  const firstControl = modal.querySelector("button, input, select, a[href]");
  if (firstControl) firstControl.focus();
  else modal.focus();
  return handle;
}

/* ------------------------------- overlay -------------------------------- */
/* openOverlay is the create wizard's home: a panel over the CURRENT page with
   a semi-transparent backdrop (the headline moment). Unlike openModal (small
   confirms; the caller supplies body nodes), the overlay hands back its sheet
   so a caller can render a whole interactive flow into it, and it owns the
   dismissal contract: Esc, a backdrop press, and the returned close() each run
   onDismiss exactly once. The shell (app.js) registers close() so a route
   change or a 401 dismisses it too — a half-finished wizard can never float
   over another screen. Focus returns to the opener on close. XSS rule:
   callers build every node with el()/textContent. */

export function openOverlay({ label, className = "", onDismiss } = {}) {
  const previous = document.activeElement;
  const backdrop = el("div", "overlay-backdrop");
  const sheet = el("div", "overlay-sheet" + (className ? " " + className : ""));
  sheet.setAttribute("role", "dialog");
  sheet.setAttribute("aria-modal", "true");
  sheet.setAttribute("aria-label", label);
  sheet.tabIndex = -1;
  backdrop.appendChild(sheet);

  let closed = false;
  function close() {
    if (closed) return;
    closed = true;
    document.removeEventListener("keydown", onKeydown, true);
    backdrop.remove();
    if (onDismiss) onDismiss();
    if (previous && previous.isConnected && typeof previous.focus === "function") {
      previous.focus();
    }
  }
  function onKeydown(event) {
    if (event.key === "Escape") {
      event.preventDefault();
      close();
      return;
    }
    if (event.key === "Tab") {
      // Keep Tab inside the dialog: a keyboard user must never land on the
      // page behind a modal overlay (aria-modal promises it). Only genuinely
      // focusable nodes count — a[href] (NOT bare [href], which also matches
      // non-focusable SVG <use href>), nothing disabled, nothing hidden (the
      // job-progress phase hides the actions row, so offsetParent is null).
      const focusables = Array.from(
        sheet.querySelectorAll(
          'a[href], button:not([disabled]), input:not([disabled]), ' +
          'select:not([disabled]), textarea:not([disabled]), ' +
          '[tabindex]:not([tabindex="-1"])'
        )
      ).filter((node) => node.offsetParent !== null);
      const active = document.activeElement;
      if (focusables.length === 0) {
        // Nothing to focus right now: hold focus on the dialog itself so Tab
        // cannot drift behind the overlay until the step re-renders controls.
        if (!sheet.contains(active)) {
          event.preventDefault();
          sheet.focus();
        }
        return;
      }
      const first = focusables[0];
      const last = focusables[focusables.length - 1];
      // Focus escaped behind the overlay (a step re-render replaced the
      // focused node and focus fell to <body>): pull it back to the first
      // control instead of letting the next Tab leave the dialog.
      if (!sheet.contains(active)) {
        event.preventDefault();
        first.focus();
        return;
      }
      if (event.shiftKey && (active === first || active === sheet)) {
        event.preventDefault();
        last.focus();
      } else if (!event.shiftKey && active === last) {
        event.preventDefault();
        first.focus();
      }
    }
  }
  backdrop.addEventListener("mousedown", (event) => {
    if (event.target === backdrop) close();
  });
  document.addEventListener("keydown", onKeydown, true);
  document.body.appendChild(backdrop);

  return { sheet, backdrop, close };
}

/* toast is the panel's quiet bottom-left line (the .toast CSS): role=status,
   auto-dismiss, click-to-dismiss. It lives on <body>, outside any view, so
   route navigation cannot orphan it — its own timer reaps it. Views must
   pass a string built by textContent, never markup. */
export function toast(text, ms = 4000) {
  const node = el("div", "toast", text);
  node.setAttribute("role", "status");
  document.body.appendChild(node);
  let gone = false;
  const remove = () => {
    if (gone) return;
    gone = true;
    clearTimeout(timer);
    node.remove();
  };
  const timer = setTimeout(remove, ms);
  node.addEventListener("click", remove);
  return remove;
}
