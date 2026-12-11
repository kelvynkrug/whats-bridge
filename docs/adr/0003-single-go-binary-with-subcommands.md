# 3. Single Go binary with subcommands

Status: Accepted

Date: 2026-12-11

## Context

The earlier Node.js bridge built on Baileys shipped as an npm workspace with a daemon, an
MCP shim, a dashboard folder, a shell script that installs and controls everything, and
wrappers that locate a suitable Node version at boot. Installing it meant cloning the
repository, having the right Node version, running `npm install` and a build. Its service
setup had to resolve a Node binary that was not the shell's default, which was a recurring
source of breakage.

The pieces are tightly coupled anyway: the MCP shim and the CLI are clients of the daemon's
HTTP API, and they share configuration loading (layered `.env`, state directory, token).

## Decision

whats-bridge is a single static Go binary, `whats-bridge`, built with `CGO_ENABLED=0`, with
subcommands:

- `daemon`: runs the long-lived process that owns the WhatsApp session;
- `mcp`: the stdio MCP server, an HTTP client of the daemon;
- `setup`, `start`, `stop`, `restart`, `status`, `logs`, `token`, `open`, `pair`,
  `doctor`: lifecycle and diagnostics;
- `service install|status|uninstall`: launchd on macOS, systemd user units on Linux;
- `import`: brings in the database of a Baileys-based bridge
  ([ADR 0010](0010-import-baileys-based-databases.md)).

The dashboard is embedded with `go:embed`. With the daemon running, `pair`, `status` and
`doctor` talk to it only over HTTP. The package dependency rules keep `cli` and `mcp` away
from `whatsapp` and `store`, with the `import` path as the only exception, and a test over
`go list -deps` enforces that.

## Consequences

- Installation is one file. No runtime to install, no build on the user's machine, and the
  service unit points at a fixed path.
- The MCP registration in an agent is `whats-bridge mcp`, with no wrapper script.
- Every subcommand ships in every build, so the binary is larger than a daemon alone would
  be. That is acceptable.
- Cross-compiling for darwin and linux, amd64 and arm64, is trivial with pure Go
  dependencies, which constrains other choices (see [ADR 0005](0005-two-sqlite-databases-with-modernc.md)).
- External tools that are genuinely external (`ffmpeg`, `whisper-cli`) stay outside the
  binary and are found through `PATH` or explicit environment variables.
