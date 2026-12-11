package cli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

func (a *app) cmdStatus(args []string) error {
	fs := a.newFlagSet("status [-quiet]", "status [-quiet]")
	quiet := fs.Bool("quiet", false, "print nothing; exit 0 only when the daemon answers /health (for health checks)")
	if err := fs.parse(args, false); err != nil {
		return err
	}
	inst, err := resolveInstance()
	if err != nil {
		return err
	}
	ctx := context.Background()
	if *quiet {
		h, err := a.client(inst, "").health(ctx)
		if err != nil || !h.OK {
			return silentError{}
		}
		return nil
	}
	return a.printStatus(ctx, inst)
}

// sessionLine describes the WhatsApp session for humans.
func sessionLine(state domain.SessionStatus, s *domain.SessionState) (level, text string) {
	switch state {
	case domain.SessionOpen:
		text = "whatsapp: connected"
		if s != nil && s.Me != nil {
			text += " as " + describeMe(s)
		}
		return "ok", text
	case domain.SessionPairing:
		return "warn", "whatsapp: waiting for pairing, run 'whats-bridge pair' and scan the QR code"
	case domain.SessionConnecting:
		return "warn", "whatsapp: connecting..."
	case domain.SessionClose:
		text = "whatsapp: disconnected"
		if s != nil && s.LastError != nil && *s.LastError != "" {
			text += " (" + *s.LastError + ")"
		}
		return "fail", text + "; see 'whats-bridge doctor' and 'whats-bridge logs'"
	}
	return "warn", "whatsapp: " + string(state)
}

// printStatus prints process, service and session state. It fails when the daemon does
// not answer, so scripts can rely on the exit status.
func (a *app) printStatus(ctx context.Context, inst *instance) error {
	token, _ := inst.token()
	c := a.client(inst, token)
	h, herr := c.health(ctx)

	var st *statusResponse
	var sess *domain.SessionState
	if herr == nil && token != "" {
		st, _ = c.status(ctx)
		if h.Session.State != domain.SessionPairing {
			sess, _ = c.session(ctx)
		}
	}

	a.say("")
	a.say("whats-bridge (%s, port %d)", inst.Home, inst.Port)
	pid := 0
	if st != nil && st.Node == nil {
		pid = st.PID
	}
	if pid == 0 {
		pid = a.processPID(ctx, inst)
	}
	if pid > 0 {
		version := ""
		if st != nil && st.Version != "" {
			version = ", version " + st.Version
		}
		a.ok("process: running (pid %d%s)", pid, version)
	} else if herr == nil {
		a.warn("process: something answers on %s but it is not this instance", inst.URL())
	} else {
		a.line("fail", "process: stopped")
	}

	if svc, err := a.serviceFor(inst); err == nil {
		switch {
		case svc.Installed() && svc.Loaded(ctx):
			a.ok("service: %s (%s)", svc.Kind(), svc.Name())
		case svc.Installed():
			a.warn("service: installed but not loaded (whats-bridge start)")
		}
	}

	if herr != nil {
		a.line("fail", "whatsapp: the daemon does not answer on %s", inst.URL())
	} else {
		state := h.Session.State
		if sess != nil {
			state = sess.State
		}
		level, text := sessionLine(state, sess)
		a.line(level, "%s", text)
		if !sameTokenPath(h.Account.TokenPath, inst.TokenPath) {
			a.warn("the daemon on this port uses %s, not this state folder: %s",
				h.Account.TokenPath, inst.Home)
		}
	}
	a.say("   dashboard: %s", inst.DashboardURL())
	a.say("   logs:      %s", inst.LogFile)
	a.say("")
	if herr != nil {
		return silentError{}
	}
	return nil
}

func (a *app) line(level, format string, args ...any) {
	switch level {
	case "ok":
		a.ok(format, args...)
	case "fail":
		fmt.Fprintf(a.stdout, "✗ "+format+"\n", args...)
	default:
		a.warn(format, args...)
	}
}

func (a *app) cmdService(args []string) error {
	sub := "status"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	fs := a.newFlagSet("service", "service install|status|uninstall")
	if err := fs.parse(args, false); err != nil {
		return err
	}
	inst, err := resolveInstance()
	if err != nil {
		return err
	}
	ctx := context.Background()
	switch sub {
	case "install":
		return a.serviceInstall(ctx, inst)
	case "uninstall":
		return a.serviceUninstall(ctx, inst)
	case "status":
		return a.serviceStatus(ctx, inst)
	}
	fs.Usage()
	return usageError{msg: "unknown service command: " + sub}
}

func (a *app) serviceInstall(ctx context.Context, inst *instance) error {
	svc, err := a.serviceFor(inst)
	if err != nil {
		return err
	}
	binary, err := a.executable()
	if err != nil {
		return err
	}
	if isTemporaryBinary(binary) {
		return fmt.Errorf("%s looks like a temporary build (go run); install the binary first (go install or make build) and run 'service install' from it", binary)
	}
	if svc.Kind() == "systemd" {
		if _, err := a.lookPath("systemctl"); err != nil {
			return errors.New("systemctl not found: this system does not run systemd")
		}
	}

	if svc.Loaded(ctx) {
		a.say("updating the service (%s)...", svc.Name())
	} else {
		a.say("installing the service (%s)...", svc.Name())
	}
	// A daemon started by hand must exit first, so two processes never share the session.
	if a.processPID(ctx, inst) > 0 && !svc.Loaded(ctx) {
		if err := a.stopProcess(ctx, inst); err != nil {
			return err
		}
	}
	if err := svc.Install(ctx, svc.Render(binary)); err != nil {
		return fmt.Errorf("could not install the service: %w", err)
	}
	if a.waitFor(serviceTimeout, func() bool { return a.healthy(ctx, inst) }) {
		a.ok("service installed: starts at login and restarts if it stops")
		a.say("   file: %s", svc.Path())
		if svc.Kind() == "systemd" {
			a.say("   to keep it running without an open session: loginctl enable-linger \"$USER\"")
		}
		return a.printStatus(ctx, inst)
	}
	a.fail("the service did not answer in %s, see: whats-bridge logs", serviceTimeout)
	return silentError{}
}

func (a *app) serviceUninstall(ctx context.Context, inst *instance) error {
	svc, err := a.serviceFor(inst)
	if err != nil {
		return err
	}
	if !svc.Installed() && !svc.Loaded(ctx) {
		a.warn("the service was not installed")
		return nil
	}
	a.say("removing the service (%s)...", svc.Name())
	if err := svc.Uninstall(ctx); err != nil {
		return err
	}
	if !a.waitStopped(ctx, inst) {
		a.warn("the process has not exited yet, check with 'whats-bridge status'")
	}
	a.ok("service removed; the daemon no longer starts on its own (use 'whats-bridge start')")
	return nil
}

func (a *app) serviceStatus(ctx context.Context, inst *instance) error {
	svc, err := a.serviceFor(inst)
	if err != nil {
		a.warn("%v", err)
		return nil
	}
	a.say("")
	a.say("service %s (%s)", svc.Name(), svc.Kind())
	switch {
	case svc.Loaded(ctx):
		a.ok("loaded in %s", svc.Kind())
	case svc.Installed():
		a.warn("installed but not loaded (whats-bridge start)")
	default:
		a.warn("not installed (whats-bridge service install)")
	}
	if svc.Installed() {
		a.say("   file:   %s", svc.Path())
		if bin := serviceBinary(svc.Path()); bin != "" {
			a.say("   binary: %s", bin)
		}
	}
	a.say("   state:  %s", inst.Home)
	a.say("")
	return nil
}

// isTemporaryBinary detects a binary built by go run or go test, which disappears.
func isTemporaryBinary(path string) bool {
	return strings.Contains(path, string(filepath.Separator)+"go-build")
}
