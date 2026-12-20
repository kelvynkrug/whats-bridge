package cli

import (
	"context"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/config"
)

// checkLevel is the outcome of one doctor check.
type checkLevel int

const (
	levelOK checkLevel = iota
	levelWarn
	levelFail
)

// check is one line of the doctor report, with the fix when something is wrong.
type check struct {
	Level   checkLevel
	Message string
	Fix     string
}

// serviceView is the service state as doctor sees it.
type serviceView struct {
	Supported bool
	Kind      string
	Name      string
	Installed bool
	Loaded    bool
	Binary    string
}

// doctorInput is everything the checks read, injected so they can be tested.
type doctorInput struct {
	Version    string
	Executable string
	GoVersion  string
	Platform   string

	Home      string
	Port      int
	TokenPath string
	// TokenFromEnv is set when WA_BRIDGE_TOKEN overrides the token file.
	TokenFromEnv bool
	// AutoReplyTokenPath is the autoreply mode's token, checked only when it exists.
	AutoReplyTokenPath string

	FFmpegBin    string
	WhisperBin   string
	WhisperModel string

	Stat     func(string) (fs.FileInfo, error)
	LookPath func(string) (string, error)

	// Health is the daemon /health answer, nil when nothing answers.
	Health *healthResponse
	// Status is the daemon /status answer, nil when unavailable.
	Status *statusResponse
	// PortFree reports whether nothing listens on the port.
	PortFree bool

	Service serviceView
}

// doctorChecks runs every check. It never touches the network or the disk except
// through the injected functions.
func doctorChecks(in doctorInput) []check {
	var out []check
	add := func(level checkLevel, msg, fix string) {
		out = append(out, check{Level: level, Message: msg, Fix: fix})
	}

	add(levelOK, fmt.Sprintf("whats-bridge %s (%s)", in.Version, in.Executable), "")
	add(levelOK, fmt.Sprintf("Go runtime %s on %s", in.GoVersion, in.Platform), "")

	// State folder.
	if info, err := in.Stat(in.Home); err != nil {
		add(levelWarn, "state folder missing: "+in.Home, "whats-bridge setup")
	} else if mode := info.Mode().Perm(); mode != 0o700 {
		add(levelWarn, fmt.Sprintf("state folder %s has mode %o (expected 700)", in.Home, mode), "chmod 700 "+shellQuote(in.Home))
	} else {
		add(levelOK, "state folder "+in.Home+" with mode 700", "")
	}

	// The state folder of a Baileys-based bridge holds its credentials in auth/.
	if info, err := in.Stat(filepath.Join(in.Home, "auth")); err == nil && info.IsDir() {
		add(levelFail, "this state folder holds a Baileys auth/ folder; the daemon refuses to start here",
			"use a separate folder for whats-bridge (the default is ~/"+config.DefaultHomeName+") and import with 'whats-bridge import -from "+shellQuote(in.Home)+"'")
	}

	// Session.
	sessionDB := filepath.Join(in.Home, "session.db")
	if info, err := in.Stat(sessionDB); err != nil {
		add(levelWarn, "no session yet: the device is not paired", "whats-bridge start && whats-bridge pair")
	} else {
		bad := []string{}
		for _, suffix := range []string{"", "-wal", "-shm"} {
			p := sessionDB + suffix
			fi := info
			if suffix != "" {
				if fi, err = in.Stat(p); err != nil {
					continue
				}
			}
			if fi.Mode().Perm() != 0o600 {
				bad = append(bad, fmt.Sprintf("%s (%o)", filepath.Base(p), fi.Mode().Perm()))
			}
		}
		if len(bad) > 0 {
			add(levelWarn, "session files readable by others: "+strings.Join(bad, ", "),
				"chmod 600 "+shellQuote(sessionDB)+"* (the daemon also fixes it at boot)")
		} else {
			add(levelOK, "session.db present with mode 600", "")
		}
	}

	// Token.
	if in.TokenFromEnv {
		add(levelOK, "API token from WA_BRIDGE_TOKEN", "")
	} else if info, err := in.Stat(in.TokenPath); err != nil {
		add(levelWarn, "no API token yet", "start the daemon once: whats-bridge start")
	} else if info.Mode().Perm() != 0o600 {
		add(levelWarn, fmt.Sprintf("token has mode %o (expected 600)", info.Mode().Perm()), "chmod 600 "+shellQuote(in.TokenPath))
	} else {
		add(levelOK, "API token present with mode 600", "")
	}
	if in.AutoReplyTokenPath != "" {
		if info, err := in.Stat(in.AutoReplyTokenPath); err == nil {
			if perm := info.Mode().Perm(); perm != 0o600 {
				add(levelWarn, fmt.Sprintf("autoreply-token has mode %o (expected 600)", perm),
					"chmod 600 "+shellQuote(in.AutoReplyTokenPath)+" (the daemon also fixes it at boot)")
			} else {
				add(levelOK, "autoreply token present with mode 600", "")
			}
		}
	}

	// Media tools.
	mediaFix := "brew install ffmpeg whisper-cpp"
	if !strings.HasPrefix(in.Platform, "darwin") {
		mediaFix = "install ffmpeg with your package manager and build whisper-cli from https://github.com/ggml-org/whisper.cpp"
	}
	for _, tool := range []struct{ name, bin, env string }{
		{"ffmpeg", in.FFmpegBin, "FFMPEG_BIN"},
		{"ffprobe", ffprobeBin(in.FFmpegBin), "FFMPEG_BIN"},
		{"whisper-cli", in.WhisperBin, "WHISPER_BIN"},
	} {
		if path, err := in.LookPath(tool.bin); err == nil {
			add(levelOK, tool.name+": "+path, "")
		} else {
			add(levelWarn, tool.name+" not found ("+tool.bin+"): media is not transcribed",
				mediaFix+", or set "+tool.env+" in the .env")
		}
	}
	if info, err := in.Stat(in.WhisperModel); err != nil {
		add(levelWarn, "whisper model missing: "+in.WhisperModel, "whats-bridge setup (or set WHISPER_MODEL to an existing ggml model)")
	} else {
		add(levelOK, fmt.Sprintf("whisper model %s (%s)", filepath.Base(in.WhisperModel), humanBytes(info.Size())), "")
	}

	// Port and daemon.
	url := "http://" + config.Host + ":" + strconv.Itoa(in.Port)
	switch {
	case in.Health != nil && !sameTokenPath(in.Health.Account.TokenPath, in.TokenPath):
		msg := fmt.Sprintf("another daemon answers on %s (state of %s)", url, filepath.Dir(in.Health.Account.TokenPath))
		if looksLikeOldBridge(in.Health, in.Status, in.Stat) {
			msg = fmt.Sprintf("the earlier Node.js bridge answers on %s (%s)", url, filepath.Dir(in.Health.Account.TokenPath))
		}
		add(levelWarn, msg, "give this instance its own port (WA_BRIDGE_PORT in "+shellQuote(filepath.Join(in.Home, ".env"))+") or check WA_BRIDGE_HOME")
	case in.Health != nil:
		add(levelOK, fmt.Sprintf("daemon answers on %s (version %s, session %s)", url, in.Health.Version, in.Health.Session.State), "")
		if in.Status != nil && in.Status.SchemaVersion > 0 {
			add(levelOK, fmt.Sprintf("database schema version %d", in.Status.SchemaVersion), "")
		}
		if in.Health.Version != "" && in.Version != "" && in.Health.Version != in.Version {
			add(levelWarn, fmt.Sprintf("the running daemon is version %s, this binary is %s", in.Health.Version, in.Version), "whats-bridge restart")
		}
	case in.PortFree:
		add(levelWarn, fmt.Sprintf("daemon not running (port %d is free)", in.Port), "whats-bridge start")
	default:
		add(levelFail, fmt.Sprintf("port %d is in use by a process that does not answer /health", in.Port),
			fmt.Sprintf("find it with: lsof -nP -iTCP:%d -sTCP:LISTEN", in.Port))
	}

	// Service.
	switch {
	case !in.Service.Supported:
		add(levelOK, "no service manager on this platform (manual start or Docker)", "")
	case in.Service.Loaded:
		msg := fmt.Sprintf("service %s loaded in %s", in.Service.Name, in.Service.Kind)
		if in.Service.Binary != "" {
			msg += " (" + in.Service.Binary + ")"
		}
		add(levelOK, msg, "")
		if in.Service.Binary != "" && in.Executable != "" && filepath.Clean(in.Service.Binary) != filepath.Clean(in.Executable) {
			add(levelWarn, "the service runs a different binary than this one", "whats-bridge service install (from the binary you want to run)")
		}
	case in.Service.Installed:
		add(levelWarn, fmt.Sprintf("service %s installed but not loaded", in.Service.Name), "whats-bridge start")
	default:
		add(levelOK, "no service installed (the daemon does not start at login)", "")
	}
	return out
}

// looksLikeOldBridge tells the earlier Node.js bridge apart: its /status reports "node", and
// its state folder holds auth/.
func looksLikeOldBridge(h *healthResponse, st *statusResponse, stat func(string) (fs.FileInfo, error)) bool {
	if st != nil && st.Node != nil {
		return true
	}
	if h == nil || h.Account.TokenPath == "" {
		return false
	}
	info, err := stat(filepath.Join(filepath.Dir(h.Account.TokenPath), "auth"))
	return err == nil && info.IsDir()
}

func (a *app) cmdDoctor(args []string) error {
	fs := a.newFlagSet("doctor", "doctor")
	if err := fs.parse(args, false); err != nil {
		return err
	}
	inst, err := resolveInstance()
	if err != nil {
		return err
	}
	ctx := context.Background()
	exe, _ := a.executable()
	token, _ := inst.token()
	c := a.client(inst, token)

	in := doctorInput{
		Version:            a.version,
		Executable:         exe,
		GoVersion:          runtime.Version(),
		Platform:           a.goos + "/" + runtime.GOARCH,
		Home:               inst.Home,
		Port:               inst.Port,
		TokenPath:          inst.TokenPath,
		TokenFromEnv:       os.Getenv("WA_BRIDGE_TOKEN") != "",
		AutoReplyTokenPath: filepath.Join(inst.Home, "autoreply-token"),
		FFmpegBin:          envOr("FFMPEG_BIN", "ffmpeg"),
		WhisperBin:         envOr("WHISPER_BIN", "whisper-cli"),
		WhisperModel:       config.ExpandHome(envOr("WHISPER_MODEL", filepath.Join(inst.Home, "models", defaultModelFile))),
		Stat:               os.Stat,
		LookPath:           a.lookPath,
	}
	if h, err := c.health(ctx); err == nil {
		in.Health = h
		if token != "" {
			in.Status, _ = c.status(ctx)
		}
	} else {
		in.PortFree = portFree(inst.Port)
	}
	if svc, err := a.serviceFor(inst); err == nil {
		in.Service = serviceView{Supported: true, Kind: svc.Kind(), Name: svc.Name(), Installed: svc.Installed(), Loaded: svc.Loaded(ctx)}
		if in.Service.Installed {
			in.Service.Binary = serviceBinary(svc.Path())
		}
	}

	a.say("")
	a.say("whats-bridge doctor (%s, port %d)", inst.Home, inst.Port)
	failed := printChecks(a, doctorChecks(in))
	a.say("")
	if failed {
		return silentError{}
	}
	return nil
}

// printChecks prints the report and tells whether any check failed.
func printChecks(a *app, checks []check) bool {
	failed := false
	for _, c := range checks {
		switch c.Level {
		case levelOK:
			a.ok("%s", c.Message)
		case levelWarn:
			a.warn("%s", c.Message)
		case levelFail:
			failed = true
			fmt.Fprintf(a.stdout, "✗ %s\n", c.Message)
		}
		if c.Fix != "" {
			a.say("    fix: %s", c.Fix)
		}
	}
	return failed
}

// portFree reports whether nothing listens on 127.0.0.1:port.
func portFree(port int) bool {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(config.Host, strconv.Itoa(port)), 500*time.Millisecond)
	if err != nil {
		return true
	}
	_ = conn.Close()
	return false
}

func envOr(name, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return fallback
}

func humanBytes(n int64) string {
	const unit = 1000
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "kMGTPE"[exp])
}

// shellQuote quotes a path for a copy-pasteable command.
func shellQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\n'\"\\$`!*?[](){};&|<>#~") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

var ffmpegNameRe = regexp.MustCompile(`(?i)ffmpeg`)

// ffprobeBin derives the ffprobe binary from the ffmpeg one, like the media package does,
// without pulling the media package (and the WhatsApp client) into the CLI.
func ffprobeBin(ffmpegBin string) string {
	dir, base := filepath.Dir(ffmpegBin), filepath.Base(ffmpegBin)
	if loc := ffmpegNameRe.FindStringIndex(base); loc != nil {
		base = base[:loc[0]] + "ffprobe" + base[loc[1]:]
	}
	if dir == "." {
		return base
	}
	return filepath.Join(dir, base)
}
