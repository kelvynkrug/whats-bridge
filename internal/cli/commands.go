package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/kelvynkrug/whats-bridge/internal/config"
	"github.com/kelvynkrug/whats-bridge/internal/mcp"
)

// signalContext is canceled on SIGINT or SIGTERM.
func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

func (a *app) cmdDaemon(args []string) error {
	fs := a.newFlagSet("daemon", "daemon")
	if err := fs.parse(args, false); err != nil {
		return err
	}
	if a.daemon == nil {
		return errors.New("daemon bootstrap not wired")
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, cancel := signalContext()
	defer cancel()
	return a.daemon(ctx, cfg, a.version)
}

func (a *app) cmdMCP(args []string) error {
	fs := a.newFlagSet("mcp", "mcp")
	if err := fs.parse(args, false); err != nil {
		return err
	}
	ctx, cancel := signalContext()
	defer cancel()
	err := mcp.Run(ctx, mcp.Options{Version: a.version})
	if err != nil && ctx.Err() != nil {
		return nil
	}
	return err
}

func (a *app) cmdToken(args []string) error {
	fs := a.newFlagSet("token", "token [-copy]")
	copyIt := fs.Bool("copy", false, "copy the token to the clipboard instead of printing it")
	if err := fs.parse(args, false); err != nil {
		return err
	}
	inst, err := resolveInstance()
	if err != nil {
		return err
	}
	token, err := inst.token()
	if err != nil {
		return err
	}
	if !*copyIt {
		fmt.Fprintln(a.stdout, token)
		return nil
	}
	name, cmdArgs, ok := a.clipboardCommand()
	if !ok {
		return errors.New("no clipboard tool found (pbcopy, wl-copy, xclip or xsel); run 'whats-bridge token' to print it")
	}
	cmd := exec.Command(name, cmdArgs...)
	cmd.Stdin = strings.NewReader(token)
	if out, err := cmd.CombinedOutput(); err != nil {
		return runErr(string(out), err)
	}
	a.ok("token copied to the clipboard, paste it in the dashboard")
	return nil
}

// clipboardCommand finds a clipboard writer on this platform.
func (a *app) clipboardCommand() (string, []string, bool) {
	candidates := [][]string{{"pbcopy"}}
	if a.goos != "darwin" {
		candidates = [][]string{{"wl-copy"}, {"xclip", "-selection", "clipboard"}, {"xsel", "--clipboard", "--input"}}
	}
	for _, c := range candidates {
		if path, err := a.lookPath(c[0]); err == nil {
			return path, c[1:], true
		}
	}
	return "", nil, false
}

func (a *app) cmdOpen(args []string) error {
	fs := a.newFlagSet("open", "open")
	if err := fs.parse(args, false); err != nil {
		return err
	}
	inst, err := resolveInstance()
	if err != nil {
		return err
	}
	ctx := context.Background()
	if !a.healthy(ctx, inst) {
		return errors.New("the daemon is not running, run: whats-bridge start")
	}
	token, _ := inst.token()
	if err := a.openURL(ctx, dashboardLink(inst, token)); err != nil {
		// Never print the link with the token: it would end up in the terminal history.
		a.say("   open in the browser: %s", inst.DashboardURL())
		return err
	}
	a.ok("dashboard opened")
	return nil
}

// dashboardLink carries the token in the fragment, which the browser never sends to the
// server; the dashboard stores it and clears the address bar.
func dashboardLink(inst *instance, token string) string {
	if token == "" {
		return inst.DashboardURL()
	}
	return inst.DashboardURL() + "#token=" + token
}

func (a *app) openURL(ctx context.Context, url string) error {
	opener := "open"
	if a.goos != "darwin" {
		opener = "xdg-open"
	}
	if _, err := a.lookPath(opener); err != nil {
		return fmt.Errorf("%s not found", opener)
	}
	return runErr(a.run(ctx, opener, url))
}

func (a *app) cmdLogs(args []string) error {
	fs := a.newFlagSet("logs", "logs [-n lines] [-no-follow]")
	lines := fs.Int("n", 50, "lines to show from the end of each log")
	noFollow := fs.Bool("no-follow", false, "print and exit instead of following")
	if err := fs.parse(args, false); err != nil {
		return err
	}
	inst, err := resolveInstance()
	if err != nil {
		return err
	}
	files := existingLogs(inst)
	if len(files) == 0 {
		a.warn("no logs yet in %s", inst.LogDir)
		if a.goos == "linux" {
			a.say("   under systemd: journalctl --user -u %s -f", strings.TrimSuffix(systemdUnitName(inst.Port), ".service"))
		}
		return nil
	}
	tailArgs := []string{"-n", fmt.Sprint(*lines)}
	if !*noFollow {
		tailArgs = append(tailArgs, "-F")
	}
	cmd := exec.Command("tail", append(tailArgs, files...)...)
	cmd.Stdout = a.stdout
	cmd.Stderr = a.stderr
	ctx, cancel := signalContext()
	defer cancel()
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		<-ctx.Done()
		if cmd.Process != nil {
			_ = cmd.Process.Signal(syscall.SIGTERM)
		}
	}()
	if err := cmd.Wait(); err != nil && ctx.Err() == nil {
		return err
	}
	return nil
}

// existingLogs lists the daemon log, the detached stdout and the launchd files.
func existingLogs(inst *instance) []string {
	var out []string
	for _, name := range []string{"daemon.log", "stdout.log", "launchd.out.log", "launchd.err.log"} {
		p := filepath.Join(inst.LogDir, name)
		if fileExists(p) {
			out = append(out, p)
		}
	}
	return out
}

var (
	plistProgramRe = regexp.MustCompile(`(?s)<key>ProgramArguments</key>\s*<array>\s*<string>([^<]*)</string>`)
	unitExecRe     = regexp.MustCompile(`(?m)^ExecStart="((?:[^"\\]|\\.)*)"`)
)

// serviceBinary reads the binary path back from a generated service file.
func serviceBinary(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	if m := plistProgramRe.FindSubmatch(data); m != nil {
		r := strings.NewReplacer("&lt;", "<", "&gt;", ">", "&quot;", `"`, "&apos;", "'", "&amp;", "&")
		return r.Replace(string(m[1]))
	}
	if m := unitExecRe.FindSubmatch(data); m != nil {
		r := strings.NewReplacer(`\\`, `\`, `\"`, `"`, "%%", "%")
		return r.Replace(string(m[1]))
	}
	return ""
}

// executablePath is the absolute path of the running binary. Symlinks are kept where the
// OS reports them, so a service follows a package manager link across upgrades.
func executablePath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Abs(exe)
}
