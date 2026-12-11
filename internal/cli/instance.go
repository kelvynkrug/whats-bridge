package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/kelvynkrug/whats-bridge/internal/config"
)

// instance is one daemon as the CLI sees it: its state folder and port. Resolving it
// never writes to disk, unlike config.Load.
type instance struct {
	Home      string
	Port      int
	TokenPath string
	PIDFile   string
	LogDir    string
	LogFile   string
	OutFile   string
	LockPath  string
}

// resolveInstance reads WA_BRIDGE_HOME and WA_BRIDGE_PORT (after LoadLayeredEnv).
func resolveInstance() (*instance, error) {
	port, err := config.Port()
	if err != nil {
		return nil, err
	}
	if port > 65535 {
		return nil, fmt.Errorf("invalid WA_BRIDGE_PORT: %d (expected 1 to 65535)", port)
	}
	return newInstance(config.HomeDir(), port), nil
}

func newInstance(home string, port int) *instance {
	logs := filepath.Join(home, "logs")
	return &instance{
		Home:      home,
		Port:      port,
		TokenPath: filepath.Join(home, "token"),
		PIDFile:   filepath.Join(home, "daemon.pid"),
		LogDir:    logs,
		LogFile:   filepath.Join(logs, "daemon.log"),
		OutFile:   filepath.Join(logs, "stdout.log"),
		LockPath:  filepath.Join(home, ".lock"),
	}
}

// URL is the daemon base address.
func (i *instance) URL() string {
	return "http://" + config.Host + ":" + strconv.Itoa(i.Port)
}

// DashboardURL is the dashboard address; the trailing slash matters.
func (i *instance) DashboardURL() string {
	return i.URL() + "/dashboard/"
}

// errNoToken means the daemon never ran for this instance.
var errNoToken = errors.New("the API token does not exist yet: start the daemon once (whats-bridge start)")

// token reads WA_BRIDGE_TOKEN or the token file, like the daemon does.
func (i *instance) token() (string, error) {
	if t := os.Getenv("WA_BRIDGE_TOKEN"); t != "" {
		return t, nil
	}
	data, err := os.ReadFile(i.TokenPath)
	if errors.Is(err, os.ErrNotExist) {
		return "", errNoToken
	}
	if err != nil {
		return "", err
	}
	t := strings.TrimSpace(string(data))
	if t == "" {
		return "", errNoToken
	}
	return t, nil
}

// isDefaultHome reports whether home is the default state folder, so printed commands can
// leave WA_BRIDGE_HOME out.
func isDefaultHome(home, userHome string) bool {
	return filepath.Clean(home) == filepath.Join(userHome, config.DefaultHomeName)
}

// configForHome builds the paths of a state folder without touching the disk. The
// importer uses it for the source folder, which must never be written to.
func configForHome(home string) *config.Config {
	return &config.Config{
		Home:          home,
		DBPath:        filepath.Join(home, "wa.db"),
		SessionDBPath: filepath.Join(home, "session.db"),
		MediaDir:      filepath.Join(home, "media"),
		LogFile:       filepath.Join(home, "logs", "daemon.log"),
		BlocklistPath: filepath.Join(home, "blocklist.json"),
		ModelsDir:     filepath.Join(home, "models"),
		LockPath:      filepath.Join(home, ".lock"),
		TokenPath:     filepath.Join(home, "token"),
	}
}
