// Package cli implements the whats-bridge subcommands. Every command except daemon and
// import talks to a running daemon only over HTTP on 127.0.0.1, never by opening its
// databases, so it is safe to run next to a live daemon.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/config"
)

// DaemonRunner runs the daemon in the foreground until ctx is canceled. It is the hook the
// daemon bootstrap plugs into, so this package never imports the WhatsApp layer.
type DaemonRunner func(ctx context.Context, cfg *config.Config, version string) error

// Exit codes returned by Main.
const (
	exitOK    = 0
	exitFail  = 1
	exitUsage = 2
)

const usageText = `whats-bridge %s

Usage:
  whats-bridge <command> [flags]

Commands:
  setup       create the state folder and offer to download the whisper model
  start       start the daemon in the background (or the service, if installed)
  stop        stop the daemon (or unload the service until the next login or start)
  restart     stop and start again
  status      process, port and WhatsApp session state
  logs        follow the daemon logs
  token       print the API token (-copy copies it to the clipboard)
  open        open the dashboard in the browser, already authenticated
  pair        show a QR code in the terminal to link the device (-phone: a code to type)
  doctor      full health check of the installation
  auto        on|off|status of the autoreply mode; pause|resume -chat <jid> for one chat
  service     install|status|uninstall the launchd or systemd user service
  import      import the state folder of a Baileys-based bridge (-from <dir>)
  daemon      run the daemon in the foreground (what services and Docker run)
  mcp         run the MCP server over stdio, talking to the daemon over HTTP
  version     print the version
  help        show this help

Instances: WA_BRIDGE_HOME selects the state folder; the port comes from its .env.
Run "whats-bridge <command> -h" for the flags of a command.
`

// cmdRunner runs an external command and returns its combined output.
type cmdRunner func(ctx context.Context, name string, args ...string) (string, error)

// app carries the process wiring of the CLI, so commands can be tested with fakes.
type app struct {
	version string
	daemon  DaemonRunner

	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer

	goos       string
	uid        int
	homeDir    string
	run        cmdRunner
	lookPath   func(string) (string, error)
	executable func() (string, error)
	httpClient *http.Client
	sleep      func(time.Duration)
	isTTY      func() bool
	outTTY     func() bool
}

// Main runs the command line and returns the process exit code. args excludes the
// program name. run is the daemon bootstrap used by the daemon subcommand.
func Main(args []string, version string, run DaemonRunner) int {
	home, _ := os.UserHomeDir()
	a := &app{
		version:    version,
		daemon:     run,
		stdin:      os.Stdin,
		stdout:     os.Stdout,
		stderr:     os.Stderr,
		goos:       runtime.GOOS,
		uid:        os.Getuid(),
		homeDir:    home,
		run:        execRunner,
		lookPath:   exec.LookPath,
		executable: executablePath,
		httpClient: &http.Client{},
		sleep:      time.Sleep,
		isTTY:      func() bool { return isTerminal(os.Stdin) },
		outTTY:     func() bool { return isTerminal(os.Stdout) },
	}
	return a.main(args)
}

func (a *app) main(args []string) int {
	if len(args) == 0 {
		fmt.Fprintf(a.stderr, usageText, a.version)
		return exitUsage
	}
	cmd, rest := args[0], args[1:]

	if cmd != "help" && cmd != "-h" && cmd != "--help" && cmd != "version" && cmd != "--version" && cmd != "-v" {
		if err := config.LoadLayeredEnv(); err != nil {
			a.fail("could not read the .env files: %v", err)
			return exitFail
		}
	}

	var err error
	switch cmd {
	case "help", "-h", "--help":
		fmt.Fprintf(a.stdout, usageText, a.version)
		return exitOK
	case "version", "--version", "-v":
		fmt.Fprintln(a.stdout, a.version)
		return exitOK
	case "daemon":
		err = a.cmdDaemon(rest)
	case "mcp":
		err = a.cmdMCP(rest)
	case "setup":
		err = a.cmdSetup(rest)
	case "start":
		err = a.cmdStart(rest)
	case "stop":
		err = a.cmdStop(rest)
	case "restart":
		err = a.cmdRestart(rest)
	case "status":
		err = a.cmdStatus(rest)
	case "logs":
		err = a.cmdLogs(rest)
	case "token":
		err = a.cmdToken(rest)
	case "open":
		err = a.cmdOpen(rest)
	case "pair":
		err = a.cmdPair(rest)
	case "doctor":
		err = a.cmdDoctor(rest)
	case "auto":
		err = a.cmdAuto(rest)
	case "service":
		err = a.cmdService(rest)
	case "import":
		err = a.cmdImport(rest)
	default:
		fmt.Fprintf(a.stderr, "unknown command: %s\n\n", cmd)
		fmt.Fprintf(a.stderr, usageText, a.version)
		return exitUsage
	}
	return a.exitCode(err)
}

// usageError marks a bad invocation; Main exits with status 2.
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

// silentError ends a command with status 1 when the reason was already printed.
type silentError struct{}

func (silentError) Error() string { return "" }

func (a *app) exitCode(err error) int {
	if err == nil {
		return exitOK
	}
	var usage usageError
	if errors.As(err, &usage) {
		if usage.msg != "" {
			fmt.Fprintln(a.stderr, usage.msg)
		}
		return exitUsage
	}
	if errors.As(err, &silentError{}) {
		return exitFail
	}
	if errors.Is(err, errHelp) {
		return exitOK
	}
	a.fail("%v", err)
	return exitFail
}

// newFlagSet builds a flag set that reports errors through the CLI instead of exiting.
func (a *app) newFlagSet(name, synopsis string) *flagSet {
	return newFlagSet(name, synopsis, a.stderr)
}

func (a *app) ok(format string, args ...any) {
	fmt.Fprintf(a.stdout, "✓ "+format+"\n", args...)
}

func (a *app) warn(format string, args ...any) {
	fmt.Fprintf(a.stdout, "! "+format+"\n", args...)
}

func (a *app) fail(format string, args ...any) {
	fmt.Fprintf(a.stderr, "✗ "+format+"\n", args...)
}

func (a *app) say(format string, args ...any) {
	fmt.Fprintf(a.stdout, format+"\n", args...)
}

// confirm asks a yes/no question on stdin; anything but y or yes is no.
func (a *app) confirm(question string) bool {
	fmt.Fprintf(a.stdout, "%s [y/N] ", question)
	var answer string
	_, _ = fmt.Fscanln(a.stdin, &answer)
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == "y" || answer == "yes"
}

func execRunner(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return string(out), err
}

func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
