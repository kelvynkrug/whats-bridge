package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/kelvynkrug/whats-bridge/internal/config"
)

func TestQRRoundTripThroughDataURL(t *testing.T) {
	codes := []string{
		"short",
		"2@abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGHIJ,AbCdEfGhIjKlMnOpQrStUvWxYz0123456789+/=,QwErTyUiOpAsDfGhJkLzXcVbNm0123456789+/=,ZxCvBnMaSdFgHjKlQwErTyUiOp0123456789+/=",
		strings.Repeat("x", 300),
	}
	for _, code := range codes {
		png, err := qrcode.Encode(code, qrcode.Medium, 256)
		if err != nil {
			t.Fatal(err)
		}
		q, err := qrcode.New(code, qrcode.Medium)
		if err != nil {
			t.Fatal(err)
		}
		want := q.Bitmap()
		got, err := qrModules("data:image/png;base64," + base64.StdEncoding.EncodeToString(png))
		if err != nil {
			t.Fatalf("decode %d chars: %v", len(code), err)
		}
		if len(got) != len(want) {
			t.Fatalf("%d chars: size %d, want %d", len(code), len(got), len(want))
		}
		for y := range want {
			for x := range want[y] {
				if got[y][x] != want[y][x] {
					t.Fatalf("%d chars: module (%d,%d) differs", len(code), x, y)
				}
			}
		}
		if renderQR(got) != q.ToSmallString(false) {
			t.Fatalf("%d chars: rendering differs from go-qrcode", len(code))
		}
	}
}

func TestQRModulesRejectsGarbage(t *testing.T) {
	for _, in := range []string{"", "data:text/plain;base64,aGk=", "data:image/png;base64,!!!", "data:image/png;base64,aGk="} {
		if _, err := qrModules(in); err == nil {
			t.Errorf("%q: want error", in)
		}
	}
}

// fakeInfo is a minimal fs.FileInfo.
type fakeInfo struct {
	mode fs.FileMode
	size int64
	dir  bool
}

func (f fakeInfo) Name() string       { return "x" }
func (f fakeInfo) Size() int64        { return f.size }
func (f fakeInfo) Mode() fs.FileMode  { return f.mode }
func (f fakeInfo) ModTime() time.Time { return time.Time{} }
func (f fakeInfo) IsDir() bool        { return f.dir }
func (f fakeInfo) Sys() any           { return nil }

func baseDoctor(files map[string]fakeInfo, tools map[string]bool) doctorInput {
	return doctorInput{
		Version: "1.0.0", Executable: "/usr/local/bin/whats-bridge", GoVersion: "go1.26.0", Platform: "darwin/arm64",
		Home: "/h", Port: 7790, TokenPath: "/h/token",
		FFmpegBin: "ffmpeg", WhisperBin: "whisper-cli", WhisperModel: "/h/models/ggml-large-v3-turbo.bin",
		Stat: func(p string) (fs.FileInfo, error) {
			if f, ok := files[p]; ok {
				return f, nil
			}
			return nil, fs.ErrNotExist
		},
		LookPath: func(name string) (string, error) {
			if tools[name] {
				return "/usr/bin/" + name, nil
			}
			return "", errors.New("not found")
		},
		PortFree: true,
		Service:  serviceView{Supported: true, Kind: "launchd", Name: "local.whats-bridge"},
	}
}

func findCheck(checks []check, substr string) *check {
	for i := range checks {
		if strings.Contains(checks[i].Message, substr) {
			return &checks[i]
		}
	}
	return nil
}

func TestDoctorHealthyInstallation(t *testing.T) {
	files := map[string]fakeInfo{
		"/h":                                {mode: 0o700, dir: true},
		"/h/session.db":                     {mode: 0o600},
		"/h/session.db-wal":                 {mode: 0o600},
		"/h/token":                          {mode: 0o600},
		"/h/models/ggml-large-v3-turbo.bin": {mode: 0o644, size: 1_600_000_000},
	}
	in := baseDoctor(files, map[string]bool{"ffmpeg": true, "ffprobe": true, "whisper-cli": true})
	h := &healthResponse{OK: true, Version: "1.0.0"}
	h.Session.State = "open"
	h.Account.TokenPath = "/h/token"
	in.Health = h
	in.Status = &statusResponse{SchemaVersion: 6}
	in.Service = serviceView{Supported: true, Kind: "launchd", Name: "local.whats-bridge", Installed: true, Loaded: true, Binary: "/usr/local/bin/whats-bridge"}
	for _, c := range doctorChecks(in) {
		if c.Level != levelOK {
			t.Errorf("unexpected %v: %s (fix %s)", c.Level, c.Message, c.Fix)
		}
	}
	if findCheck(doctorChecks(in), "schema version 6") == nil {
		t.Error("schema version not reported")
	}
}

func TestDoctorFindsProblems(t *testing.T) {
	files := map[string]fakeInfo{
		"/h":            {mode: 0o755, dir: true},
		"/h/auth":       {mode: 0o700, dir: true},
		"/h/session.db": {mode: 0o644},
		"/h/token":      {mode: 0o644},
	}
	in := baseDoctor(files, map[string]bool{"ffmpeg": true})
	in.PortFree = false
	checks := doctorChecks(in)

	expect := []struct {
		substr string
		level  checkLevel
		fix    string
	}{
		{"mode 755", levelWarn, "chmod 700 /h"},
		{"Baileys auth/", levelFail, "whats-bridge import -from /h"},
		{"session files readable", levelWarn, "chmod 600"},
		{"token has mode 644", levelWarn, "chmod 600 /h/token"},
		{"ffprobe not found", levelWarn, "FFMPEG_BIN"},
		{"whisper-cli not found", levelWarn, "WHISPER_BIN"},
		{"whisper model missing", levelWarn, "whats-bridge setup"},
		{"port 7790 is in use", levelFail, "lsof"},
		{"no service installed", levelOK, ""},
	}
	for _, e := range expect {
		c := findCheck(checks, e.substr)
		if c == nil {
			t.Errorf("no check with %q", e.substr)
			continue
		}
		if c.Level != e.level || !strings.Contains(c.Fix, e.fix) {
			t.Errorf("%q: level %v fix %q, want %v containing %q", e.substr, c.Level, c.Fix, e.level, e.fix)
		}
	}
}

func TestDoctorDetectsOldBridgeOnThePort(t *testing.T) {
	in := baseDoctor(map[string]fakeInfo{"/old/auth": {dir: true}}, nil)
	h := &healthResponse{OK: true}
	h.Account.TokenPath = "/old/token"
	in.Health = h
	c := findCheck(doctorChecks(in), "earlier Node.js bridge answers")
	if c == nil || c.Level != levelWarn {
		t.Fatalf("got %+v", c)
	}

	node := "v24.0.0"
	in = baseDoctor(nil, nil)
	in.Health = h
	in.Status = &statusResponse{Node: &node}
	if findCheck(doctorChecks(in), "earlier Node.js bridge answers") == nil {
		t.Fatal("node in /status must identify the earlier bridge")
	}

	in = baseDoctor(nil, nil)
	h2 := &healthResponse{OK: true}
	h2.Account.TokenPath = "/other/token"
	in.Health = h2
	if findCheck(doctorChecks(in), "another daemon answers") == nil {
		t.Fatal("foreign daemon not reported")
	}
}

func TestDoctorDaemonStoppedAndServiceStates(t *testing.T) {
	in := baseDoctor(nil, nil)
	checks := doctorChecks(in)
	if c := findCheck(checks, "daemon not running"); c == nil || c.Fix != "whats-bridge start" {
		t.Fatalf("got %+v", c)
	}
	if c := findCheck(checks, "no session yet"); c == nil || c.Level != levelWarn {
		t.Fatalf("got %+v", c)
	}
	in.Service.Installed = true
	if c := findCheck(doctorChecks(in), "installed but not loaded"); c == nil || c.Level != levelWarn {
		t.Fatalf("got %+v", c)
	}
	in.Service = serviceView{Supported: true, Loaded: true, Installed: true, Name: "x", Kind: "systemd", Binary: "/old/whats-bridge"}
	if findCheck(doctorChecks(in), "different binary") == nil {
		t.Fatal("binary mismatch not reported")
	}
	in.Service = serviceView{}
	if findCheck(doctorChecks(in), "no service manager") == nil {
		t.Fatal("unsupported platform not reported")
	}
	in.TokenFromEnv = true
	if findCheck(doctorChecks(in), "WA_BRIDGE_TOKEN") == nil {
		t.Fatal("env token not reported")
	}
}

func TestDownloadFileResumesAndReportsProgress(t *testing.T) {
	payload := bytes.Repeat([]byte("0123456789"), 5000)
	var mu sync.Mutex
	var ranges []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ranges = append(ranges, r.Header.Get("Range"))
		mu.Unlock()
		http.ServeContent(w, r, "m.bin", time.Time{}, bytes.NewReader(payload))
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "models", "m.bin")
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest+".part", payload[:1234], 0o600); err != nil {
		t.Fatal(err)
	}
	var progress bytes.Buffer
	if err := downloadFile(context.Background(), srv.Client(), srv.URL+"/m.bin", dest, &progress); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("content mismatch (err %v, len %d)", err, len(got))
	}
	if fileExists(dest + ".part") {
		t.Fatal(".part left behind")
	}
	if len(ranges) != 1 || ranges[0] != "bytes=1234-" {
		t.Fatalf("ranges = %q", ranges)
	}
	if !strings.Contains(progress.String(), "(100%)") {
		t.Fatalf("progress = %q", progress.String())
	}
}

func TestDownloadFileFailsOnHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "m.bin")
	if err := downloadFile(context.Background(), srv.Client(), srv.URL, dest, nil); err == nil {
		t.Fatal("want error")
	}
	if fileExists(dest) {
		t.Fatal("dest must not exist")
	}
}

func TestSmallHelpers(t *testing.T) {
	inst := newInstance("/h", 7791)
	if got := dashboardLink(inst, "tok"); got != "http://127.0.0.1:7791/dashboard/#token=tok" {
		t.Errorf("dashboardLink = %s", got)
	}
	if got := dashboardLink(inst, ""); got != "http://127.0.0.1:7791/dashboard/" {
		t.Errorf("dashboardLink no token = %s", got)
	}
	if got := mcpAddCommand(newInstance("/u/.whats-bridge", 7790), "/u"); got != "claude mcp add whatsapp --scope user -e WA_AGENT_NAME=claude-code -- whats-bridge mcp" {
		t.Errorf("default mcpAddCommand = %s", got)
	}
	if got := mcpAddCommand(newInstance("/u/my work", 7791), "/u"); got != "claude mcp add whatsapp --scope user -e WA_AGENT_NAME=claude-code -e WA_BRIDGE_HOME='/u/my work' -e WA_BRIDGE_URL=http://127.0.0.1:7791 -- whats-bridge mcp" {
		t.Errorf("instance mcpAddCommand = %s", got)
	}
	if !isTemporaryBinary("/var/folders/x/T/go-build123/b001/exe/whats-bridge") || isTemporaryBinary("/usr/local/bin/whats-bridge") {
		t.Error("isTemporaryBinary")
	}
	if shellQuote("/a/b") != "/a/b" || shellQuote("/a b") != "'/a b'" || shellQuote("it's") != `'it'\''s'` {
		t.Error("shellQuote")
	}
	if humanBytes(999) != "999 B" || humanBytes(1_600_000_000) != "1.6 GB" {
		t.Errorf("humanBytes: %s %s", humanBytes(999), humanBytes(1_600_000_000))
	}
	if modelURL("small") != "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-small.bin" {
		t.Error("modelURL")
	}
}

func TestLockInstanceIsExclusive(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".lock")
	release, err := lockInstance(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockInstance(path); !errors.Is(err, errLockHeld) {
		t.Fatalf("second lock: %v", err)
	}
	release()
	release2, err := lockInstance(path)
	if err != nil {
		t.Fatalf("after release: %v", err)
	}
	release2()
}

// testApp builds an app with captured output and no external commands.
func testApp(t *testing.T) (*app, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	pairPollInterval = 10 * time.Millisecond
	var out, errOut bytes.Buffer
	r := &fakeRunner{fail: map[string]bool{}}
	a := &app{
		version: "test", stdin: strings.NewReader(""), stdout: &out, stderr: &errOut,
		goos: "plan9", homeDir: t.TempDir(), run: r.run,
		lookPath:   func(string) (string, error) { return "", errors.New("no") },
		executable: func() (string, error) { return "/usr/local/bin/whats-bridge", nil },
		httpClient: &http.Client{Timeout: 5 * time.Second},
		sleep:      func(time.Duration) {},
		isTTY:      func() bool { return false },
		outTTY:     func() bool { return false },
	}
	return a, &out, &errOut
}

// fakeDaemon serves /health, /status and /session for one instance.
type fakeDaemon struct {
	mu        sync.Mutex
	tokenPath string
	session   map[string]any
	paired    int
	onSession func(n int) map[string]any
	calls     int
	pairCodes []string
	codeBody  []string
}

func startFakeDaemon(t *testing.T, home string, f *fakeDaemon) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/health" && r.Header.Get("Authorization") != "Bearer secret" {
			w.WriteHeader(401)
			_, _ = w.Write([]byte(`{"error":{"code":"UNAUTHORIZED","message":"no"}}`))
			return
		}
		if r.Header.Get("X-WA-Agent") != "cli" {
			t.Errorf("missing X-WA-Agent on %s", r.URL.Path)
		}
		state := f.session["state"]
		switch r.Method + " " + r.URL.Path {
		case "GET /health":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "version": "9.9.9",
				"session": map[string]any{"state": state, "since": 1}, "account": map[string]any{"label": nil, "tokenPath": f.tokenPath}})
		case "GET /status":
			_ = json.NewEncoder(w).Encode(map[string]any{"version": "9.9.9", "pid": 4242, "go": "go1.26", "service": nil, "schemaVersion": 6})
		case "GET /session":
			f.calls++
			if f.onSession != nil {
				f.session = f.onSession(f.calls)
			}
			_ = json.NewEncoder(w).Encode(f.session)
		case "POST /session/pair":
			f.paired++
			_, _ = w.Write([]byte(`{"started":true}`))
		case "POST /session/pair-code":
			raw, _ := io.ReadAll(r.Body)
			f.codeBody = append(f.codeBody, r.Header.Get("Content-Type")+" "+string(raw))
			if len(f.pairCodes) == 0 {
				w.WriteHeader(409)
				_, _ = w.Write([]byte(`{"error":{"code":"NOT_PAIRING","message":"no"}}`))
				break
			}
			code := f.pairCodes[0]
			f.pairCodes = f.pairCodes[1:]
			_ = json.NewEncoder(w).Encode(map[string]any{"code": code})
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	t.Setenv("WA_BRIDGE_HOME", home)
	t.Setenv("WA_BRIDGE_PORT", u.Port())
	t.Setenv("WA_BRIDGE_TOKEN", "secret")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
}

func TestStatusAgainstFakeDaemon(t *testing.T) {
	home := t.TempDir()
	name := "Alex"
	f := &fakeDaemon{tokenPath: filepath.Join(home, "token"),
		session: map[string]any{"state": "open", "me": map[string]any{"jid": "5511999998888@s.whatsapp.net", "name": name}, "qrDataUrl": nil, "since": 1, "lastError": nil}}
	startFakeDaemon(t, home, f)
	a, out, _ := testApp(t)
	if code := a.main([]string{"status"}); code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	s := out.String()
	for _, want := range []string{"process: running (pid 4242, version 9.9.9)", "whatsapp: connected as Alex", "/dashboard/"} {
		if !strings.Contains(s, want) {
			t.Errorf("status misses %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "5511999998888") {
		t.Error("status printed the full number")
	}
	if code := a.main([]string{"status", "-quiet"}); code != 0 {
		t.Fatalf("quiet exit %d", code)
	}
}

func TestStatusWhenDaemonIsDown(t *testing.T) {
	home := t.TempDir()
	t.Setenv("WA_BRIDGE_HOME", home)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	// A port nobody listens on: bind one and close it.
	srv := httptest.NewServer(http.NotFoundHandler())
	u, _ := url.Parse(srv.URL)
	srv.Close()
	t.Setenv("WA_BRIDGE_PORT", u.Port())
	a, out, _ := testApp(t)
	if code := a.main([]string{"status"}); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(out.String(), "process: stopped") {
		t.Errorf("output:\n%s", out)
	}
	if code := a.main([]string{"status", "-quiet"}); code != 1 {
		t.Fatalf("quiet exit %d", code)
	}
}

func qrDataURL(t *testing.T, code string) string {
	t.Helper()
	png, err := qrcode.Encode(code, qrcode.Medium, 256)
	if err != nil {
		t.Fatal(err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
}

func TestPairShowsQRUntilOpen(t *testing.T) {
	home := t.TempDir()
	qr1, qr2 := qrDataURL(t, "first"), qrDataURL(t, "second")
	f := &fakeDaemon{tokenPath: filepath.Join(home, "token")}
	f.onSession = func(n int) map[string]any {
		switch {
		case n <= 2:
			return map[string]any{"state": "pairing", "qrDataUrl": qr1, "me": nil, "since": 1, "lastError": nil}
		case n == 3:
			return map[string]any{"state": "pairing", "qrDataUrl": qr2, "me": nil, "since": 1, "lastError": nil}
		}
		return map[string]any{"state": "open", "qrDataUrl": nil, "me": map[string]any{"jid": "5511999998888@s.whatsapp.net", "name": nil}, "since": 1, "lastError": nil}
	}
	f.session = map[string]any{"state": "pairing"}
	startFakeDaemon(t, home, f)
	a, out, errOut := testApp(t)
	if code := a.main([]string{"pair", "-timeout", "20s"}); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
	s := out.String()
	if n := strings.Count(s, "Link a device"); n != 2 {
		t.Errorf("QR printed %d times, want 2:\n%s", n, s)
	}
	if !strings.Contains(s, "paired:") || f.paired != 0 {
		t.Errorf("paired=%d output:\n%s", f.paired, s)
	}
}

func TestPairWithPhoneShowsACodePerRound(t *testing.T) {
	home := t.TempDir()
	qr := qrDataURL(t, "round")
	f := &fakeDaemon{tokenPath: filepath.Join(home, "token"), pairCodes: []string{"ABCD-EFGH", "WXYZ-1234"}}
	f.onSession = func(n int) map[string]any {
		pairing := map[string]any{"state": "pairing", "qrDataUrl": qr, "me": nil, "since": 1, "lastError": nil}
		switch {
		case n <= 2, n == 5:
			return pairing
		case n == 3:
			pairing["pairingCode"] = "ABCD-EFGH"
			return pairing
		case n == 4:
			return map[string]any{"state": "close", "qrDataUrl": nil, "me": nil, "since": 1, "lastError": "timeout"}
		case n == 6:
			pairing["pairingCode"] = "WXYZ-1234"
			return pairing
		}
		return map[string]any{"state": "open", "qrDataUrl": nil, "me": map[string]any{"jid": "5511999998888@s.whatsapp.net", "name": nil}, "since": 1, "lastError": nil}
	}
	f.session = map[string]any{"state": "pairing"}
	startFakeDaemon(t, home, f)
	a, out, errOut := testApp(t)
	if code := a.main([]string{"pair", "-phone", "+55 11 99999-8888", "-timeout", "20s"}); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
	s := out.String()
	for _, code := range []string{"ABCD-EFGH", "WXYZ-1234"} {
		if n := strings.Count(s, "Pairing code: "+code); n != 1 {
			t.Errorf("code %s printed %d times, want 1:\n%s", code, n, s)
		}
	}
	if strings.Contains(s, "Scan it") || !strings.Contains(s, "paired:") {
		t.Errorf("output:\n%s", s)
	}
	want := `application/json {"phone":"+55 11 99999-8888"}`
	if len(f.codeBody) != 2 || f.codeBody[0] != want {
		t.Errorf("pair-code requests %q, want two of %q", f.codeBody, want)
	}
}

func TestPairWithPhoneWaitsWhenTheRoundIsGone(t *testing.T) {
	home := t.TempDir()
	qr := qrDataURL(t, "round")
	f := &fakeDaemon{tokenPath: filepath.Join(home, "token")}
	f.onSession = func(n int) map[string]any {
		if n <= 2 {
			return map[string]any{"state": "pairing", "qrDataUrl": qr, "since": 1}
		}
		if n == 3 {
			f.pairCodes = []string{"ABCD-EFGH"}
			return map[string]any{"state": "pairing", "qrDataUrl": qr, "since": 1}
		}
		if n == 4 {
			return map[string]any{"state": "pairing", "qrDataUrl": qr, "pairingCode": "ABCD-EFGH", "since": 1}
		}
		return map[string]any{"state": "open", "me": map[string]any{"jid": "5511999998888@s.whatsapp.net"}, "since": 1}
	}
	f.session = map[string]any{"state": "pairing"}
	startFakeDaemon(t, home, f)
	a, out, errOut := testApp(t)
	if code := a.main([]string{"pair", "-phone", "5511999998888", "-timeout", "20s"}); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
	if !strings.Contains(out.String(), "Pairing code: ABCD-EFGH") || len(f.codeBody) != 2 {
		t.Errorf("requests %d output:\n%s", len(f.codeBody), out)
	}
}

func TestPairStopsOnAFatalError(t *testing.T) {
	home := t.TempDir()
	qr := qrDataURL(t, "round")
	f := &fakeDaemon{tokenPath: filepath.Join(home, "token")}
	f.onSession = func(n int) map[string]any {
		if n <= 2 {
			return map[string]any{"state": "pairing", "qrDataUrl": qr, "since": 1}
		}
		return map[string]any{"state": "close", "since": 1, "lastError": "err-client-outdated"}
	}
	f.session = map[string]any{"state": "pairing"}
	startFakeDaemon(t, home, f)
	a, out, errOut := testApp(t)
	if code := a.main([]string{"pair", "-timeout", "20s"}); code == 0 || !strings.Contains(errOut.String(), "pairing stopped: err-client-outdated") {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
}

func TestPairOnConnectedDeviceNeedsConfirmation(t *testing.T) {
	home := t.TempDir()
	f := &fakeDaemon{tokenPath: filepath.Join(home, "token"),
		session: map[string]any{"state": "open", "me": map[string]any{"jid": "5511999998888@s.whatsapp.net", "name": nil}, "since": 1}}
	startFakeDaemon(t, home, f)

	a, _, errOut := testApp(t)
	if code := a.main([]string{"pair"}); code != 2 {
		t.Fatalf("non-interactive without -yes: exit %d", code)
	}
	if !strings.Contains(errOut.String(), "pair -yes") || f.paired != 0 {
		t.Fatalf("paired=%d stderr=%s", f.paired, errOut)
	}

	a, out, _ := testApp(t)
	a.isTTY = func() bool { return true }
	a.stdin = strings.NewReader("n\n")
	if code := a.main([]string{"pair"}); code != 0 || f.paired != 0 || !strings.Contains(out.String(), "cancelled") {
		t.Fatalf("decline: exit %d paired %d\n%s", code, f.paired, out)
	}

	qr := qrDataURL(t, "after")
	f.mu.Lock()
	f.onSession = func(n int) map[string]any {
		if n == 1 {
			return map[string]any{"state": "open", "me": map[string]any{"jid": "5511999998888@s.whatsapp.net"}, "since": 1}
		}
		if n < 4 {
			return map[string]any{"state": "pairing", "qrDataUrl": qr, "since": 1}
		}
		return map[string]any{"state": "open", "me": map[string]any{"jid": "5511999998888@s.whatsapp.net"}, "since": 2}
	}
	f.calls = 0
	f.mu.Unlock()
	a, out, errOut = testApp(t)
	if code := a.main([]string{"pair", "-yes"}); code != 0 {
		t.Fatalf("-yes: exit %d\n%s\n%s", code, out, errOut)
	}
	if f.paired != 1 || !strings.Contains(out.String(), "paired:") {
		t.Fatalf("paired=%d\n%s", f.paired, out)
	}
}

func TestTokenPrints(t *testing.T) {
	home := t.TempDir()
	t.Setenv("WA_BRIDGE_HOME", home)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("WA_BRIDGE_TOKEN", "")
	a, out, errOut := testApp(t)
	if code := a.main([]string{"token"}); code != 1 || !strings.Contains(errOut.String(), "does not exist yet") {
		t.Fatalf("missing token: exit %d %s", code, errOut)
	}
	if err := os.WriteFile(filepath.Join(home, "token"), []byte("abc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := a.main([]string{"token"}); code != 0 || out.String() != "abc\n" {
		t.Fatalf("exit %d out %q", code, out)
	}
	if code := a.main([]string{"token", "-copy"}); code != 1 {
		t.Fatalf("no clipboard tool: exit %d", code)
	}
}

func TestDispatchAndUsage(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("WA_BRIDGE_HOME", t.TempDir())
	cases := []struct {
		args []string
		code int
	}{
		{nil, 2},
		{[]string{"bogus"}, 2},
		{[]string{"help"}, 0},
		{[]string{"version"}, 0},
		{[]string{"status", "-h"}, 0},
		{[]string{"status", "extra"}, 2},
		{[]string{"service", "bogus"}, 2},
		{[]string{"import"}, 2},
		{[]string{"setup", "-model", "../evil"}, 2},
		{[]string{"logs", "-no-follow"}, 0},
	}
	for _, c := range cases {
		a, out, errOut := testApp(t)
		if code := a.main(c.args); code != c.code {
			t.Errorf("%v: exit %d, want %d\n%s%s", c.args, code, c.code, out, errOut)
		}
	}
	a, out, _ := testApp(t)
	a.main([]string{"version"})
	if out.String() != "test\n" {
		t.Errorf("version = %q", out)
	}
}

func TestDaemonCommandCallsTheRunner(t *testing.T) {
	home := t.TempDir()
	t.Setenv("WA_BRIDGE_HOME", home)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("WA_BRIDGE_PORT", "")
	a, _, errOut := testApp(t)
	var gotHome, gotVersion string
	a.daemon = func(_ context.Context, cfg *config.Config, version string) error {
		gotHome, gotVersion = cfg.Home, version
		return fmt.Errorf("stub")
	}
	if code := a.main([]string{"daemon"}); code != 1 || !strings.Contains(errOut.String(), "stub") {
		t.Fatalf("exit %d %s", code, errOut)
	}
	if gotHome != home || gotVersion != "test" {
		t.Fatalf("runner got %q %q", gotHome, gotVersion)
	}
}

func TestImportRefusesWhileLocked(t *testing.T) {
	home := t.TempDir()
	src := t.TempDir()
	t.Setenv("WA_BRIDGE_HOME", home)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if err := os.WriteFile(filepath.Join(src, "wa.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	release, err := lockInstance(filepath.Join(home, ".lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	a, _, errOut := testApp(t)
	if code := a.main([]string{"import", "-from", src}); code != 1 || !strings.Contains(errOut.String(), "running") {
		t.Fatalf("exit %d %s", code, errOut)
	}
	a, _, errOut = testApp(t)
	if code := a.main([]string{"import", "-from", home}); code != 1 {
		t.Fatalf("no wa.db: exit %d %s", code, errOut)
	}
}

func TestFFprobeBin(t *testing.T) {
	cases := map[string]string{"ffmpeg": "ffprobe", "/opt/homebrew/bin/ffmpeg": "/opt/homebrew/bin/ffprobe", "/x/FFmpeg7": "/x/ffprobe7"}
	for in, want := range cases {
		if got := ffprobeBin(in); got != want {
			t.Errorf("ffprobeBin(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestStopIgnoresStalePIDFile(t *testing.T) {
	home := t.TempDir()
	inst := newInstance(home, 1)
	ctx := context.Background()
	spawn := func() (int, chan struct{}) {
		cmd := exec.Command("sleep", "30")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		exited := make(chan struct{})
		go func() { _ = cmd.Wait(); close(exited) }()
		t.Cleanup(func() { _ = cmd.Process.Kill() })
		if err := os.WriteFile(inst.PIDFile, []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return cmd.Process.Pid, exited
	}
	stillAlive := func(exited chan struct{}) bool {
		select {
		case <-exited:
			return false
		case <-time.After(200 * time.Millisecond):
			return true
		}
	}

	// No daemon holds the lock: the pid was reused by another process.
	a, out, _ := testApp(t)
	_, exited := spawn()
	if err := a.stopProcess(ctx, inst); err != nil {
		t.Fatal(err)
	}
	if !stillAlive(exited) || !strings.Contains(out.String(), "stale pid file") {
		t.Fatalf("killed an unrelated process: %s", out)
	}
	if _, err := os.Stat(inst.PIDFile); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stale pid file kept: %v", err)
	}

	release, err := lockInstance(inst.LockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	// A daemon holds the lock, but lsof says another pid listens on the port.
	a, _, _ = testApp(t)
	a.lookPath = func(string) (string, error) { return "/usr/sbin/lsof", nil }
	a.run = func(context.Context, string, ...string) (string, error) { return "999999\n", nil }
	_, exited = spawn()
	if err := a.stopProcess(ctx, inst); err != nil {
		t.Fatal(err)
	}
	if !stillAlive(exited) {
		t.Fatal("killed a pid that is not the port listener")
	}

	// A daemon holds the lock and the pid is the listener: it is stopped.
	pid, exited := spawn()
	a.run = func(context.Context, string, ...string) (string, error) { return strconv.Itoa(pid) + "\n", nil }
	if err := a.stopProcess(ctx, inst); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("the daemon was not stopped")
	}
}
