package orchestrator

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

const memoryHeadroom = 0.85

var memorySizePattern = regexp.MustCompile(`^([0-9]+)[Gg]$`)

func parseMemoryMB(value string) (int, error) {
	match := memorySizePattern.FindStringSubmatch(strings.TrimSpace(value))
	if match == nil {
		return 0, fmt.Errorf("unsupported memory size %q (use 4G or 8G)", value)
	}
	mb, err := strconv.Atoi(match[1])
	if err != nil || mb <= 0 {
		return 0, fmt.Errorf("unsupported memory size %q (use 4G or 8G)", value)
	}
	return mb * 1024, nil
}

// CanStart enforces the honest budget: the requested VM plus every currently
// running VM must fit in 85% of MemAvailable. The refusal names the sandboxes
// the operator would need to stop, as the panel's copy promises.
func CanStart(running []*sandbox.Sandbox, want string, availMB int) error {
	wantMB, err := parseMemoryMB(want)
	if err != nil {
		return err
	}
	total := wantMB
	names := make([]string, 0, len(running))
	for _, sb := range running {
		if sb == nil {
			continue
		}
		mb, err := parseMemoryMB(sb.Settings.Memory)
		if err != nil {
			return err
		}
		total += mb
		names = append(names, sb.Name)
	}
	if float64(total) > float64(availMB)*memoryHeadroom {
		if len(names) == 0 {
			return errors.New("not enough free memory on this server.")
		}
		return fmt.Errorf("not enough free memory on this server. Stop %s first.", strings.Join(names, ", "))
	}
	return nil
}
