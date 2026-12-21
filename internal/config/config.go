// Package config reads the environment, the layered .env files and account.json, and
// resolves every path under the state directory. Nothing outside WA_BRIDGE_HOME is
// written at runtime.
package config

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

// Defaults that differ from the earlier Node.js bridge so both can run side by side.
const (
	DefaultPort       = 7790
	DefaultDeviceName = "whats-bridge"
	DefaultHomeName   = ".whats-bridge"
	// Host is the only address the daemon binds to.
	Host = "127.0.0.1"
	// deviceNameMax is how much of the device name fits in the phone's linked devices list.
	deviceNameMax = 40
)

// Account is the human identity of this instance, from $WA_BRIDGE_HOME/account.json.
type Account struct {
	Label       *string `json:"label"`
	Description *string `json:"description"`
	Color       *string `json:"color"`
	TokenPath   string  `json:"tokenPath"`
}

// Retention holds retention windows in days; 0 disables that cleanup.
type Retention struct {
	MessagesDays int `json:"messagesDays"`
	MediaDays    int `json:"mediaDays"`
	MetricsDays  int `json:"metricsDays"`
}

// InstanceRef is one instance on this machine, from WA_BRIDGE_INSTANCES.
type InstanceRef struct {
	Port       int
	PublicPort *int
}

// QuietHours is a daily window, in minutes since midnight, that may cross midnight.
type QuietHours struct {
	StartMinute int
	EndMinute   int
	Raw         string
}

// Ends is the first minute after t that is out of the window, in t's location, when t is
// inside it; t itself otherwise.
func (q QuietHours) Ends(t time.Time) time.Time {
	if !q.Contains(t) {
		return t
	}
	end := time.Date(t.Year(), t.Month(), t.Day(), q.EndMinute/60, q.EndMinute%60, 0, 0, t.Location())
	if !end.After(t) {
		end = end.AddDate(0, 0, 1)
	}
	return end
}

// Contains reports whether t falls inside the window, in t's location.
func (q QuietHours) Contains(t time.Time) bool {
	m := t.Hour()*60 + t.Minute()
	if q.StartMinute > q.EndMinute {
		return m >= q.StartMinute || m < q.EndMinute
	}
	return m >= q.StartMinute && m < q.EndMinute
}

// AutoReply configures the autoreply mode (ADR 0013): sends without a human per message,
// for a trusted local executor holding its own token. Off by default.
type AutoReply struct {
	Enabled bool
	// TokenPath holds the mode's own Bearer token, accepted only on POST /auto/reply.
	TokenPath string
	// Token is empty while the mode was never enabled for this state folder.
	Token string
	// PerHour and PerDay cap the mode's replies; the gate's hourly and daily limits do not
	// count them.
	PerHour int
	PerDay  int
	// ChatMinInterval is the shortest gap between two replies in the same chat.
	ChatMinInterval time.Duration
	// InboundWindow is how old the chat's latest message, from the other person, may be.
	InboundWindow time.Duration
	// MaxChars caps the reply text, in characters.
	MaxChars int
	// TakeoverPause is how long a message from the account sent by anything else pauses
	// the mode in that chat, counted from the message.
	TakeoverPause time.Duration
	// OwnerJID is the owner's own chat (WA_AUTOREPLY_OWNER_JID), empty when none. The mode
	// may write to it without a message to answer, up to OwnerPerHour an hour.
	OwnerJID     string
	OwnerPerHour int
	// ApprovalWindow is how old the owner's /admin message may be to release a reply, and
	// ApprovalConversation how recent the conversation with the person must be.
	ApprovalWindow       time.Duration
	ApprovalConversation time.Duration
	// FollowUp is the follow-up message (ADR 0014): a message that starts again a
	// conversation the person left without an answer. Off unless FollowUp.Enabled.
	FollowUp FollowUp
	// Stages are the labels POST /auto/stage may put on a chat, one at a time (ADR 0016).
	// Empty turns the route off.
	Stages []string
}

// FollowUp configures POST /auto/follow-up (ADR 0014).
type FollowUp struct {
	Enabled bool
	// PerDay caps the follow-ups in the last 24 hours, inside the mode's own limits.
	PerDay int
	// ChatInterval is the shortest gap between two follow-ups in the same chat.
	ChatInterval time.Duration
	// InboundWindow is how old the latest message from the person may be.
	InboundWindow time.Duration
	// MaxUnanswered caps the follow-ups delivered in a chat since the person last wrote.
	MaxUnanswered int
}

var ownerJIDPattern = regexp.MustCompile(`^[0-9]{5,20}@(s\.whatsapp\.net|lid)$`)

// Config is the resolved configuration of one daemon instance.
type Config struct {
	// Warnings are problems Load fixed or could not fix, for the daemon to log at boot.
	Warnings      []string
	Home          string
	DBPath        string
	SessionDBPath string
	MediaDir      string
	LogFile       string
	BlocklistPath string
	ModelsDir     string
	LockPath      string
	TokenPath     string

	Port  int
	Token string

	WhisperBin      string
	WhisperModel    string
	WhisperLanguage string
	FFmpegBin       string

	QuietHours   QuietHours
	SendMaxDelay time.Duration
	// SendTyping shows "online" and "typing" during the human delay of a send (WA_SEND_TYPING).
	SendTyping        bool
	DraftTTL          time.Duration
	SendsPerHour      int
	SendsPerDay       int
	NewContactsPerDay int
	ChatMinInterval   time.Duration
	// SendGapMin and SendGapMax bound the random wait before a send to someone other than
	// the last recipient (WA_SEND_GAP_MIN_SECONDS, WA_SEND_GAP_MAX_SECONDS).
	SendGapMin time.Duration
	SendGapMax time.Duration

	HistoryDays      int
	MediaConcurrency int
	DeviceName       string
	Retention        Retention
	Instances        []InstanceRef
	LogLevel         string
	ProtocolDebug    bool
	Account          Account
	AutoReply        AutoReply
}

// HomeDir resolves the state directory from WA_BRIDGE_HOME or the default.
func HomeDir() string {
	if h := strings.TrimSpace(os.Getenv("WA_BRIDGE_HOME")); h != "" {
		abs, err := filepath.Abs(ExpandHome(h))
		if err == nil {
			return abs
		}
		return h
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, DefaultHomeName)
}

// Port resolves WA_BRIDGE_PORT or the default, without touching the disk.
func Port() (int, error) {
	return intEnv("WA_BRIDGE_PORT", DefaultPort, 1)
}

// Load builds the daemon configuration from the environment, creating the state
// directories and the token on first run. Call LoadLayeredEnv first.
func Load() (*Config, error) {
	home := HomeDir()
	// The SQLite data source name ends the path at the first "?".
	if strings.Contains(home, "?") {
		return nil, fmt.Errorf("invalid WA_BRIDGE_HOME: %q (the path cannot contain \"?\")", home)
	}
	for _, d := range []string{home, filepath.Join(home, "media"), filepath.Join(home, "logs"), filepath.Join(home, "models")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, fmt.Errorf("create %s: %w", d, err)
		}
	}

	c := &Config{
		Home:            home,
		DBPath:          filepath.Join(home, "wa.db"),
		SessionDBPath:   filepath.Join(home, "session.db"),
		MediaDir:        filepath.Join(home, "media"),
		LogFile:         filepath.Join(home, "logs", "daemon.log"),
		BlocklistPath:   filepath.Join(home, "blocklist.json"),
		ModelsDir:       filepath.Join(home, "models"),
		LockPath:        filepath.Join(home, ".lock"),
		TokenPath:       filepath.Join(home, "token"),
		WhisperBin:      envOr("WHISPER_BIN", "whisper-cli"),
		WhisperModel:    ExpandHome(envOr("WHISPER_MODEL", filepath.Join(home, "models", "ggml-large-v3-turbo.bin"))),
		WhisperLanguage: envOr("WHISPER_LANGUAGE", "pt"),
		FFmpegBin:       envOr("FFMPEG_BIN", "ffmpeg"),
		LogLevel:        envOr("LOG_LEVEL", "info"),
	}

	var err error
	ints := []struct {
		name     string
		fallback int
		min      int
		dst      *int
	}{
		{"WA_BRIDGE_PORT", DefaultPort, 1, &c.Port},
		{"WA_SENDS_PER_HOUR", 10, 1, &c.SendsPerHour},
		{"WA_SENDS_PER_DAY", 40, 1, &c.SendsPerDay},
		{"WA_NEW_CONTACTS_PER_DAY", 3, 0, &c.NewContactsPerDay},
		{"WA_HISTORY_DAYS", 7, 0, &c.HistoryDays},
		{"WA_MEDIA_CONCURRENCY", 10, 1, &c.MediaConcurrency},
		{"WA_RETENTION_MESSAGES_DAYS", 0, 0, &c.Retention.MessagesDays},
		{"WA_RETENTION_MEDIA_DAYS", 30, 0, &c.Retention.MediaDays},
		{"WA_RETENTION_METRICS_DAYS", 30, 0, &c.Retention.MetricsDays},
	}
	for _, i := range ints {
		if *i.dst, err = intEnv(i.name, i.fallback, i.min); err != nil {
			return nil, err
		}
	}
	if c.Port > 65535 {
		return nil, fmt.Errorf("invalid WA_BRIDGE_PORT: %d (expected 1 to 65535)", c.Port)
	}

	durations := []struct {
		name     string
		fallback int
		unit     time.Duration
		dst      *time.Duration
	}{
		{"WA_SEND_MAX_DELAY_MS", 45_000, time.Millisecond, &c.SendMaxDelay},
		{"WA_DRAFT_TTL_MS", 300_000, time.Millisecond, &c.DraftTTL},
		{"WA_CHAT_MIN_INTERVAL_SECONDS", 30, time.Second, &c.ChatMinInterval},
		{"WA_SEND_GAP_MIN_SECONDS", 60, time.Second, &c.SendGapMin},
		{"WA_SEND_GAP_MAX_SECONDS", 90, time.Second, &c.SendGapMax},
	}
	for _, d := range durations {
		n, err := intEnv(d.name, d.fallback, 0)
		if err != nil {
			return nil, err
		}
		*d.dst = time.Duration(n) * d.unit
	}

	if c.SendGapMax < c.SendGapMin {
		return nil, fmt.Errorf("WA_SEND_GAP_MAX_SECONDS (%v) is below WA_SEND_GAP_MIN_SECONDS (%v)", c.SendGapMax, c.SendGapMin)
	}

	if c.SendTyping, err = boolEnv("WA_SEND_TYPING", false); err != nil {
		return nil, err
	}
	if c.ProtocolDebug, err = boolEnv("WA_PROTOCOL_DEBUG", false); err != nil {
		return nil, err
	}
	if c.QuietHours, err = ParseQuietHours(envOr("WA_QUIET_HOURS", "23:00-07:00")); err != nil {
		return nil, err
	}
	if c.DeviceName, err = deviceName(); err != nil {
		return nil, err
	}
	if c.Instances, err = ParseInstances(os.Getenv("WA_BRIDGE_INSTANCES")); err != nil {
		return nil, err
	}
	if c.Account, err = loadAccount(home, c.TokenPath); err != nil {
		return nil, err
	}
	if c.Token, err = loadOrCreateToken(c.TokenPath); err != nil {
		return nil, err
	}
	if c.AutoReply, c.Warnings, err = loadAutoReply(home, c.Token); err != nil {
		return nil, err
	}
	return c, nil
}

// loadAutoReply reads the WA_AUTOREPLY_* variables. The token file is created only once
// the mode is enabled, and is read whenever it exists, so a token handed out before the
// mode was turned off gets AUTOREPLY_DISABLED instead of 401.
func loadAutoReply(home, apiToken string) (AutoReply, []string, error) {
	a := AutoReply{TokenPath: filepath.Join(home, "autoreply-token")}
	var warnings []string
	var err error
	if a.Enabled, err = boolEnv("WA_AUTOREPLY_ENABLED", false); err != nil {
		return a, nil, err
	}
	if a.FollowUp.Enabled, err = boolEnv("WA_AUTOREPLY_FOLLOWUP_ENABLED", false); err != nil {
		return a, nil, err
	}
	if a.FollowUp.Enabled && !a.Enabled {
		warnings = append(warnings, "WA_AUTOREPLY_FOLLOWUP_ENABLED has no effect without WA_AUTOREPLY_ENABLED=true")
	}
	ints := []struct {
		name     string
		fallback int
		min      int
		dst      *int
	}{
		{"WA_AUTOREPLY_PER_HOUR", 60, 1, &a.PerHour},
		{"WA_AUTOREPLY_PER_DAY", 300, 1, &a.PerDay},
		{"WA_AUTOREPLY_MAX_CHARS", 1500, 1, &a.MaxChars},
		{"WA_AUTOREPLY_OWNER_PER_HOUR", 20, 1, &a.OwnerPerHour},
		{"WA_AUTOREPLY_FOLLOWUP_PER_DAY", 20, 1, &a.FollowUp.PerDay},
		{"WA_AUTOREPLY_FOLLOWUP_MAX_UNANSWERED", 2, 1, &a.FollowUp.MaxUnanswered},
	}
	for _, i := range ints {
		if *i.dst, err = intEnv(i.name, i.fallback, i.min); err != nil {
			return a, nil, err
		}
	}
	durations := []struct {
		name     string
		fallback int
		min      int
		unit     time.Duration
		dst      *time.Duration
	}{
		{"WA_AUTOREPLY_CHAT_MIN_INTERVAL_SECONDS", 20, 0, time.Second, &a.ChatMinInterval},
		{"WA_AUTOREPLY_INBOUND_WINDOW_SECONDS", 600, 1, time.Second, &a.InboundWindow},
		{"WA_AUTOREPLY_TAKEOVER_PAUSE_MINUTES", 720, 1, time.Minute, &a.TakeoverPause},
		{"WA_AUTOREPLY_APPROVAL_WINDOW_MINUTES", 30, 1, time.Minute, &a.ApprovalWindow},
		{"WA_AUTOREPLY_APPROVAL_CONVERSATION_HOURS", 24, 1, time.Hour, &a.ApprovalConversation},
		{"WA_AUTOREPLY_FOLLOWUP_CHAT_INTERVAL_HOURS", 72, 1, time.Hour, &a.FollowUp.ChatInterval},
		{"WA_AUTOREPLY_FOLLOWUP_INBOUND_DAYS", 30, 1, 24 * time.Hour, &a.FollowUp.InboundWindow},
	}
	for _, d := range durations {
		n, err := intEnv(d.name, d.fallback, d.min)
		if err != nil {
			return a, nil, err
		}
		*d.dst = time.Duration(n) * d.unit
	}
	a.OwnerJID = strings.ToLower(strings.TrimSpace(os.Getenv("WA_AUTOREPLY_OWNER_JID")))
	if a.OwnerJID != "" && !ownerJIDPattern.MatchString(a.OwnerJID) {
		return a, nil, fmt.Errorf("WA_AUTOREPLY_OWNER_JID must be a phone JID (digits@s.whatsapp.net) or a LID (digits@lid), without a device suffix")
	}
	if a.Stages, err = autoStages(os.Getenv("WA_AUTOREPLY_STAGES")); err != nil {
		return a, nil, err
	}
	if len(a.Stages) > 0 && !a.Enabled {
		warnings = append(warnings, "WA_AUTOREPLY_STAGES has no effect without WA_AUTOREPLY_ENABLED=true")
	}
	if a.PerDay < a.PerHour {
		return a, nil, fmt.Errorf("WA_AUTOREPLY_PER_DAY (%d) is below WA_AUTOREPLY_PER_HOUR (%d)", a.PerDay, a.PerHour)
	}

	if data, err := os.ReadFile(a.TokenPath); err == nil {
		a.Token = strings.TrimSpace(string(data))
		if info, err := os.Stat(a.TokenPath); err == nil && info.Mode().Perm() != 0o600 {
			if err := os.Chmod(a.TokenPath, 0o600); err != nil {
				warnings = append(warnings, fmt.Sprintf("%s has mode %o and could not be fixed: %v", a.TokenPath, info.Mode().Perm(), err))
			} else {
				warnings = append(warnings, fmt.Sprintf("%s had mode %o; changed to 600", a.TokenPath, info.Mode().Perm()))
			}
		}
	} else if !os.IsNotExist(err) {
		return a, nil, err
	}
	if a.Token == "" && a.Enabled {
		if a.Token, err = createToken(a.TokenPath); err != nil {
			return a, nil, err
		}
	}
	if a.Token != "" && a.Token == apiToken {
		return a, nil, fmt.Errorf("%s holds the same token as the API; delete it and restart to get a new one", a.TokenPath)
	}
	return a, warnings, nil
}

// autoStages parses WA_AUTOREPLY_STAGES: names of labels separated by commas.
func autoStages(raw string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, name := range strings.Split(raw, ",") {
		name = strings.Join(strings.Fields(name), " ")
		if name == "" {
			continue
		}
		key := domain.LabelKey(name)
		if seen[key] {
			return nil, fmt.Errorf("WA_AUTOREPLY_STAGES has %q twice", name)
		}
		seen[key] = true
		out = append(out, name)
	}
	return out, nil
}

// RestrictStateDir applies chmod 700 to the state directory and 600 to the session
// database files. Failures are returned as warnings, never errors: a Docker bind mount may
// refuse chmod and that must not stop the boot.
func (c *Config) RestrictStateDir() []string {
	var warnings []string
	if err := os.Chmod(c.Home, 0o700); err != nil {
		warnings = append(warnings, fmt.Sprintf("could not chmod 700 %s: %v", c.Home, err))
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		p := c.SessionDBPath + suffix
		if _, err := os.Stat(p); err != nil {
			continue
		}
		if err := os.Chmod(p, 0o600); err != nil {
			warnings = append(warnings, fmt.Sprintf("could not chmod 600 %s: %v", p, err))
		}
	}
	return warnings
}

var quietHoursRe = regexp.MustCompile(`^(\d{1,2}):(\d{2})-(\d{1,2}):(\d{2})$`)

// ParseQuietHours parses "23:00-07:00".
func ParseQuietHours(raw string) (QuietHours, error) {
	raw = strings.TrimSpace(raw)
	m := quietHoursRe.FindStringSubmatch(raw)
	if m == nil {
		return QuietHours{}, fmt.Errorf("invalid WA_QUIET_HOURS: %q (expected HH:MM-HH:MM)", raw)
	}
	n := func(s string) int { v, _ := strconv.Atoi(s); return v }
	sh, sm, eh, em := n(m[1]), n(m[2]), n(m[3]), n(m[4])
	if sh > 23 || eh > 23 || sm > 59 || em > 59 {
		return QuietHours{}, fmt.Errorf("invalid WA_QUIET_HOURS: %q (hours go from 00 to 23, minutes from 00 to 59)", raw)
	}
	return QuietHours{StartMinute: sh*60 + sm, EndMinute: eh*60 + em, Raw: raw}, nil
}

var portRe = regexp.MustCompile(`^\d{1,5}$`)

// ParseInstances parses WA_BRIDGE_INSTANCES ("7790:8443,7791:8444"): the daemon port and,
// optionally, the public port. Empty yields an empty list; invalid input is an error.
func ParseInstances(raw string) ([]InstanceRef, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return []InstanceRef{}, nil
	}
	invalid := func(why string) error {
		return fmt.Errorf("invalid WA_BRIDGE_INSTANCES: %q (%s; expected \"7790:8443,7791:8444\")", text, why)
	}
	port := func(v string) (int, error) {
		if !portRe.MatchString(v) {
			return 0, invalid(fmt.Sprintf("malformed port %q", v))
		}
		n, _ := strconv.Atoi(v)
		if n < 1 || n > 65535 {
			return 0, invalid(fmt.Sprintf("port %d outside 1 to 65535", n))
		}
		return n, nil
	}

	var out []InstanceRef
	seen := map[int]bool{}
	seenPublic := map[int]bool{}
	for _, item := range strings.Split(text, ",") {
		item = strings.TrimSpace(item)
		parts := strings.Split(item, ":")
		if len(parts) > 2 {
			return nil, invalid(fmt.Sprintf("malformed item %q", item))
		}
		p, err := port(parts[0])
		if err != nil {
			return nil, err
		}
		ref := InstanceRef{Port: p}
		if len(parts) == 2 {
			pp, err := port(parts[1])
			if err != nil {
				return nil, err
			}
			ref.PublicPort = &pp
		}
		if seen[ref.Port] {
			return nil, invalid(fmt.Sprintf("repeated port %d", ref.Port))
		}
		if ref.PublicPort != nil && seenPublic[*ref.PublicPort] {
			return nil, invalid(fmt.Sprintf("repeated port %d", *ref.PublicPort))
		}
		seen[ref.Port] = true
		if ref.PublicPort != nil {
			seenPublic[*ref.PublicPort] = true
		}
		out = append(out, ref)
	}
	return out, nil
}

// boolEnv reads a true/false variable; empty is the fallback.
func boolEnv(name string, fallback bool) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "":
		return fallback, nil
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	}
	return false, fmt.Errorf("invalid %s: %q (expected true or false)", name, os.Getenv(name))
}

func envOr(name, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return fallback
}

// intEnv reads an integer >= min; missing uses the fallback, invalid is an error.
func intEnv(name string, fallback, min int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < min {
		return 0, fmt.Errorf("invalid %s: %q (expected integer >= %d)", name, raw, min)
	}
	return v, nil
}

func deviceName() (string, error) {
	raw := strings.TrimSpace(os.Getenv("WA_DEVICE_NAME"))
	if raw == "" {
		return DefaultDeviceName, nil
	}
	if len([]rune(raw)) > deviceNameMax {
		return "", fmt.Errorf("invalid WA_DEVICE_NAME: %q (at most %d characters)", raw, deviceNameMax)
	}
	return raw, nil
}

var colorRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// loadAccount reads account.json. Missing is normal; invalid is an error so it never
// fails silently.
func loadAccount(home, tokenPath string) (Account, error) {
	acc := Account{TokenPath: tokenPath}
	path := filepath.Join(home, "account.json")
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return acc, nil
	}
	if err != nil {
		return acc, err
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return acc, fmt.Errorf("invalid account.json at %s: %w", path, err)
	}
	text := func(key string) (*string, error) {
		v, ok := raw[key]
		if !ok || v == nil {
			return nil, nil
		}
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("account.json: %q must be a string", key)
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return nil, nil
		}
		return &s, nil
	}
	if acc.Label, err = text("label"); err != nil {
		return acc, err
	}
	if acc.Description, err = text("description"); err != nil {
		return acc, err
	}
	if acc.Color, err = text("color"); err != nil {
		return acc, err
	}
	if acc.Color != nil && !colorRe.MatchString(*acc.Color) {
		return acc, fmt.Errorf("account.json: \"color\" must be #rrggbb (got %q)", *acc.Color)
	}
	return acc, nil
}

// loadOrCreateToken reads the Bearer token, generating one with mode 600 on first run.
// WA_BRIDGE_TOKEN overrides the file.
func loadOrCreateToken(path string) (string, error) {
	if t := os.Getenv("WA_BRIDGE_TOKEN"); t != "" {
		return t, nil
	}
	if data, err := os.ReadFile(path); err == nil {
		if t := strings.TrimSpace(string(data)); t != "" {
			return t, nil
		}
	}
	return createToken(path)
}

// createToken writes a new random token to path with mode 600.
func createToken(path string) (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(b[:])
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		return "", err
	}
	return token, os.Chmod(path, 0o600)
}
