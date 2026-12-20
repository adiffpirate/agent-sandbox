/* sandbox.js — the #/s/<id> route dispatcher (Plan C Task 5), plus the
   dispatch of its sub-hashes to the real files and logs sub-pages
   (js/views/files.js, js/views/logs.js; Task 6 replaced the honest
   placeholders), the same-tab assistant stage (js/views/assistant.js,
   Task 3.2 — #/s/<id>/assistant renders in place through the hash router:
   no new tab, no reload), and the shared sandbox page renderer
   (js/views/sandboxpage.js — also mounted embedded in the floating sandbox
   settings panel, js/views/sandboxpanel.js). The router resolution and
   cleanup contract are untouched: renderSandbox still dispatches on
   params.sub; the assistant check MUST come before the files/logs pair
   because the bare `if (params.sub)` below swallows every other sub-hash.
*/

import { clear } from "/js/ui.js";
import { renderFiles } from "/js/views/files.js";
import { renderLogs } from "/js/views/logs.js";
import { renderAssistant } from "/js/views/assistant.js";
import { renderSandboxPage } from "/js/views/sandboxpage.js";

export function renderSandbox(ctx, params) {
  const view = document.getElementById("view");
  clear(view);

  if (params.sub === "assistant") return renderAssistant(ctx, params);
  if (params.sub === "logs") return renderLogs(ctx, params);
  if (params.sub) return renderFiles(ctx, params);

  return renderSandboxPage(ctx, params.id, view, { embedded: false });
}
