// Package build builds and tracks the golden VM image.
package build

import (
	"os"
	"path/filepath"
	"strings"
)

const stampFile = "vm-image.stamp"

// Stamp records the provenance of the golden image.
type Stamp struct {
	BaseImage   string
	OpenCode    string
	Hermes      string
	HermesWebui string
	Built       string
	Builder     string
}

// ReadStamp parses <stateDir>/vm-image.stamp.
func ReadStamp(stateDir string) (Stamp, error) {
	data, err := os.ReadFile(filepath.Join(stateDir, stampFile))
	if err != nil {
		return Stamp{}, err
	}
	var s Stamp
	for _, line := range strings.Split(string(data), "\n") {
		key, value, ok := strings.Cut(strings.TrimSuffix(line, "\r"), "=")
		if !ok {
			continue
		}
		switch key {
		case "base_image":
			s.BaseImage = value
		case "opencode":
			s.OpenCode = value
		case "hermes":
			s.Hermes = value
		case "hermes-webui":
			s.HermesWebui = value
		case "built":
			s.Built = value
		case "builder":
			s.Builder = value
		}
	}
	return s, nil
}

// HasHermes reports whether the stamp has a non-empty hermes version.
func (s Stamp) HasHermes() bool {
	return s.Hermes != ""
}

// BuiltByGo reports whether the golden image was built by the Go controller.
func (s Stamp) BuiltByGo() bool {
	return s.Builder == "go"
}

// WriteStamp writes <stateDir>/vm-image.stamp atomically with mode 0600.
func WriteStamp(stateDir string, s Stamp) error {
	lines := []string{
		"base_image=" + s.BaseImage,
		"opencode=" + s.OpenCode,
		"hermes=" + s.Hermes,
		"hermes-webui=" + s.HermesWebui,
		"built=" + s.Built,
	}
	if s.Builder != "" {
		lines = append(lines, "builder="+s.Builder)
	}
	content := strings.Join(lines, "\n") + "\n"

	if err := os.MkdirAll(stateDir, 0755); err != nil {
		return err
	}
	f, err := os.CreateTemp(stateDir, ".vm-image.stamp.tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := func() {
		f.Close()
		os.Remove(tmp)
	}
	if err := f.Chmod(0600); err != nil {
		cleanup()
		return err
	}
	if _, err := f.WriteString(content); err != nil {
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, filepath.Join(stateDir, stampFile)); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
