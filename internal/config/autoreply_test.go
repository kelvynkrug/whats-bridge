package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

var autoReplyVars = []string{
	"WA_BRIDGE_TOKEN", "WA_AUTOREPLY_ENABLED", "WA_AUTOREPLY_PER_HOUR", "WA_AUTOREPLY_PER_DAY",
	"WA_AUTOREPLY_CHAT_MIN_INTERVAL_SECONDS", "WA_AUTOREPLY_INBOUND_WINDOW_SECONDS",
	"WA_AUTOREPLY_MAX_CHARS", "WA_AUTOREPLY_TAKEOVER_PAUSE_MINUTES",
	"WA_AUTOREPLY_OWNER_JID", "WA_AUTOREPLY_OWNER_PER_HOUR",
	"WA_AUTOREPLY_APPROVAL_WINDOW_MINUTES", "WA_AUTOREPLY_APPROVAL_CONVERSATION_HOURS",
	"WA_AUTOREPLY_FOLLOWUP_ENABLED", "WA_AUTOREPLY_FOLLOWUP_PER_DAY",
	"WA_AUTOREPLY_FOLLOWUP_CHAT_INTERVAL_HOURS", "WA_AUTOREPLY_FOLLOWUP_INBOUND_DAYS",
	"WA_AUTOREPLY_FOLLOWUP_MAX_UNANSWERED", "WA_AUTOREPLY_STAGES",
}

func TestAutoReplyDefaultsOff(t *testing.T) {
	_, instance := isolateEnv(t, autoReplyVars...)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	a := c.AutoReply
	want := AutoReply{
		TokenPath: filepath.Join(instance, "autoreply-token"), PerHour: 60, PerDay: 300,
		ChatMinInterval: 20 * time.Second, InboundWindow: 10 * time.Minute, MaxChars: 1500, TakeoverPause: 12 * time.Hour,
		OwnerPerHour: 20, ApprovalWindow: 30 * time.Minute, ApprovalConversation: 24 * time.Hour,
		FollowUp: FollowUp{PerDay: 20, ChatInterval: 72 * time.Hour, InboundWindow: 30 * 24 * time.Hour, MaxUnanswered: 2},
	}
	if !reflect.DeepEqual(a, want) {
		t.Fatalf("got %+v\nwant %+v", a, want)
	}
	if _, err := os.Stat(a.TokenPath); !os.IsNotExist(err) {
		t.Fatalf("a disabled mode created its token: %v", err)
	}
}

func TestAutoReplyStages(t *testing.T) {
	isolateEnv(t, autoReplyVars...)
	t.Setenv("WA_AUTOREPLY_ENABLED", "true")
	t.Setenv("WA_AUTOREPLY_STAGES", " Novo ,Em   negociação,, Fechado,")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(c.AutoReply.Stages, "|"); got != "Novo|Em negociação|Fechado" {
		t.Fatalf("stages %q", got)
	}
}

func TestAutoReplyTokenIsCreatedWhenEnabled(t *testing.T) {
	isolateEnv(t, autoReplyVars...)
	t.Setenv("WA_AUTOREPLY_ENABLED", "true")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.AutoReply.Token) < 40 || c.AutoReply.Token == c.Token {
		t.Fatalf("token %q (API %q)", c.AutoReply.Token, c.Token)
	}
	info, err := os.Stat(c.AutoReply.TokenPath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("autoreply token mode = %o, want 600", perm)
	}

	again, err := Load()
	if err != nil || again.AutoReply.Token != c.AutoReply.Token {
		t.Fatalf("second load: %v", err)
	}
	t.Setenv("WA_AUTOREPLY_ENABLED", "false")
	off, err := Load()
	if err != nil || off.AutoReply.Enabled || off.AutoReply.Token != c.AutoReply.Token {
		t.Fatalf("a disabled mode still reads its token, to answer AUTOREPLY_DISABLED: %+v %v", off.AutoReply, err)
	}
}

func TestAutoReplyTokenMustDifferFromTheAPIToken(t *testing.T) {
	_, instance := isolateEnv(t, autoReplyVars...)
	t.Setenv("WA_BRIDGE_TOKEN", "same")
	writeTestFile(t, filepath.Join(instance, "autoreply-token"), "same\n")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "autoreply-token") {
		t.Fatalf("err = %v", err)
	}
}

func TestAutoReplyRejectsInvalidValues(t *testing.T) {
	cases := map[string]string{
		"WA_AUTOREPLY_ENABLED":                      "maybe",
		"WA_AUTOREPLY_PER_HOUR":                     "0",
		"WA_AUTOREPLY_PER_DAY":                      "-1",
		"WA_AUTOREPLY_CHAT_MIN_INTERVAL_SECONDS":    "-1",
		"WA_AUTOREPLY_INBOUND_WINDOW_SECONDS":       "0",
		"WA_AUTOREPLY_MAX_CHARS":                    "x",
		"WA_AUTOREPLY_TAKEOVER_PAUSE_MINUTES":       "0",
		"WA_AUTOREPLY_OWNER_PER_HOUR":               "0",
		"WA_AUTOREPLY_APPROVAL_WINDOW_MINUTES":      "0",
		"WA_AUTOREPLY_APPROVAL_CONVERSATION_HOURS":  "x",
		"WA_AUTOREPLY_OWNER_JID":                    "120363000000000001@g.us",
		"WA_AUTOREPLY_FOLLOWUP_ENABLED":             "sim",
		"WA_AUTOREPLY_FOLLOWUP_PER_DAY":             "0",
		"WA_AUTOREPLY_FOLLOWUP_CHAT_INTERVAL_HOURS": "0",
		"WA_AUTOREPLY_FOLLOWUP_INBOUND_DAYS":        "x",
		"WA_AUTOREPLY_FOLLOWUP_MAX_UNANSWERED":      "0",
		"WA_AUTOREPLY_STAGES":                       "Novo, Proposta,novo",
	}
	for name, value := range cases {
		t.Run(name, func(t *testing.T) {
			isolateEnv(t, autoReplyVars...)
			t.Setenv(name, value)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("err = %v, want an error naming %s", err, name)
			}
		})
	}
	isolateEnv(t, autoReplyVars...)
	t.Setenv("WA_AUTOREPLY_PER_HOUR", "100")
	t.Setenv("WA_AUTOREPLY_PER_DAY", "50")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "WA_AUTOREPLY_PER_DAY") {
		t.Fatalf("err = %v", err)
	}
}

func TestAutoReplyTokenModeIsFixed(t *testing.T) {
	_, instance := isolateEnv(t, autoReplyVars...)
	path := filepath.Join(instance, "autoreply-token")
	writeTestFile(t, path, "auto-secret\n")
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("mode %o, want 600", perm)
	}
	if c.AutoReply.Token != "auto-secret" || len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "mode 644") ||
		strings.Contains(c.Warnings[0], "auto-secret") {
		t.Fatalf("token %q warnings %q", c.AutoReply.Token, c.Warnings)
	}
	again, err := Load()
	if err != nil || len(again.Warnings) != 0 {
		t.Fatalf("second load warnings %q %v", again.Warnings, err)
	}
}

func TestAutoReplyOwnerJID(t *testing.T) {
	for raw, want := range map[string]string{
		" 5551999990000@s.whatsapp.net ": "5551999990000@s.whatsapp.net",
		"123456789012345@LID":            "123456789012345@lid",
	} {
		isolateEnv(t, autoReplyVars...)
		t.Setenv("WA_AUTOREPLY_OWNER_JID", raw)
		c, err := Load()
		if err != nil || c.AutoReply.OwnerJID != want {
			t.Fatalf("%q: %q %v", raw, c.AutoReply.OwnerJID, err)
		}
	}
	for _, bad := range []string{"+55 51 99999-0000", "5551999990000:3@s.whatsapp.net", "status@broadcast", "abc@lid"} {
		isolateEnv(t, autoReplyVars...)
		t.Setenv("WA_AUTOREPLY_OWNER_JID", bad)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "WA_AUTOREPLY_OWNER_JID") {
			t.Fatalf("%q: err = %v", bad, err)
		}
	}
}

func TestAutoReplyFollowUp(t *testing.T) {
	isolateEnv(t, autoReplyVars...)
	t.Setenv("WA_AUTOREPLY_ENABLED", "true")
	t.Setenv("WA_AUTOREPLY_FOLLOWUP_ENABLED", "true")
	t.Setenv("WA_AUTOREPLY_FOLLOWUP_PER_DAY", "5")
	t.Setenv("WA_AUTOREPLY_FOLLOWUP_CHAT_INTERVAL_HOURS", "48")
	t.Setenv("WA_AUTOREPLY_FOLLOWUP_INBOUND_DAYS", "7")
	t.Setenv("WA_AUTOREPLY_FOLLOWUP_MAX_UNANSWERED", "3")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	want := FollowUp{Enabled: true, PerDay: 5, ChatInterval: 48 * time.Hour, InboundWindow: 7 * 24 * time.Hour, MaxUnanswered: 3}
	if c.AutoReply.FollowUp != want || len(c.Warnings) != 0 {
		t.Fatalf("got %+v warnings %q", c.AutoReply.FollowUp, c.Warnings)
	}

	t.Setenv("WA_AUTOREPLY_ENABLED", "false")
	off, err := Load()
	if err != nil || len(off.Warnings) != 1 || !strings.Contains(off.Warnings[0], "WA_AUTOREPLY_FOLLOWUP_ENABLED") {
		t.Fatalf("follow-up without the mode: warnings %q %v", off.Warnings, err)
	}
}
