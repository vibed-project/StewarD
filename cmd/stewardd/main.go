// Command stewardd is the StewarD server: a user-owned profile, consent and
// access-ledger layer for AI agents.
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/vibed-project/StewarD/internal/version"
)

const usage = `stewardd — user-owned profile and consent layer for AI agents

Usage:
  stewardd version         print build information

Planned for M1 (not yet implemented):
  stewardd serve           REST API, web UI and MCP over HTTP on localhost
  stewardd mcp             MCP over stdio for one client
  stewardd ledger verify   recompute the ledger hash chain
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "version":
		fmt.Fprintf(stdout, "stewardd %s (commit %s, built %s)\n",
			version.Version, version.Commit, version.BuildDate)
		return 0
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		fmt.Fprintf(stderr, "stewardd: unknown command %q\n\n%s", args[0], usage)
		return 2
	}
}
