package e2e

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// TestAgentPasswordExoticRoundTrip is the acceptance pin for "no rules, the
// operator sets anything": an exotic password (quotes, backslash, UTF-8,
// spaces) goes through the route, is stored in the host settings file in the
// asb64: marker form, is installed into the guest env file systemd-quoted,
// and the guest agent then authenticates Basic auth with EXACTLY those bytes
// — while a wrong password still gets refused. This is the pin that proves
// the escaping chain (sandbox.SystemdEnvValue + the marker) against the real
// systemd parser in the guest, not just against a reference unescaper.
func TestAgentPasswordExoticRoundTrip(t *testing.T) {
	auditScenario(t)
	ensureGolden(t)
	sb, j := createSandboxWithJob(t, sandboxOptions{Name: "Agent Password", Agent: "opencode"})
	if done := waitJob(t, j.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("create = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
	}

	const exotic = `pa"ss wör\d-1`
	code, body := request(context.Background(), authClient, http.MethodPost,
		"/api/sandboxes/"+sb.ID+"/rotate-password",
		map[string]any{"which": "agent", "password": exotic})
	if code != http.StatusOK {
		t.Fatalf("set exotic password = %d: %s", code, body)
	}
	var resp struct {
		Job jobSnapshot `json:"job"`
	}
	if err := json.Unmarshal(body, &resp); err != nil || resp.Job.ID == "" {
		t.Fatalf("rotate response = %s (%v)", body, err)
	}
	if done := waitJob(t, resp.Job.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("rotate job = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
	}

	r := guestRunner(t, sb)
	guestExec(t, r, "agent", "printf %s '' > /tmp/asb-pw")
	defer guestExec(t, r, "agent", "rm -f /tmp/asb-pw")

	// The password rides base64 into a guest file so the shell never quotes
	// it; "$(cat …)" inside double quotes then hands the exact bytes to curl.
	b64 := base64.StdEncoding.EncodeToString([]byte(exotic))
	out := guestExec(t, r, "agent",
		fmt.Sprintf("printf %%s '%s' | base64 -d > /tmp/asb-pw && "+
			"curl -s -o /dev/null -w '%%{http_code}' -u \"opencode:$(cat /tmp/asb-pw)\" "+
			"http://127.0.0.1:19090/api/info", b64))
	if status := guestHTTPStatus(out); status != "200" {
		t.Fatalf("opencode basic auth with the exotic password = %q, want 200", out)
	}
	t.Logf("opencode authenticated with the exotic password verbatim through systemd")

	out = guestExec(t, r, "agent",
		"curl -s -o /dev/null -w '%{http_code}' -u \"opencode:not-the-password\" "+
			"http://127.0.0.1:19090/api/info")
	if status := guestHTTPStatus(out); status != "401" {
		t.Fatalf("opencode basic auth with a wrong password = %q, want 401", out)
	}
}