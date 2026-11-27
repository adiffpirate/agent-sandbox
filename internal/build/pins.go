package build

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
)

const (
	opencodeMetadataURLDefault = "https://opencode.ai/update/api/latest/cli/npm"
	hermesWebuiTagsURLDefault  = "https://api.github.com/repos/nesquena/hermes-webui/tags?per_page=30"
)

// Test seams; the defaults are the URLs used by the reference script.
var (
	opencodeMetadataURL = opencodeMetadataURLDefault
	hermesWebuiTagsURL  = hermesWebuiTagsURLDefault
)

var opencodeVersionPattern = regexp.MustCompile(`"version":"([^"]+)"`)

// ResolveOpenCodeVersion honors pin, otherwise reads the npm metadata feed.
// target is included in errors so the caller knows which platform failed.
func ResolveOpenCodeVersion(ctx context.Context, pin, target string) (string, error) {
	if pin != "" {
		return pin, nil
	}
	body, err := fetchText(ctx, opencodeMetadataURL)
	if err != nil {
		return "", err
	}
	match := opencodeVersionPattern.FindSubmatch(body)
	if match == nil {
		return "", fmt.Errorf("could not resolve the latest OpenCode version for %s from %s", target, opencodeMetadataURL)
	}
	return string(match[1]), nil
}

var releaseTagPattern = regexp.MustCompile(`^v[0-9]`)

// ResolveHermesWebuiVersion honors pin, otherwise picks the first release tag
// (v<digits>) from the newest 30 GitHub tags, skipping experimental exp-* tags.
// A malformed pin is rejected on the host: passing it into the guest would
// spend a whole provisioning boot before failing on a git clone.
func ResolveHermesWebuiVersion(ctx context.Context, pin string) (string, error) {
	if pin != "" {
		if !releaseTagPattern.MatchString(pin) {
			return "", fmt.Errorf("resolve hermes-webui version: pin %q is not a Hermes release tag (expected v<digits>)", pin)
		}
		return pin, nil
	}
	body, err := fetchText(ctx, hermesWebuiTagsURL)
	if err != nil {
		return "", err
	}
	var tags []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(body, &tags); err != nil {
		return "", fmt.Errorf("parse hermes-webui tags: %w", err)
	}
	for _, tag := range tags {
		if releaseTagPattern.MatchString(tag.Name) {
			return tag.Name, nil
		}
	}
	return "", fmt.Errorf("could not resolve the latest hermes-webui tag from GitHub; pin it with HERMES_WEBUI_VERSION")
}

func fetchText(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("fetch %s: %s", url, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	return []byte(strings.TrimSpace(string(data))), nil
}
