package logx

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func logLine(t *testing.T, level slog.Level, log func(*slog.Logger)) (map[string]any, string) {
	t.Helper()
	var buf bytes.Buffer
	log(slog.New(NewHandler(&buf, level)))
	raw := buf.String()
	var rec map[string]any
	if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	return rec, raw
}

func TestRedaction(t *testing.T) {
	const secret = "s3cr3t-value"
	cases := []struct {
		key  string
		want any
	}{
		{"token", "[redacted]"},
		{"confirmToken", "[redacted]"},
		{"Authorization", "[redacted]"},
		{"password", "[redacted]"},
		{"secret", "[redacted]"},
		{"mediaKey", "[redacted]"},
		{"noiseKey", "[redacted]"},
		{"identityKey", "[redacted]"},
		{"chat", secret},
	}
	for _, tc := range cases {
		t.Run(tc.key, func(t *testing.T) {
			for _, level := range []slog.Level{slog.LevelDebug, slog.LevelInfo} {
				rec, raw := logLine(t, level, func(l *slog.Logger) {
					l.Error("op", tc.key, secret)
				})
				if rec[tc.key] != tc.want {
					t.Errorf("level %v: %s = %v, want %v", level, tc.key, rec[tc.key], tc.want)
				}
				if tc.want == "[redacted]" && strings.Contains(raw, secret) {
					t.Errorf("level %v: secret leaked: %s", level, raw)
				}
			}
		})
	}
}

func TestRedactionInGroupsAndWithAttrs(t *testing.T) {
	const secret = "s3cr3t-value"
	_, raw := logLine(t, slog.LevelDebug, func(l *slog.Logger) {
		l.With("token", secret).WithGroup("req").Info("op", "confirmToken", secret, slog.Group("auth", "authorization", secret))
	})
	if strings.Contains(raw, secret) {
		t.Fatalf("secret leaked: %s", raw)
	}
	if strings.Count(raw, "[redacted]") != 3 {
		t.Fatalf("want 3 redacted values: %s", raw)
	}
}

func TestDebugOnlyKeys(t *testing.T) {
	const body = "hello from a third party"
	cases := []struct {
		key   string
		level slog.Level
		kept  bool
	}{
		{"text", slog.LevelDebug, true},
		{"caption", slog.LevelDebug, true},
		{"body", slog.LevelDebug, true},
		{"text", slog.LevelInfo, false},
		{"caption", slog.LevelInfo, false},
		{"body", slog.LevelInfo, false},
		{"Text", slog.LevelWarn, false},
		{"text", slog.LevelError, false},
	}
	for _, tc := range cases {
		t.Run(tc.key+"/"+tc.level.String(), func(t *testing.T) {
			rec, raw := logLine(t, tc.level, func(l *slog.Logger) {
				l.Error("op", tc.key, body, "chat", "c1")
			})
			_, present := rec[tc.key]
			if present != tc.kept || strings.Contains(raw, body) != tc.kept {
				t.Errorf("%s at %v: present=%v, want %v (%s)", tc.key, tc.level, present, tc.kept, raw)
			}
			if rec["chat"] != "c1" {
				t.Errorf("unrelated attribute dropped: %s", raw)
			}
		})
	}
}

func TestTraceIDInjected(t *testing.T) {
	ctx := WithTraceID(context.Background(), "abc123")
	rec, _ := logLine(t, slog.LevelInfo, func(l *slog.Logger) {
		l.With("a", 1).InfoContext(ctx, "op")
	})
	if rec["traceId"] != "abc123" {
		t.Fatalf("traceId = %v", rec["traceId"])
	}
	rec, _ = logLine(t, slog.LevelInfo, func(l *slog.Logger) {
		l.InfoContext(context.Background(), "op")
	})
	if _, ok := rec["traceId"]; ok {
		t.Fatalf("traceId without one in the context: %v", rec)
	}
}

func TestEnsureTraceID(t *testing.T) {
	ctx, id := EnsureTraceID(context.Background())
	if len(id) != 16 || TraceID(ctx) != id {
		t.Fatalf("id = %q, ctx id = %q", id, TraceID(ctx))
	}
	again, same := EnsureTraceID(ctx)
	if same != id || TraceID(again) != id {
		t.Fatalf("existing id replaced: %q", same)
	}
	var nilCtx context.Context
	if TraceID(nilCtx) != "" {
		t.Fatal("nil context must yield an empty id")
	}
}

func TestParseLevel(t *testing.T) {
	cases := map[string]slog.Level{
		"debug": slog.LevelDebug, "TRACE": slog.LevelDebug,
		"warn": slog.LevelWarn, " warning ": slog.LevelWarn,
		"error": slog.LevelError, "fatal": slog.LevelError,
		"info": slog.LevelInfo, "": slog.LevelInfo, "bogus": slog.LevelInfo,
	}
	for in, want := range cases {
		if got := ParseLevel(in); got != want {
			t.Errorf("ParseLevel(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestNewFileMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs", "daemon.log")
	logger, closeFn, err := New(Options{Level: "info", File: path})
	if err != nil {
		t.Fatal(err)
	}
	logger.Info("op", "token", "s3cr3t-value")
	if err := closeFn(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("log file mode = %o, want 600", perm)
	}
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), "s3cr3t-value") {
		t.Fatalf("secret leaked to file: %s", data)
	}
}
