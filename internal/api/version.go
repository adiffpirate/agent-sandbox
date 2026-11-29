package api

// Version is the build stamp of the running daemon, echoed by
// GET /api/server/diagnostics for the About card. Debug and dev builds leave
// it "dev".
//
// There is exactly ONE stamp seam: the release pipeline passes
// -ldflags "-X main.version=vX.Y.Z" to cmd/agentsandboxd, and main() copies
// that stamp into this variable on every start. Do NOT ldflag this variable
// directly — main's copy silently overwrites any api-side stamp, so a build
// that stamped only this side would print "dev" everywhere (--version, About
// card) and permanently disable self-update (update.Check refuses "dev").
var Version = "dev"
