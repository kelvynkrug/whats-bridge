// Package logx sets up structured JSON logging with a trace id per operation and
// redaction of secrets. Message bodies are only logged at debug level: callers put them
// under the "text" key and the handler drops it otherwise.
package logx

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

type ctxKey struct{}

// redactedKeys are attribute keys whose values never reach the log.
var redactedKeys = map[string]bool{
	"token":         true,
	"confirmtoken":  true,
	"authorization": true,
	"password":      true,
	"secret":        true,
	"mediakey":      true,
	"noisekey":      true,
	"identitykey":   true,
}

// debugOnlyKeys are attribute keys with message content, kept only at debug level.
var debugOnlyKeys = map[string]bool{
	"text":    true,
	"caption": true,
	"body":    true,
}

// Options configures New.
type Options struct {
	// Level is debug, info, warn or error. Unknown values mean info.
	Level string
	// File is the JSONL log file. Empty logs to stderr only.
	File string
	// Stderr also writes to stderr when File is set.
	Stderr bool
}

// New builds the process logger and returns a closer for the log file.
func New(opts Options) (*slog.Logger, func() error, error) {
	level := ParseLevel(opts.Level)
	var out io.Writer = os.Stderr
	closer := func() error { return nil }
	if opts.File != "" {
		if err := os.MkdirAll(filepath.Dir(opts.File), 0o700); err != nil {
			return nil, nil, err
		}
		f, err := os.OpenFile(opts.File, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return nil, nil, err
		}
		closer = f.Close
		out = f
		if opts.Stderr {
			out = io.MultiWriter(f, os.Stderr)
		}
	}
	return slog.New(NewHandler(out, level)), closer, nil
}

// ParseLevel maps a LOG_LEVEL string to a slog level.
func ParseLevel(s string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug", "trace":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error", "fatal":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// NewHandler wraps a JSON handler with redaction and trace id injection.
func NewHandler(w io.Writer, level slog.Level) slog.Handler {
	debug := level <= slog.LevelDebug
	json := slog.NewJSONHandler(w, &slog.HandlerOptions{
		Level: level,
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			key := strings.ToLower(a.Key)
			if redactedKeys[key] {
				return slog.String(a.Key, "[redacted]")
			}
			if debugOnlyKeys[key] && !debug {
				return slog.Attr{}
			}
			return a
		},
	})
	return &traceHandler{Handler: json}
}

type traceHandler struct{ slog.Handler }

func (h *traceHandler) Handle(ctx context.Context, r slog.Record) error {
	if id := TraceID(ctx); id != "" {
		r.AddAttrs(slog.String("traceId", id))
	}
	return h.Handler.Handle(ctx, r)
}

func (h *traceHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &traceHandler{Handler: h.Handler.WithAttrs(attrs)}
}

func (h *traceHandler) WithGroup(name string) slog.Handler {
	return &traceHandler{Handler: h.Handler.WithGroup(name)}
}

// WithoutPath drops the file path from an error of the file system: the folders of the
// media have the JID of the chat in their name.
func WithoutPath(err error) error {
	var path *fs.PathError
	if errors.As(err, &path) {
		return fmt.Errorf("%s: %w", path.Op, path.Err)
	}
	var link *os.LinkError
	if errors.As(err, &link) {
		return fmt.Errorf("%s: %w", link.Op, link.Err)
	}
	return err
}

// NewTraceID returns a random 16 hex character id.
func NewTraceID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// WithTraceID stores a trace id in the context.
func WithTraceID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, ctxKey{}, id)
}

// TraceID reads the trace id from the context, or "".
func TraceID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(ctxKey{}).(string)
	return id
}

// EnsureTraceID returns ctx with a trace id, creating one if missing.
func EnsureTraceID(ctx context.Context) (context.Context, string) {
	if id := TraceID(ctx); id != "" {
		return ctx, id
	}
	id := NewTraceID()
	return WithTraceID(ctx, id), id
}
