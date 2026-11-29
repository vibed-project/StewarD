// Package version holds build metadata injected via -ldflags.
package version

// Set at build time; see Makefile LDFLAGS.
var (
	Version   = "dev"
	Commit    = "unknown"
	BuildDate = "unknown"
)
