package build

import (
	"bytes"
	"fmt"
	"os/exec"
	"strings"
)

// SeedISO builds the cloud-init seed from user-data and meta-data files.
func SeedISO(userData, metaData, isoPath string) error {
	tool, err := ISOTool()
	if err != nil {
		return fmt.Errorf("no ISO tool available: install genisoimage, mkisofs or xorriso: %w", err)
	}
	args := append([]string{}, tool[1:]...)
	args = append(args, "-output", isoPath, "-volid", "cidata", "-rock", userData, metaData)
	cmd := exec.Command(tool[0], args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("build seed ISO: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}
