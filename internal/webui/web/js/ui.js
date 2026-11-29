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
