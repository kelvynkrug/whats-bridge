package config

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
)

// GlobalEnvFile is the .env shared by every instance on the machine.
func GlobalEnvFile() string {
	if dir := os.Getenv("XDG_CONFIG_HOME"); dir != "" {
		return filepath.Join(dir, "whats-bridge", ".env")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "whats-bridge", ".env")
}

// LoadLayeredEnv fills the process environment from the .env files, without overriding
// what is already set. Precedence: process environment, then $WA_BRIDGE_HOME/.env, then
// the global file. Empty values are skipped in any file, so they never mask a value from a
// lower priority file. WA_BRIDGE_HOME inside the instance file is ignored: the instance
// directory comes from the environment, else the global file, else the default.
func LoadLayeredEnv() error {
	global, err := ParseEnvFile(GlobalEnvFile())
	if err != nil {
		return err
	}
	if os.Getenv("WA_BRIDGE_HOME") == "" {
		if v, ok := global["WA_BRIDGE_HOME"]; ok {
			_ = os.Setenv("WA_BRIDGE_HOME", ExpandHome(v))
		}
	}
	instance, err := ParseEnvFile(filepath.Join(HomeDir(), ".env"))
	if err != nil {
		return err
	}
	delete(instance, "WA_BRIDGE_HOME")
	for _, layer := range []map[string]string{instance, global} {
		for k, v := range layer {
			if _, set := os.LookupEnv(k); !set {
				_ = os.Setenv(k, v)
			}
		}
	}
	return nil
}

// ParseEnvFile reads KEY=VALUE lines. A missing file is an empty map. Comments (#), blank
// lines, an optional "export " prefix and surrounding single or double quotes are handled;
// keys with empty values are left out.
func ParseEnvFile(path string) (map[string]string, error) {
	out := map[string]string{}
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if len(value) >= 2 && (value[0] == '"' && value[len(value)-1] == '"' ||
			value[0] == '\'' && value[len(value)-1] == '\'') {
			value = value[1 : len(value)-1]
		} else if i := strings.Index(value, " #"); i >= 0 {
			value = strings.TrimSpace(value[:i])
		}
		if key == "" || value == "" {
			continue
		}
		out[key] = value
	}
	return out, sc.Err()
}

// ExpandHome replaces a leading ~ with the user's home directory.
func ExpandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err == nil {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}
