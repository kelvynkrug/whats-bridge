package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Timings of the lifecycle commands.
const (
	startTimeout   = 20 * time.Second
	serviceTimeout = 30 * time.Second
	stopTimeout    = 10 * time.Second
	pollInterval   = 500 * time.Millisecond
)

// processPID returns the pid of this instance's daemon, or 0. The pid file wins; without
// it, whoever listens on the port counts only if /health proves it is this instance.
func (a *app) processPID(ctx context.Context, inst *instance) int {
	if pid := readPIDFile(inst.PIDFile); pid > 0 {
		if processAlive(pid) {
			return pid
		}
		_ = os.Remove(inst.PIDFile)
	}
	pid := a.portListenerPID(ctx, inst.Port)
	if pid == 0 {
		return 0
	}
	h, err := a.client(inst, "").health(ctx)
	if err != nil || !sameTokenPath(h.Account.TokenPath, inst.TokenPath) {
		return 0
	}
	return pid
}

// portListenerPID asks lsof who listens on the port; 0 when unknown.
func (a *app) portListenerPID(ctx context.Context, port int) int {
	if _, err := a.lookPath("lsof"); err != nil {
		return 0
	}
	out, _ := a.run(ctx, "lsof", "-nP", "-iTCP:"+strconv.Itoa(port), "-sTCP:LISTEN", "-t")
	sc := bufio.NewScanner(strings.NewReader(out))
	if sc.Scan() {
		pid, _ := strconv.Atoi(strings.TrimSpace(sc.Text()))
		return pid
	}
	return 0
}

// isDaemonPID proves pid is this instance's daemon before it gets a signal. A free
// instance lock means no daemon runs: the pid file is stale and its pid may belong to any
// process now. With the lock held, the port listener must be pid whenever lsof knows it.
func (a *app) isDaemonPID(ctx context.Context, inst *instance, pid int) bool {
	release, err := lockInstance(inst.LockPath)
	if err == nil {
		release()
		return false
	}
	if !errors.Is(err, errLockHeld) {
		return false
	}
	listener := a.portListenerPID(ctx, inst.Port)
	return listener == 0 || listener == pid
}

func sameTokenPath(a, b string) bool {
	return a != "" && filepath.Clean(a) == filepath.Clean(b)
}

func readPIDFile(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

func processAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = p.Signal(syscall.Signal(0))
	return err == nil || errors.Is(err, syscall.EPERM)
}

// healthy reports whether the daemon answers /health.
func (a *app) healthy(ctx context.Context, inst *instance) bool {
	_, err := a.client(inst, "").health(ctx)
	return err == nil
}

// waitFor polls cond every pollInterval until it holds or timeout passes.
func (a *app) waitFor(timeout time.Duration, cond func() bool) bool {
	for waited := time.Duration(0); waited < timeout; waited += pollInterval {
		a.sleep(pollInterval)
		if cond() {
			return true
		}
	}
	return false
}

// waitStopped waits until no process of this instance is left.
func (a *app) waitStopped(ctx context.Context, inst *instance) bool {
	if a.processPID(ctx, inst) == 0 && !a.healthy(ctx, inst) {
		return true
	}
	return a.waitFor(stopTimeout*2, func() bool {
		return a.processPID(ctx, inst) == 0 && !a.healthy(ctx, inst)
	})
}

// installedService returns the service of the instance when its file exists.
func (a *app) installedService(inst *instance) serviceManager {
	svc, err := a.serviceFor(inst)
	if err != nil || !svc.Installed() {
		return nil
	}
	return svc
}

func (a *app) cmdStart(args []string) error {
	fs := a.newFlagSet("start", "start")
	if err := fs.parse(args, false); err != nil {
		return err
	}
	ctx := context.Background()
	inst, err := resolveInstance()
	if err != nil {
		return err
	}
	if svc := a.installedService(inst); svc != nil {
		return a.serviceStart(ctx, inst, svc)
	}
	if pid := a.processPID(ctx, inst); pid > 0 {
		a.warn("the daemon is already running (pid %d), nothing to do", pid)
		return a.printStatus(ctx, inst)
	}
	if a.healthy(ctx, inst) {
		return fmt.Errorf("something else already answers on %s: check with 'whats-bridge doctor'", inst.URL())
	}
	return a.startDetached(ctx, inst)
}

// startDetached runs "whats-bridge daemon" in its own session, like nohup, and records
// its pid in the state folder.
func (a *app) startDetached(ctx context.Context, inst *instance) error {
	exe, err := a.executable()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(inst.LogDir, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(inst.Home, 0o700)
	out, err := os.OpenFile(inst.OutFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()

	a.say("starting whats-bridge...")
	cmd := exec.Command(exe, "daemon")
	cmd.Dir = inst.Home
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	pid := cmd.Process.Pid
	if err := os.WriteFile(inst.PIDFile, []byte(strconv.Itoa(pid)+"\n"), 0o600); err != nil {
		return err
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()

	up := a.waitFor(startTimeout, func() bool {
		select {
		case <-exited:
			return true
		default:
		}
		return a.healthy(ctx, inst)
	})
	select {
	case <-exited:
		up = false
	default:
	}
	if up {
		a.ok("daemon is up (pid %d)", pid)
		return a.printStatus(ctx, inst)
	}
	_ = os.Remove(inst.PIDFile)
	a.fail("the daemon did not answer in %s, see: whats-bridge logs", startTimeout)
	a.printTail(inst.OutFile, 20)
	return silentError{}
}

func (a *app) serviceStart(ctx context.Context, inst *instance, svc serviceManager) error {
	if !svc.Loaded(ctx) {
		// A daemon started by hand on the same instance would make the service start a
		// second process, which reaches the session before failing on the port.
		if pid := a.processPID(ctx, inst); pid > 0 {
			if err := a.stopProcess(ctx, inst); err != nil {
				return err
			}
		}
	}
	if err := svc.Start(ctx); err != nil {
		return fmt.Errorf("could not start the service %s: %w", svc.Name(), err)
	}
	if a.waitFor(serviceTimeout, func() bool { return a.healthy(ctx, inst) }) {
		a.ok("daemon is up through the service (%s)", svc.Name())
		return a.printStatus(ctx, inst)
	}
	a.fail("the service did not answer in %s, see: whats-bridge logs", serviceTimeout)
	a.printTail(filepath.Join(inst.LogDir, "launchd.err.log"), 20)
	return silentError{}
}

func (a *app) cmdStop(args []string) error {
	fs := a.newFlagSet("stop", "stop")
	if err := fs.parse(args, false); err != nil {
		return err
	}
	ctx := context.Background()
	inst, err := resolveInstance()
	if err != nil {
		return err
	}
	return a.stop(ctx, inst)
}

func (a *app) stop(ctx context.Context, inst *instance) error {
	if svc := a.installedService(inst); svc != nil && svc.Loaded(ctx) {
		a.say("stopping the service (%s)...", svc.Name())
		if err := svc.Stop(ctx); err != nil {
			return err
		}
		if !a.waitStopped(ctx, inst) {
			a.warn("the process has not exited yet, check with 'whats-bridge status'")
		}
		a.ok("stopped. The service comes back at the next login or with 'whats-bridge start'")
		if a.processPID(ctx, inst) > 0 {
			return a.stopProcess(ctx, inst)
		}
		return nil
	}
	return a.stopProcess(ctx, inst)
}

// stopProcess stops a daemon started outside the service: SIGTERM, then SIGKILL after
// stopTimeout.
func (a *app) stopProcess(ctx context.Context, inst *instance) error {
	pid := a.processPID(ctx, inst)
	if pid == 0 {
		a.warn("the daemon is already stopped")
		_ = os.Remove(inst.PIDFile)
		return nil
	}
	if !a.isDaemonPID(ctx, inst, pid) {
		a.warn("pid %d is not the daemon of this instance (stale pid file), leaving it alone", pid)
		_ = os.Remove(inst.PIDFile)
		return nil
	}
	a.say("stopping the daemon (pid %d)...", pid)
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	_ = p.Signal(syscall.SIGTERM)
	if a.waitFor(stopTimeout, func() bool { return !processAlive(pid) }) {
		_ = os.Remove(inst.PIDFile)
		a.ok("stopped")
		return nil
	}
	a.warn("it did not exit in %s, forcing...", stopTimeout)
	_ = p.Signal(syscall.SIGKILL)
	_ = os.Remove(inst.PIDFile)
	a.ok("stopped (forced)")
	return nil
}

func (a *app) cmdRestart(args []string) error {
	fs := a.newFlagSet("restart", "restart")
	if err := fs.parse(args, false); err != nil {
		return err
	}
	ctx := context.Background()
	inst, err := resolveInstance()
	if err != nil {
		return err
	}
	if svc := a.installedService(inst); svc != nil && svc.Loaded(ctx) {
		old := a.processPID(ctx, inst)
		a.say("restarting the service (%s)...", svc.Name())
		// launchd unloads and loads the service in two steps: a Ctrl-C between them would leave
		// it unloaded. Ignored until the command ends, since signal.Reset does not undo Ignore.
		signal.Ignore(os.Interrupt, syscall.SIGHUP)
		if err := svc.Restart(ctx); err != nil {
			return err
		}
		ok := a.waitFor(serviceTimeout*2, func() bool {
			pid := a.processPID(ctx, inst)
			return pid > 0 && pid != old && a.healthy(ctx, inst)
		})
		if !ok {
			a.fail("the service did not come back in %s, see: whats-bridge logs", serviceTimeout*2)
			return silentError{}
		}
		a.ok("service restarted (pid %d)", a.processPID(ctx, inst))
		return a.printStatus(ctx, inst)
	}
	if err := a.stop(ctx, inst); err != nil {
		return err
	}
	a.sleep(time.Second)
	return a.cmdStart(nil)
}

// printTail prints the last n lines of a file to stderr, if it exists.
func (a *app) printTail(path string, n int) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	fmt.Fprintln(a.stderr, strings.Join(lines, "\n"))
}
