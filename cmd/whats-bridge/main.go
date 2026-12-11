// Command whats-bridge bridges your WhatsApp to coding agents: a single daemon owns the
// session, and agents talk to it through a local HTTP API or the MCP server.
package main

import (
	"os"

	"github.com/kelvynkrug/whats-bridge/internal/cli"
	"github.com/kelvynkrug/whats-bridge/internal/daemon"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	os.Exit(cli.Main(os.Args[1:], version, daemon.Run))
}
