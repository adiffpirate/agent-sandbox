// start_failure_test.go — TestStartFailureReason: the VM-free browser pin
// for a start job that fails fast, before the panel can re-read state and
// attach a progress strip. The sandbox is seeded with an impossible memory
// request so the daemon's own memory budget refuses the boot deterministically
// (no VM ever spawns), and the operator must see the server's reason on both
// Start doors — the dashboard card and the sandbox page header — with the
// door re-armed for another try.
package browser

import (
	"strings"
	"testing"
	"time"
)

const startFailurePass = "household-e2e-start-failure-pass"

func TestStartFailureReason(t *testing.T) {
	gate(t)
	const (
		id   = "gamma-a1b2c3"
		name = "gamma"
		want = "not enough free memory on this server."
	)
	fix := startFixtureWithOptions(t, "start-failure", &modelCfg{}, fixtureOptions{
		BeforeDaemon: func(stateDir string, panelPort int) error {
			_, err := seedStoppedSandboxWithMemory(t, stateDir, id, name, "999G")
			return err
		},
	})
	defer fix.teardown()
	fix.bootstrapPassphrase(t, startFailurePass)

	alloc, cancelAlloc := chromeAllocator(t)
	defer cancelAlloc()
	tab := openTab(t, alloc, fix.panelHost())
	defer tab.cancelTab()

	// ------------------------------ sign in --------------------------------
	tab.navigate(fix.baseURL + "/")
	tab.signInUI(startFailurePass)
	tab.waitForShellAuthed("true")
	tab.waitExpr(`(function(){var l=all('a.dash-name').find(function(a){return norm(a.textContent).indexOf('gamma')===0;});if(!l)return false;var c=l.closest('section.card');var m=c&&c.querySelector('.dash-meta');return !!(m&&norm(m.textContent)==='Stopped');})()`, "gamma dashboard card Stopped", 20*time.Second)

	// -------------------- dashboard Start refusal reason --------------------
	tab.call(`(function(){var l=all('a.dash-name').find(function(a){return norm(a.textContent).indexOf('gamma')===0;});var c=l&&l.closest('section.card');var b=c&&c.querySelector('button.btn-start');if(!b)return 'NOBTN';b.click();return 'OK';})()`, "sf-dash-start")
	tab.waitExpr(`(function(){var l=all('a.dash-name').find(function(a){return norm(a.textContent).indexOf('gamma')===0;});if(!l)return false;var c=l.closest('section.card');var e=c&&c.querySelector('.error-line');var b=c&&c.querySelector('button.btn-start');return !!(e&&e.getClientRects().length>0&&norm(e.textContent)==='not enough free memory on this server.'&&b&&!b.disabled);})()`, "dashboard start refusal reason", 20*time.Second)
	if got := tab.jsStr(`Array.from(document.querySelectorAll('.toast')).map(function(n){return norm(n.textContent);}).join('|')`); !strings.Contains(got, want) {
		t.Fatalf("dashboard start refusal toast = %q, want the server's reason %q", got, want)
	}
	if got := tab.jsStr(`(function(){var l=all('a.dash-name').find(function(a){return norm(a.textContent).indexOf('gamma')===0;});var c=l&&l.closest('section.card');var m=c&&c.querySelector('.dash-meta');return m?norm(m.textContent):'NOMETA';})()`); got != "Stopped" {
		t.Fatalf("gamma card status after refused start = %q, want Stopped", got)
	}
	tab.shot("sf01-dashboard-start-refused")

	// ------------------- sandbox page Start refusal reason -------------------
	tab.call(`(function(){location.hash='#/s/`+id+`';return 'OK';})()`, "sf-open-page")
	tab.waitExpr(`(function(){var n=document.querySelector('.sb-name');var b=document.querySelector('.sb-start');return !!(n&&norm(n.textContent)==='gamma'&&b&&!b.disabled);})()`, "sandbox page stopped header", 20*time.Second)
	tab.call(`(function(){var b=document.querySelector('.sb-start');if(!b)return 'NOBTN';b.click();return 'OK';})()`, "sf-page-start")
	tab.waitExpr(`(function(){var e=Array.from(document.querySelectorAll('#view .error-line')).find(function(n){return norm(n.textContent).length>0;});var b=document.querySelector('.sb-start');return !!(e&&e.getClientRects().length>0&&norm(e.textContent)==='not enough free memory on this server.'&&b&&!b.disabled);})()`, "sandbox page start refusal reason", 20*time.Second)
	if got := tab.jsStr(`Array.from(document.querySelectorAll('.toast')).map(function(n){return norm(n.textContent);}).join('|')`); !strings.Contains(got, want) {
		t.Fatalf("sandbox page start refusal toast = %q, want the server's reason %q", got, want)
	}
	tab.shot("sf02-sandbox-page-start-refused")

	tab.checkAirGap()
	tab.checkNoDialogs()
}
