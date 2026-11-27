package net

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// WriteWhitelist persists the domain whitelist used by both the host proxy and
// the guest DNS forwarder. Bash strips all whitespace from each comma-separated
// entry (`tr -d '[:space:]'`) and drops empty entries; duplicates are collapsed
// here (the proxy treats the file as a set, so this cannot change behaviour).
func WriteWhitelist(p Paths, domains []string) error {
	var b strings.Builder
	seen := make(map[string]bool, len(domains))
	for _, d := range domains {
		entry := strings.Join(strings.Fields(d), "")
		if entry == "" || seen[entry] {
			continue
		}
		seen[entry] = true
		b.WriteString(entry)
		b.WriteByte('\n')
	}
	if err := os.MkdirAll(filepath.Dir(p.WhitelistFile), 0700); err != nil {
		return fmt.Errorf("create whitelist directory: %w", err)
	}
	if err := os.WriteFile(p.WhitelistFile, []byte(b.String()), 0600); err != nil {
		return fmt.Errorf("write whitelist %s: %w", p.WhitelistFile, err)
	}
	return nil
}

// WhitelistCount mirrors bash's `wc -l` count used in the startup log.
func WhitelistCount(p Paths) (int, error) {
	data, err := os.ReadFile(p.WhitelistFile)
	if err != nil {
		return 0, err
	}
	if len(data) == 0 {
		return 0, nil
	}
	return strings.Count(string(data), "\n"), nil
}
