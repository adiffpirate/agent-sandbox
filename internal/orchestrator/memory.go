package orchestrator

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

const (
	memoryHeadroom = 0.85
	// memoryBaselineMB is the per-VM figure the boot admission check charges.
	// VMs keep their configured 4G/8G as the guest ceiling (QEMU -m), but
	// they are lazy memfd allocations and typically sit around a 2 GB working
	// set; admission counts that baseline per VM and overcommits the rest so
	// several VMs can run without reserving every configured ceiling upfront.
	memoryBaselineMB = 2048
)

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
// running VM is charged a 2 GB baseline (not its configured 4G/8G ceiling —
// QEMU allocates lazily, so admission overcommits beyond the baseline), and
// that total must fit in 85% of MemAvailable MINUS webReserveMB — the web
// pipe's host-global reservation (the api layer passes the 512 MB expected
// steady RSS of the three pinned containers when this boot faces them cold,
// else 0; their --memory caps stay the containers' own limits). The memory
// setting is still validated as a QEMU ceiling. The refusal names the
// sandboxes the operator would need to stop, as the panel's copy promises.
func CanStart(running []*sandbox.Sandbox, want string, availMB int, webReserveMB int) error {
	if _, err := parseMemoryMB(want); err != nil {
		return err
	}
	total := memoryBaselineMB
	names := make([]string, 0, len(running))
	for _, sb := range running {
		if sb == nil {
			continue
		}
		if _, err := parseMemoryMB(sb.Settings.Memory); err != nil {
			return err
		}
		total += memoryBaselineMB
		names = append(names, sb.Name)
	}
	budget := float64(availMB)*memoryHeadroom - float64(webReserveMB)
	if float64(total) > budget {
		if len(names) == 0 {
			return errors.New("not enough free memory on this server.")
		}
		return fmt.Errorf("not enough free memory on this server. Stop %s first.", strings.Join(names, ", "))
	}
	return nil
}
