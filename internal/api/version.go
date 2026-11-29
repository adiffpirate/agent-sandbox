package api

// Version is the build stamp of the running daemon, echoed by
// GET /api/server/diagnostics for the About card. Debug and dev builds leave
// it "dev"; the release pipeline (Plan C Task 9) overrides it with
// -ldflags "-X github.com/adiffpirate/agent-sandbox/internal/api.Version=vX.Y.Z".
var Version = "dev"
