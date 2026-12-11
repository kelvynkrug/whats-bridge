package cli

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestServiceNames(t *testing.T) {
	cases := []struct {
		port        int
		label, unit string
	}{
		{7790, "local.whats-bridge", "whats-bridge.service"},
		{7791, "local.whats-bridge.7791", "whats-bridge-7791.service"},
		{7788, "local.whats-bridge.7788", "whats-bridge-7788.service"},
	}
	for _, c := range cases {
		if got := launchdLabel(c.port); got != c.label {
			t.Errorf("launchdLabel(%d) = %q, want %q", c.port, got, c.label)
		}
		if got := systemdUnitName(c.port); got != c.unit {
			t.Errorf("systemdUnitName(%d) = %q, want %q", c.port, got, c.unit)
		}
	}
}

func TestRenderPlistIsValidXMLWithEverything(t *testing.T) {
	spec := serviceSpec{Label: "local.whats-bridge.7791", Binary: "/opt/my apps/whats-bridge", Home: "/Users/a&b/.whats-bridge-work", Port: 7791}
	out := renderPlist(spec)

	dec := xml.NewDecoder(strings.NewReader(out))
	dec.Strict = true
	var strs []string
	inString := false
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("plist is not well formed: %v\n%s", err, out)
		}
		switch v := tok.(type) {
		case xml.StartElement:
			inString = v.Name.Local == "string"
		case xml.CharData:
			if inString {
				strs = append(strs, string(v))
			}
		case xml.EndElement:
			inString = false
		}
	}
	want := []string{
		"local.whats-bridge.7791",
		"/opt/my apps/whats-bridge", "daemon",
		"/Users/a&b/.whats-bridge-work",
		"/Users/a&b/.whats-bridge-work", "7791", "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin",
		"/Users/a&b/.whats-bridge-work/logs/launchd.out.log",
		"/Users/a&b/.whats-bridge-work/logs/launchd.err.log",
	}
	if strings.Join(strs, "|") != strings.Join(want, "|") {
		t.Fatalf("plist strings:\n got %q\nwant %q", strs, want)
	}
	for _, key := range []string{"<key>RunAtLoad</key>\n  <true/>", "<key>KeepAlive</key>\n  <true/>", "<key>WA_BRIDGE_HOME</key>", "<key>PATH</key>"} {
		if !strings.Contains(out, key) {
			t.Errorf("plist misses %q", key)
		}
	}
	if strings.Contains(out, "\u2014") {
		t.Error("plist has an em dash")
	}
}

func TestRenderSystemdUnit(t *testing.T) {
	out := renderSystemdUnit(serviceSpec{Binary: `/home/u/my bin/whats-bridge`, Home: "/home/u/.whats-bridge 100%", Port: 7790})
	for _, line := range []string{
		`ExecStart="/home/u/my bin/whats-bridge" daemon`,
		`WorkingDirectory="/home/u/.whats-bridge 100%%"`,
		`Environment="WA_BRIDGE_HOME=/home/u/.whats-bridge 100%%"`,
		`Environment="WA_BRIDGE_PORT=7790"`,
		`Environment="PATH=/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin"`,
		"Restart=always",
		"WantedBy=default.target",
	} {
		if !strings.Contains(out, line+"\n") {
			t.Errorf("unit misses %q:\n%s", line, out)
		}
	}
}

func TestServiceBinaryReadsBackBothFormats(t *testing.T) {
	dir := t.TempDir()
	bin := `/opt/a&b "x"/whats-bridge`
	plist := filepath.Join(dir, "x.plist")
	unit := filepath.Join(dir, "x.service")
	if err := os.WriteFile(plist, []byte(renderPlist(serviceSpec{Label: "l", Binary: bin, Home: "/h", Port: 1})), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unit, []byte(renderSystemdUnit(serviceSpec{Binary: bin + "%", Home: "/h", Port: 1})), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := serviceBinary(plist); got != bin {
		t.Errorf("plist binary = %q, want %q", got, bin)
	}
	if got := serviceBinary(unit); got != bin+"%" {
		t.Errorf("unit binary = %q, want %q", got, bin+"%")
	}
	if got := serviceBinary(filepath.Join(dir, "missing")); got != "" {
		t.Errorf("missing file = %q", got)
	}
}

// fakeRunner records commands and answers from a table keyed by the joined command line.
type fakeRunner struct {
	mu    sync.Mutex
	calls []string
	fail  map[string]bool
}

func (f *fakeRunner) run(_ context.Context, name string, args ...string) (string, error) {
	line := strings.Join(append([]string{name}, args...), " ")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, line)
	if f.fail[line] {
		return "boom", errors.New("exit status 1")
	}
	return "", nil
}

func (f *fakeRunner) take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.calls
	f.calls = nil
	return out
}

func TestLaunchdCommands(t *testing.T) {
	home := t.TempDir()
	r := &fakeRunner{fail: map[string]bool{}}
	a := &app{goos: "darwin", uid: 501, homeDir: home, run: r.run}
	svc, err := a.serviceFor(newInstance("/data/wb", 7791))
	if err != nil {
		t.Fatal(err)
	}
	if svc.Path() != filepath.Join(home, "Library", "LaunchAgents", "local.whats-bridge.7791.plist") {
		t.Fatalf("path = %s", svc.Path())
	}
	ctx := context.Background()
	target := "gui/501/local.whats-bridge.7791"

	// Not loaded: install writes the file and bootstraps.
	r.fail["launchctl print "+target] = true
	if err := svc.Install(ctx, svc.Render("/usr/local/bin/whats-bridge")); err != nil {
		t.Fatal(err)
	}
	want := []string{"launchctl print " + target, "plutil -lint " + svc.Path(), "launchctl bootstrap gui/501 " + svc.Path()}
	if got := r.take(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("install:\n got %q\nwant %q", got, want)
	}
	if !svc.Installed() {
		t.Fatal("plist not written")
	}

	// Not loaded: start bootstraps.
	_ = svc.Start(ctx)
	if got := r.take(); got[len(got)-1] != "launchctl bootstrap gui/501 "+svc.Path() {
		t.Fatalf("start when unloaded: %q", got)
	}

	// Loaded: start kickstarts without -k, restart with -k, stop boots out.
	delete(r.fail, "launchctl print "+target)
	_ = svc.Start(ctx)
	_ = svc.Restart(ctx)
	_ = svc.Stop(ctx)
	want = []string{"launchctl print " + target, "launchctl kickstart " + target, "launchctl kickstart -k " + target, "launchctl bootout " + target}
	if got := r.take(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("lifecycle:\n got %q\nwant %q", got, want)
	}

	// Loaded: install updates by booting out first.
	_ = svc.Install(ctx, "x")
	if got := r.take(); got[1] != "launchctl bootout "+target {
		t.Fatalf("update: %q", got)
	}

	if err := svc.Uninstall(ctx); err != nil {
		t.Fatal(err)
	}
	if svc.Installed() {
		t.Fatal("plist still there")
	}
}

func TestSystemdCommands(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")
	r := &fakeRunner{fail: map[string]bool{}}
	a := &app{goos: "linux", homeDir: home, run: r.run}
	svc, err := a.serviceFor(newInstance("/data/wb", 7790))
	if err != nil {
		t.Fatal(err)
	}
	if svc.Path() != filepath.Join(home, ".config", "systemd", "user", "whats-bridge.service") {
		t.Fatalf("path = %s", svc.Path())
	}
	ctx := context.Background()
	r.fail["systemctl --user is-active --quiet whats-bridge.service"] = true
	if err := svc.Install(ctx, svc.Render("/usr/bin/whats-bridge")); err != nil {
		t.Fatal(err)
	}
	_ = svc.Start(ctx)
	_ = svc.Restart(ctx)
	_ = svc.Stop(ctx)
	_ = svc.Uninstall(ctx)
	want := []string{
		"systemctl --user is-active --quiet whats-bridge.service",
		"systemctl --user daemon-reload",
		"systemctl --user enable --now whats-bridge.service",
		"systemctl --user start whats-bridge.service",
		"systemctl --user restart whats-bridge.service",
		"systemctl --user stop whats-bridge.service",
		"systemctl --user disable --now whats-bridge.service",
		"systemctl --user daemon-reload",
	}
	if got := r.take(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("systemd:\n got %q\nwant %q", got, want)
	}
	if svc.Installed() {
		t.Fatal("unit still there")
	}
}

func TestServiceUnsupportedPlatform(t *testing.T) {
	a := &app{goos: "windows"}
	if _, err := a.serviceFor(newInstance("/x", 7790)); !errors.Is(err, errNoServiceManager) {
		t.Fatalf("err = %v", err)
	}
}

func TestRunErrCarriesOutput(t *testing.T) {
	if runErr("ignored", nil) != nil {
		t.Fatal("nil error must stay nil")
	}
	err := runErr(" Bootstrap failed: 5 \n", errors.New("exit status 5"))
	if err == nil || err.Error() != "exit status 5: Bootstrap failed: 5" {
		t.Fatalf("err = %v", err)
	}
}
