package webui

// System Settings copy contract (design §2.2): the visible destination that
// used to read "Settings" now reads "System Settings" everywhere it points
// at #/server. The route and code identifiers stay unchanged.

import (
	"strings"
	"testing"
)

func TestSystemSettingsRenameCopy(t *testing.T) {
	html := readWebFile(t, "index.html")
	if strings.Contains(html, `>Settings</a>`) {
		t.Errorf(`index.html still renders the bare "Settings" nav link — the destination is "System Settings"`)
	}
	if !strings.Contains(html, `href="#/server">System Settings</a>`) {
		t.Errorf(`index.html: the #/server nav link does not read "System Settings"`)
	}

	app := readWebFile(t, "js/app.js")
	if !strings.Contains(app, `if (route === ROUTES["#/server"]) return "System Settings";`) {
		t.Errorf(`js/app.js: the topbar contextual title on #/server is not "System Settings"`)
	}
	if strings.Contains(app, `return "Settings";`) {
		t.Errorf(`js/app.js still returns bare "Settings" for a route title`)
	}

	server := readWebFile(t, "js/views/server.js")
	if !strings.Contains(server, `el("h1", "srv-title", "System Settings")`) {
		t.Errorf(`js/views/server.js: the page heading is not "System Settings"`)
	}

	cmd := readWebFile(t, "js/command.js")
	if strings.Contains(cmd, `"Go to Settings"`) {
		t.Errorf(`js/command.js still carries the "Go to Settings" palette action`)
	}
	if !strings.Contains(cmd, `label: "Go to System Settings"`) {
		t.Errorf(`js/command.js: the palette action is not "Go to System Settings"`)
	}

	dash := readWebFile(t, "js/views/dashboard.js")
	if strings.Contains(dash, `"Settings"`) {
		t.Errorf(`js/views/dashboard.js still renders a bare "Settings" hint link`)
	}
	if !strings.Contains(dash, `el("a", null, "System Settings")`) {
		t.Errorf(`js/views/dashboard.js: the absent-golden hint link is not "System Settings"`)
	}
	if !strings.Contains(dash, `build one in `) {
		t.Errorf(`js/views/dashboard.js: the absent-golden hint lead-in changed unexpectedly`)
	}

	for _, name := range []string{"js/views/wizard.js", "js/views/sandboxmodals.js"} {
		text := readWebFile(t, name)
		if strings.Contains(text, "under Settings first.") {
			t.Errorf(`%s: the image-picker sentence still points at bare "Settings"`, name)
		}
		if !strings.Contains(text, "under System Settings first.") {
			t.Errorf(`%s: the image-picker sentence no longer points at "System Settings"`, name)
		}
	}
}
