package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// isolateEnv points HOME, XDG_CONFIG_HOME and WA_BRIDGE_HOME at temp dirs and unsets the
// given variables for the duration of the test, restoring them afterwards. It returns the
// global .env path and the instance directory.
func isolateEnv(t *testing.T, unset ...string) (string, string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "xdg"))
	instance := filepath.Join(root, "instance")
	t.Setenv("WA_BRIDGE_HOME", instance)
	for _, k := range unset {
		t.Setenv(k, "")
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
	global := filepath.Join(root, "xdg", "whats-bridge", ".env")
	for _, d := range []string{filepath.Dir(global), instance} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return global, instance
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestGlobalEnvFile(t *testing.T) {
	global, _ := isolateEnv(t)
	if got := GlobalEnvFile(); got != global {
		t.Fatalf("GlobalEnvFile() = %q, want %q", got, global)
	}
	t.Setenv("XDG_CONFIG_HOME", "")
	want := filepath.Join(os.Getenv("HOME"), ".config", "whats-bridge", ".env")
	if got := GlobalEnvFile(); got != want {
		t.Fatalf("GlobalEnvFile() without XDG = %q, want %q", got, want)
	}
}

func TestLoadLayeredEnvPrecedence(t *testing.T) {
	keys := []string{"WB_T_PROCESS", "WB_T_INSTANCE", "WB_T_GLOBAL", "WB_T_EMPTY"}
	global, instance := isolateEnv(t, keys...)
	t.Setenv("WB_T_PROCESS", "process")
	writeTestFile(t, global, strings.Join([]string{
		"WB_T_PROCESS=global",
		"WB_T_INSTANCE=global",
		"WB_T_GLOBAL=global",
		"WB_T_EMPTY=global",
	}, "\n"))
	writeTestFile(t, filepath.Join(instance, ".env"), strings.Join([]string{
		"WB_T_PROCESS=instance",
		"WB_T_INSTANCE=instance",
		"WB_T_EMPTY=",
	}, "\n"))

	if err := LoadLayeredEnv(); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"WB_T_PROCESS":  "process",
		"WB_T_INSTANCE": "instance",
		"WB_T_GLOBAL":   "global",
		"WB_T_EMPTY":    "global",
	}
	for k, v := range want {
		if got := os.Getenv(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
}

func TestLoadLayeredEnvHomeFromGlobalOnly(t *testing.T) {
	global, instance := isolateEnv(t, "WA_BRIDGE_HOME", "WB_T_FROM")
	other := filepath.Join(filepath.Dir(instance), "other")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, global, "WA_BRIDGE_HOME="+instance+"\nWB_T_FROM=global\n")
	writeTestFile(t, filepath.Join(instance, ".env"), "WA_BRIDGE_HOME="+other+"\nWB_T_FROM=instance\n")
	writeTestFile(t, filepath.Join(other, ".env"), "WB_T_FROM=other\n")

	if err := LoadLayeredEnv(); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("WA_BRIDGE_HOME"); got != instance {
		t.Fatalf("WA_BRIDGE_HOME = %q, want %q (instance .env must not move it)", got, instance)
	}
	if got := os.Getenv("WB_T_FROM"); got != "instance" {
		t.Fatalf("WB_T_FROM = %q, want the value from the global-selected instance", got)
	}
}

func TestLoadLayeredEnvIgnoresHomeInDefaultInstance(t *testing.T) {
	isolateEnv(t, "WA_BRIDGE_HOME")
	def := filepath.Join(os.Getenv("HOME"), DefaultHomeName)
	if err := os.MkdirAll(def, 0o700); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(def, ".env"), "WA_BRIDGE_HOME=/somewhere/else\n")
	if err := LoadLayeredEnv(); err != nil {
		t.Fatal(err)
	}
	if v, set := os.LookupEnv("WA_BRIDGE_HOME"); set {
		t.Fatalf("WA_BRIDGE_HOME = %q, the instance .env must not set it", v)
	}
	if got := HomeDir(); got != def {
		t.Fatalf("HomeDir() = %q, want %q", got, def)
	}
}

func TestLoadLayeredEnvProcessHomeWins(t *testing.T) {
	global, instance := isolateEnv(t, "WB_T_FROM")
	writeTestFile(t, global, "WA_BRIDGE_HOME=/somewhere/else\n")
	writeTestFile(t, filepath.Join(instance, ".env"), "WB_T_FROM=instance\n")
	if err := LoadLayeredEnv(); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("WA_BRIDGE_HOME"); got != instance {
		t.Fatalf("WA_BRIDGE_HOME = %q, want %q", got, instance)
	}
	if got := os.Getenv("WB_T_FROM"); got != "instance" {
		t.Fatalf("WB_T_FROM = %q", got)
	}
}

func TestParseEnvFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	writeTestFile(t, path, strings.Join([]string{
		"# comment",
		"",
		"PLAIN=value",
		"export EXPORTED=yes",
		`DOUBLE="quoted # not a comment"`,
		`SINGLE='single'`,
		"TRAILING=value # comment",
		"SPACED = padded ",
		"EMPTY=",
		`EMPTY_QUOTED=""`,
		"NOEQUALS",
		"=novalue",
	}, "\n"))
	got, err := ParseEnvFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"PLAIN":    "value",
		"EXPORTED": "yes",
		"DOUBLE":   "quoted # not a comment",
		"SINGLE":   "single",
		"TRAILING": "value",
		"SPACED":   "padded",
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}

	missing, err := ParseEnvFile(filepath.Join(t.TempDir(), "absent"))
	if err != nil || len(missing) != 0 {
		t.Fatalf("missing file: %v, %v", missing, err)
	}
}

func TestParseInstances(t *testing.T) {
	ok := []struct {
		raw  string
		want []InstanceRef
	}{
		{"", nil},
		{"   ", nil},
		{"7790", []InstanceRef{{Port: 7790}}},
		{"7790:8443, 7791:8444", []InstanceRef{{Port: 7790, PublicPort: intPtr(8443)}, {Port: 7791, PublicPort: intPtr(8444)}}},
		{"1,65535:2", []InstanceRef{{Port: 1}, {Port: 65535, PublicPort: intPtr(2)}}},
	}
	for _, tc := range ok {
		got, err := ParseInstances(tc.raw)
		if err != nil {
			t.Errorf("ParseInstances(%q): %v", tc.raw, err)
			continue
		}
		if got == nil || len(got) != len(tc.want) {
			t.Errorf("ParseInstances(%q) = %v, want %v", tc.raw, got, tc.want)
			continue
		}
		for i := range got {
			if got[i].Port != tc.want[i].Port || !samePortPtr(got[i].PublicPort, tc.want[i].PublicPort) {
				t.Errorf("ParseInstances(%q)[%d] = %+v, want %+v", tc.raw, i, got[i], tc.want[i])
			}
		}
	}

	bad := []string{"0", "65536", "abc", "7790:", ":8443", "7790:8443:1", "7790,7790", "7790:8443,7791:8443", "-1", "123456", "7790,,7791"}
	for _, raw := range bad {
		if _, err := ParseInstances(raw); err == nil || !strings.Contains(err.Error(), "WA_BRIDGE_INSTANCES") {
			t.Errorf("ParseInstances(%q) err = %v, want a WA_BRIDGE_INSTANCES error", raw, err)
		}
	}
}

func intPtr(n int) *int { return &n }

func samePortPtr(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func TestIntEnv(t *testing.T) {
	const name = "WB_T_INT"
	cases := []struct {
		raw     string
		min     int
		want    int
		wantErr bool
	}{
		{"", 1, 42, false},
		{"  ", 1, 42, false},
		{"7", 1, 7, false},
		{" 7 ", 1, 7, false},
		{"0", 0, 0, false},
		{"0", 1, 0, true},
		{"-1", 0, 0, true},
		{"1.5", 0, 0, true},
		{"ten", 0, 0, true},
	}
	for _, tc := range cases {
		t.Setenv(name, tc.raw)
		got, err := intEnv(name, 42, tc.min)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("intEnv(%q, min %d) = %d, %v; want %d, err %v", tc.raw, tc.min, got, err, tc.want, tc.wantErr)
		}
		if err != nil && !strings.Contains(err.Error(), name) {
			t.Errorf("error does not name the variable: %v", err)
		}
	}
}

func TestBoolEnv(t *testing.T) {
	const name = "WB_T_BOOL"
	cases := []struct {
		raw      string
		fallback bool
		want     bool
		wantErr  bool
	}{
		{"", true, true, false},
		{"", false, false, false},
		{"1", false, true, false},
		{"TRUE", false, true, false},
		{" yes ", false, true, false},
		{"on", false, true, false},
		{"0", true, false, false},
		{"False", true, false, false},
		{"no", true, false, false},
		{"off", true, false, false},
		{"maybe", true, false, true},
	}
	for _, tc := range cases {
		t.Setenv(name, tc.raw)
		got, err := boolEnv(name, tc.fallback)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("boolEnv(%q, %v) = %v, %v; want %v, err %v", tc.raw, tc.fallback, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestLoadAccount(t *testing.T) {
	cases := []struct {
		name    string
		json    string
		label   string
		color   string
		wantErr string
	}{
		{name: "missing"},
		{name: "full", json: `{"label":" Business ","description":"d","color":"#f59e0b"}`, label: "Business", color: "#f59e0b"},
		{name: "null and blank", json: `{"label":null,"color":"  "}`},
		{name: "invalid json", json: `{`, wantErr: "invalid account.json"},
		{name: "label not string", json: `{"label":1}`, wantErr: `"label" must be a string`},
		{name: "bad color", json: `{"color":"red"}`, wantErr: "#rrggbb"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			if tc.json != "" {
				writeTestFile(t, filepath.Join(home, "account.json"), tc.json)
			}
			acc, err := loadAccount(home, "/tok")
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if acc.TokenPath != "/tok" {
				t.Errorf("TokenPath = %q", acc.TokenPath)
			}
			if derefString(acc.Label) != tc.label || derefString(acc.Color) != tc.color {
				t.Errorf("label %q color %q, want %q %q", derefString(acc.Label), derefString(acc.Color), tc.label, tc.color)
			}
		})
	}
}

func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func TestLoadOrCreateToken(t *testing.T) {
	t.Setenv("WA_BRIDGE_TOKEN", "")
	path := filepath.Join(t.TempDir(), "token")

	token, err := loadOrCreateToken(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(token) < 40 {
		t.Fatalf("token too short: %d", len(token))
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("token mode = %o, want 600", perm)
	}

	again, err := loadOrCreateToken(path)
	if err != nil || again != token {
		t.Fatalf("second load = %q, %v; want the stored token", again, err)
	}

	t.Setenv("WA_BRIDGE_TOKEN", "from-env")
	if got, _ := loadOrCreateToken(path); got != "from-env" {
		t.Fatalf("WA_BRIDGE_TOKEN ignored: %q", got)
	}
}

func TestLoadCreatesStateWithTightModes(t *testing.T) {
	_, instance := isolateEnv(t, "WA_BRIDGE_TOKEN", "WA_BRIDGE_PORT", "WA_BRIDGE_INSTANCES", "WA_DEVICE_NAME", "WA_QUIET_HOURS", "WA_SEND_TYPING")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Home != instance || c.Port != DefaultPort || c.DeviceName != DefaultDeviceName {
		t.Fatalf("unexpected config: home %q port %d device %q", c.Home, c.Port, c.DeviceName)
	}
	for _, d := range []string{instance, c.MediaDir, c.ModelsDir, filepath.Dir(c.LogFile)} {
		info, err := os.Stat(d)
		if err != nil {
			t.Fatal(err)
		}
		if !info.IsDir() {
			t.Fatalf("%s is not a directory", d)
		}
	}
	info, err := os.Stat(c.TokenPath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("token mode = %o, want 600", perm)
	}
}

func TestLoadRejectsInvalidValues(t *testing.T) {
	cases := map[string]string{
		"WA_BRIDGE_PORT":      "70000",
		"WA_SENDS_PER_HOUR":   "0",
		"WA_SEND_TYPING":      "sometimes",
		"WA_QUIET_HOURS":      "late",
		"WA_DEVICE_NAME":      strings.Repeat("x", deviceNameMax+1),
		"WA_BRIDGE_INSTANCES": "7790,7790",
	}
	for name, value := range cases {
		t.Run(name, func(t *testing.T) {
			isolateEnv(t, "WA_BRIDGE_TOKEN")
			t.Setenv(name, value)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("err = %v, want an error naming %s", err, name)
			}
		})
	}
}

func TestLoadRefusesHomeWithQuestionMark(t *testing.T) {
	isolateEnv(t)
	t.Setenv("WA_BRIDGE_HOME", filepath.Join(t.TempDir(), "state?x"))
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "WA_BRIDGE_HOME") {
		t.Fatalf("want a WA_BRIDGE_HOME error, got %v", err)
	}
}
