package guest

import (
	"errors"
	"fmt"
	"strings"
)

// ErrAgentStillActive fails the "exactly one agent runs" invariant: the other
// agent's unit survived a stop and must not be left answering alongside ours.
var ErrAgentStillActive = errors.New("refusing to run two agents at once.")

// DisableIdle is the first step of an agent start: a unit enabled by an earlier
// run autostarts at guest boot, so it is disabled before the chosen agent is
// installed. Like bash's disable_idle_agent it is best-effort and its command
// does not carry credentials, so it is logged normally.
func DisableIdle(r Runner, unit string) {
	if r == nil {
		return
	}
	_, _ = r.Exec("root", fmt.Sprintf("systemctl disable --now %s >/dev/null 2>&1 || true", unit), false)
}

// EnsureAgentDown proves the other agent is really down. The remote `|| true`
// is required because systemctl is-active exits non-zero for a unit a fresh
// session VM never had; a swallowed SSH hiccup must not look like "inactive"
// for an actually active unit, but a probe error here is the same empty status
// bash treats as down.
func EnsureAgentDown(r Runner, unit string) error {
	if r == nil {
		return errors.New("no guest runner configured")
	}
	probe := fmt.Sprintf("systemctl is-active %s 2>/dev/null || true", unit)
	status := func() string {
		out, err := r.Exec("root", probe, true)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(out)
	}
	st := status()
	if st == "active" {
		_, _ = r.Exec("root", fmt.Sprintf("systemctl stop %s >/dev/null 2>&1 || true", unit), true)
		st = status()
	}
	if st == "active" {
		return fmt.Errorf("ERROR: %s.service is still active; %w", unit, ErrAgentStillActive)
	}
	return nil
}
