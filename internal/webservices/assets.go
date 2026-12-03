package webservices

import (
	"embed"
	"fmt"
)

// The mini-image build contexts are byte-for-byte the proven host probes
// (tests/fixtures/web-service-assets/ pins them against these files in
// TestMiniImageBuiltWhenAbsent): alpine 3.21, apk tor with the packaged tor
// user (uid 100 — no adduser needed), and a stdlib HTTP server wrapping
// trafilatura behind python3.
//
//go:embed assets/Dockerfile.tor assets/Dockerfile.trafl assets/server.py
var buildAssets embed.FS

// assetFile is one file of a build context, named as it must appear inside
// the context directory.
type assetFile struct {
	name string
	data []byte
}

// buildContext returns the embedded build context for the named mini-image
// ("tor" or "reader"). The go:embed directive makes a missing asset a
// compile-time failure, so the ReadFile errors are unreachable.
func buildContext(dirName string) ([]assetFile, error) {
	switch dirName {
	case "tor":
		data, err := buildAssets.ReadFile("assets/Dockerfile.tor")
		if err != nil {
			return nil, fmt.Errorf("embedded tor Dockerfile: %w", err)
		}
		return []assetFile{{name: "Dockerfile", data: data}}, nil
	case "reader":
		dockerfile, err := buildAssets.ReadFile("assets/Dockerfile.trafl")
		if err != nil {
			return nil, fmt.Errorf("embedded reader Dockerfile: %w", err)
		}
		server, err := buildAssets.ReadFile("assets/server.py")
		if err != nil {
			return nil, fmt.Errorf("embedded reader server.py: %w", err)
		}
		return []assetFile{
			{name: "Dockerfile", data: dockerfile},
			{name: "server.py", data: server},
		}, nil
	default:
		return nil, fmt.Errorf("unknown mini-image build context %q", dirName)
	}
}
