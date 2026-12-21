package webui

import (
	"strings"
	"testing"
)

// TestFinalConfirmInternetPreservesDomains pins final-confirmation M1: the
// Internet-access modal's promise ("Nothing is deleted when the internet
// option changes.") is only true if switching away from "Only these sites"
// omits `domains` (the server skips a nil field, leaving the stored
// whitelist untouched) instead of sending an empty list.
func TestFinalConfirmInternetPreservesDomains(t *testing.T) {
	mod := readWebFile(t, "js/views/sandboxmodals.js")
	net := jsSlice(t, mod, "function internet() {", "/* ----------------- Card 2: Assistant")
	for _, want := range []string{
		`const patch = { networkMode: draft.networkMode };`,
		`if (draft.networkMode === "sites") patch.domains = draft.domains;`,
		`page.patch(patch, handle, line, save);`,
	} {
		if !strings.Contains(net, want) {
			t.Errorf("internet modal lost %q — switching away from sites wipes the saved whitelist under a 'Nothing is deleted' promise (M1)", want)
		}
	}
	if strings.Contains(net, `domains: draft.networkMode === "sites" ? draft.domains : []`) {
		t.Errorf("internet modal still sends an empty domains list when the mode is not sites — the saved site list is wiped (M1)")
	}
}

// TestFinalConfirmPasswordCopyMatchesReality pins final-confirmation M2: the
// Set-password modal's copy branches on whether the box is running — the
// route's Stop+Run job installs the value and leaves a stopped box RUNNING,
// so a stopped box is told exactly that instead of "the next start".
func TestFinalConfirmPasswordCopyMatchesReality(t *testing.T) {
	mod := readWebFile(t, "js/views/sandboxmodals.js")
	pw := jsSlice(t, mod, "function password() {", "return { internet, assistant, addons")
	for _, want := range []string{
		`const running = page.isRunning();`,
		`Set starts the sandbox to install this password, and it stays running;`,
		`on this stopped sandbox, Set starts it to install the password and leaves it running.`,
		`the box restarts briefly to install it.`,
	} {
		if !strings.Contains(pw, want) {
			t.Errorf("password modal lost %q — the stopped-box copy must disclose that Set boots the sandbox (M2)", want)
		}
	}
}

// TestFinalConfirmCopyFallback pins final-confirmation M3: plain-HTTP LAN
// pages have no navigator.clipboard, so copyText must fall back to the
// legacy execCommand path with a temporary textarea instead of failing.
func TestFinalConfirmCopyFallback(t *testing.T) {
	page := readWebFile(t, "js/views/sandboxpage.js")
	for _, want := range []string{
		`const ta = document.createElement("textarea");`,
		`ta.value = text;`,
		`ta.select();`,
		`const ok = document.execCommand("copy");`,
		`ta.remove();`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("sandboxpage.js copyText lost %q — Copy is dead over plain-HTTP LAN without a legacy fallback (M3)", want)
		}
	}
}

// TestFinalConfirmCSSAndCopy pins the final-confirmation CSS/copy fixes:
// files folder rows + breadcrumbs at the 44px phone floor (M4), readable
// dark amber hover ink (m2), a visible danger-outline commit hover on the
// red paper, the "Project folder" crumb root, the name-rule hint sentence,
// and the e.g. placeholder on Docker's image field.
func TestFinalConfirmCSSAndCopy(t *testing.T) {
	css := mustReadCSS(t)
	m640 := braceBlock(t, css, "@media (max-width: 640px)")
	for _, pin := range []struct{ sel, prop, want string }{
		{".name-btn {", "min-height", "44px"},
		{".crumb a, .crumb-btn {", "min-height", "44px"},
	} {
		blk := cssBlock(t, m640, pin.sel)
		if pin.sel == ".name-btn {" {
			blk = cssBlock(t, m640, "\n  .name-btn {")
		}
		if got := cssToken(t, blk, pin.prop); got != pin.want {
			t.Errorf("the 640px %s %s = %q, want %s — files folder rows/breadcrumbs join the 44px phone floor (M4)", pin.sel, pin.prop, got, pin.want)
		}
	}
	modalDesc := cssBlock(t, css, ".modal .card-desc {")
	if strings.Contains(modalDesc, "word-break: break-all") || !strings.Contains(modalDesc, "overflow-wrap: anywhere") {
		t.Errorf(".modal .card-desc must wrap prose at spaces (overflow-wrap: anywhere), not break words mid-word with word-break: break-all")
	}
	redHover := cssBlock(t, css, ".card-red .btn-danger-outline:hover:not(:disabled) {")
	if !strings.Contains(redHover, "var(--red-tile)") {
		t.Errorf(".card-red danger-outline hover does not ride var(--red-tile) — hovering a Reset/Delete/Restore commit on the red paper is invisible (the generic wash equals the paper)")
	}
	for name, blk := range map[string]string{
		"640px .name-btn":  cssBlock(t, m640, "\n  .name-btn {"),
		"640px .crumb":     cssBlock(t, m640, ".crumb a, .crumb-btn {"),
		".card-red hover":  redHover,
		"dark amber hover": cssBlock(t, css, `[data-theme="dark"] .card-amber .btn-outline:hover:not(:disabled) {`),
	} {
		if strings.Contains(blk, "#") {
			t.Errorf("%s uses a raw hex color — the final-confirmation rules stay on the token ramp", name)
		}
	}

	files := readWebFile(t, "js/views/files.js")
	if !strings.Contains(files, `label: "Project folder"`) {
		t.Errorf("files.js lost the 'Project folder' crumb root — 'Folder' reads like a placeholder")
	}
	wiz := readWebFile(t, "js/views/wizard.js")
	if !strings.Contains(wiz, "Start and end with a letter or digit.") {
		t.Errorf("wizard.js step-1 name hint lost the start/end rule the validator enforces")
	}
	srv := readWebFile(t, "js/views/server.js")
	if !strings.Contains(srv, `field("Image name", "text", "e.g. python:3.12")`) {
		t.Errorf("server.js Docker image placeholder lost its 'e.g.' prefix")
	}
}
