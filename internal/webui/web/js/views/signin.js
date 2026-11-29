/* signin.js — the sign-in screen (Plan C Task 2).

   One household passphrase, one submit. Copy rules (spec, binding): no
   pitch, descriptions describe themselves, errors state what happened and
   the fix. The server's own sentences ride into the error line verbatim
   through textContent:
   - wrong passphrase  -> 401 "Incorrect passphrase."
   - sign-in flooded   -> 429 "Too many attempts. Wait a minute."
   A fresh machine answers the same way ("Incorrect passphrase." — nothing
   matches yet), so the screen carries one plain entry point into the
   first-run setup screen next door; the setup screen's own routes then
   answer honestly if the machine is not actually in first run.
*/

import { apiFetch, ApiError } from "/js/api.js";
import { el, clear } from "/js/ui.js";

export function renderSignIn(ctx) {
  const view = document.getElementById("view");
  clear(view);

  const panel = el("section", "panel");
  panel.appendChild(el("h1", "panel-title", "Sign in"));
  panel.appendChild(el("p", "panel-note",
    ctx.note || "This is the home-server panel. Enter the household passphrase."));

  const field = el("label", "field");
  field.appendChild(el("span", "field-label", "Passphrase"));
  const input = document.createElement("input");
  input.type = "password";
  input.autocomplete = "current-password";
  field.appendChild(input);
  panel.appendChild(field);

  const actions = el("div", "actions");
  const button = el("button", "btn btn-primary", "Sign in");
  button.type = "button";
  actions.appendChild(button);
  panel.appendChild(actions);

  const errorLine = el("p", "error-line");
  errorLine.hidden = true;
  errorLine.setAttribute("role", "alert");
  panel.appendChild(errorLine);

  const setupLine = el("p", "panel-note");
  setupLine.appendChild(document.createTextNode("Setting up this server for the first time? "));
  const setupLink = el("a", null, "Set up this server");
  setupLink.href = "#/setup";
  setupLine.appendChild(setupLink);
  panel.appendChild(setupLine);

  view.appendChild(panel);
  input.focus();

  async function submit() {
    button.disabled = true;
    errorLine.hidden = true;
    try {
      await apiFetch("/api/session", { method: "POST", body: { passphrase: input.value } });
      ctx.afterSignIn(); // re-reads GET /api/state and re-renders the current route
    } catch (err) {
      errorLine.textContent =
        err instanceof ApiError ? err.message : "Could not reach the server.";
      errorLine.hidden = false;
      button.disabled = false;
      input.focus();
    }
  }
  button.addEventListener("click", submit);
  input.addEventListener("keydown", (event) => {
    if (event.key === "Enter") submit();
  });
}
