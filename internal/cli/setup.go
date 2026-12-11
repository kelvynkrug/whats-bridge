package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/config"
)

const (
	defaultModelName = "large-v3-turbo"
	defaultModelFile = "ggml-" + defaultModelName + ".bin"
	modelBaseURL     = "https://huggingface.co/ggerganov/whisper.cpp/resolve/main"
)

// modelSizes are approximate download sizes, shown before asking.
var modelSizes = map[string]string{
	"large-v3-turbo":      "about 1.6 GB",
	"large-v3-turbo-q5_0": "about 550 MB",
	"medium":              "about 1.5 GB",
	"small":               "about 470 MB",
	"base":                "about 140 MB",
	"tiny":                "about 75 MB",
}

var modelNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// modelURL is the download address of a ggml model by name.
func modelURL(name string) string {
	return modelBaseURL + "/ggml-" + name + ".bin"
}

func (a *app) cmdSetup(args []string) error {
	fs := a.newFlagSet("setup", "setup [-model NAME | -no-model] [-yes]")
	model := fs.String("model", defaultModelName, "whisper model to download (large-v3-turbo, small, base...)")
	noModel := fs.Bool("no-model", false, "skip the model download")
	yes := fs.Bool("yes", false, "download the model without asking")
	if err := fs.parse(args, false); err != nil {
		return err
	}
	if !modelNameRe.MatchString(*model) {
		return usageError{msg: "invalid model name: " + *model}
	}
	inst, err := resolveInstance()
	if err != nil {
		return err
	}

	a.say("1/3 state folder")
	for _, d := range []string{inst.Home, inst.LogDir, filepath.Join(inst.Home, "media"), filepath.Join(inst.Home, "models")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	if err := os.Chmod(inst.Home, 0o700); err != nil {
		a.warn("could not chmod 700 %s: %v", inst.Home, err)
	}
	a.ok("%s (mode 700)", inst.Home)

	a.say("2/3 media tools")
	missing := []string{}
	for _, t := range []struct{ name, bin string }{
		{"ffmpeg", envOr("FFMPEG_BIN", "ffmpeg")},
		{"whisper-cli", envOr("WHISPER_BIN", "whisper-cli")},
	} {
		if path, err := a.lookPath(t.bin); err == nil {
			a.ok("%s: %s", t.name, path)
		} else {
			missing = append(missing, t.name)
		}
	}
	if len(missing) > 0 {
		a.warn("missing: %s", strings.Join(missing, ", "))
		if a.goos == "darwin" {
			a.say("   install with: brew install ffmpeg whisper-cpp")
		} else {
			a.say("   install ffmpeg with your package manager and build whisper-cli from https://github.com/ggml-org/whisper.cpp")
		}
		a.say("   Without them everything else works, but audio and video are not transcribed.")
	}

	a.say("3/3 transcription model")
	if err := a.setupModel(inst, *model, *noModel, *yes); err != nil {
		return err
	}

	a.say("")
	a.say("Next steps:")
	prefix := ""
	if !isDefaultHome(inst.Home, a.homeDir) {
		prefix = "WA_BRIDGE_HOME=" + shellQuote(inst.Home) + " "
	}
	a.say("  1. %swhats-bridge start      start the daemon (or: %swhats-bridge service install)", prefix, prefix)
	a.say("  2. %swhats-bridge pair       scan the QR code: WhatsApp > Linked devices > Link a device", prefix)
	a.say("  3. register the MCP server in your agent, for example:")
	a.say("     %s", mcpAddCommand(inst, a.homeDir))
	a.say("")
	return nil
}

// mcpAddCommand is the Claude Code registration line for this instance.
func mcpAddCommand(inst *instance, userHome string) string {
	var env []string
	if !isDefaultHome(inst.Home, userHome) {
		env = append(env, "-e WA_BRIDGE_HOME="+shellQuote(inst.Home))
	}
	if inst.Port != config.DefaultPort {
		env = append(env, "-e WA_BRIDGE_URL="+inst.URL())
	}
	cmd := "claude mcp add whatsapp --scope user -e WA_AGENT_NAME=claude-code"
	if len(env) > 0 {
		cmd += " " + strings.Join(env, " ")
	}
	return cmd + " -- whats-bridge mcp"
}

func (a *app) setupModel(inst *instance, name string, skip, yes bool) error {
	path := config.ExpandHome(os.Getenv("WHISPER_MODEL"))
	custom := path != ""
	if !custom {
		path = filepath.Join(inst.Home, "models", "ggml-"+name+".bin")
	}
	if fileExists(path) {
		a.ok("model already present: %s", path)
		return nil
	}
	if skip {
		a.warn("model download skipped; audio is not transcribed until %s exists", path)
		return nil
	}
	if custom {
		a.warn("WHISPER_MODEL points to %s, which does not exist; fix it or remove it from the .env", path)
		return nil
	}
	url := modelURL(name)
	size := modelSizes[name]
	if size == "" {
		size = "size unknown"
	}
	a.say("   %s", url)
	a.say("   %s, saved to %s", size, path)
	if !yes {
		if !a.isTTY() {
			a.warn("no interactive terminal: run 'whats-bridge setup -yes' to download it")
			return nil
		}
		if !a.confirm("download it now?") {
			a.warn("model not downloaded; run 'whats-bridge setup' again when you want it")
			return nil
		}
	}
	ctx, cancel := signalContext()
	defer cancel()
	if err := downloadFile(ctx, a.httpClient, url, path, a.stderr); err != nil {
		return fmt.Errorf("model download failed (run setup again to resume, or choose a smaller one with -model small): %w", err)
	}
	a.ok("model saved to %s", path)
	if name != defaultModelName {
		if err := appendEnv(filepath.Join(inst.Home, ".env"), "WHISPER_MODEL", path); err != nil {
			return err
		}
		a.ok("WHISPER_MODEL written to %s", filepath.Join(inst.Home, ".env"))
	}
	return nil
}

// appendEnv adds KEY=value to a .env file, creating it with mode 600.
func appendEnv(path, key, value string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = fmt.Fprintf(f, "\n%s=%s\n", key, value)
	return err
}

// downloadFile downloads url to dest through dest.part, resuming a previous partial
// download, and prints progress to progress.
func downloadFile(ctx context.Context, client *http.Client, url, dest string, progress io.Writer) error {
	part := dest + ".part"
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	var offset int64
	if info, err := os.Stat(part); err == nil {
		offset = info.Size()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	if offset > 0 {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(offset, 10)+"-")
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	flags := os.O_CREATE | os.O_WRONLY
	switch resp.StatusCode {
	case http.StatusPartialContent:
		flags |= os.O_APPEND
	case http.StatusOK:
		offset = 0
		flags |= os.O_TRUNC
	case http.StatusRequestedRangeNotSatisfiable:
		// The partial file is already complete.
		return os.Rename(part, dest)
	default:
		return fmt.Errorf("download answered %s", resp.Status)
	}
	total := int64(-1)
	if resp.ContentLength >= 0 {
		total = offset + resp.ContentLength
	}
	f, err := os.OpenFile(part, flags, 0o600)
	if err != nil {
		return err
	}
	pw := &progressWriter{out: progress, done: offset, total: total}
	_, copyErr := io.Copy(io.MultiWriter(f, pw), resp.Body)
	pw.finish()
	if err := f.Close(); err != nil && copyErr == nil {
		copyErr = err
	}
	if copyErr != nil {
		return copyErr
	}
	if total >= 0 && pw.done != total {
		return errors.New("download ended early")
	}
	return os.Rename(part, dest)
}

// progressWriter prints download progress at most a few times a second.
type progressWriter struct {
	out   io.Writer
	done  int64
	total int64
	last  time.Time
}

func (p *progressWriter) Write(b []byte) (int, error) {
	p.done += int64(len(b))
	if time.Since(p.last) >= 250*time.Millisecond {
		p.last = time.Now()
		p.print()
	}
	return len(b), nil
}

func (p *progressWriter) print() {
	if p.out == nil {
		return
	}
	if p.total > 0 {
		fmt.Fprintf(p.out, "\r   %s / %s (%d%%)   ", humanBytes(p.done), humanBytes(p.total), p.done*100/p.total)
		return
	}
	fmt.Fprintf(p.out, "\r   %s   ", humanBytes(p.done))
}

func (p *progressWriter) finish() {
	p.print()
	if p.out != nil {
		fmt.Fprintln(p.out)
	}
}
