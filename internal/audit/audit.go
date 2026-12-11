// Package audit is the append-only audit trail.
//
// It is the proof that no agent sent anything on the owner's WhatsApp without the human
// confirmation gate, and that every media materialization and every block left a trace.
// So: INSERT only. There is never an UPDATE or DELETE on audit, here or anywhere else. A
// wrong event is corrected by a new event, never by editing the old one.
//
// Unlike metrics there is no buffer: Record writes to SQLite before returning. If the
// process dies in the middle of a send, the audit row must already be on disk.
package audit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

// maxDetailBytes caps the size (UTF-8 bytes) of the stored detail_json per event.
const maxDetailBytes = 4096

// sensitiveKeys are detail keys that never reach the disk, not even truncated.
var sensitiveKeys = map[string]bool{
	"token": true, "authorization": true, "creds": true, "apikey": true, "password": true,
}

// Store is what Audit needs from the store.
type Store interface {
	InsertAudit(e domain.AuditEvent) error
	RecentAudit(limit int) ([]domain.AuditEvent, error)
}

// Audit owns the audit trail: it records and lists, never edits nor deletes.
type Audit struct {
	store Store
	log   *slog.Logger
}

// New creates the audit trail. log may be nil.
func New(store Store, log *slog.Logger) *Audit {
	if log == nil {
		log = slog.Default()
	}
	return &Audit{store: store, log: log}
}

// Record stores an event synchronously, after sanitizing and truncating Detail. A write
// failure is never swallowed: it is logged with the trace id and returned to the caller.
func (a *Audit) Record(e domain.AuditEvent) error {
	e.Detail = limitDetailSize(sanitizeDetail(e.Detail), maxDetailBytes)
	if err := a.store.InsertAudit(e); err != nil {
		a.log.Error("failed to store audit event", "traceId", e.TraceID, "action", string(e.Action), "error", err)
		return err
	}
	return nil
}

// Recent lists the latest audit events, newest first.
func (a *Audit) Recent(limit int) ([]domain.AuditEvent, error) {
	events, err := a.store.RecentAudit(limit)
	return domain.NonNil(events), err
}

// RedactText returns a placeholder with the text length (in UTF-16 units, like
// JavaScript), never the content.
func RedactText(text *string) string {
	if text == nil {
		return "<null>"
	}
	return fmt.Sprintf("<%d chars>", len(utf16.Encode([]rune(*text))))
}

// sanitizeDetail removes secrets and replaces the "text" key (message content) by its
// length: the audit records THAT something was sent, not the content.
func sanitizeDetail(detail map[string]any) map[string]any {
	out := make(map[string]any, len(detail))
	for k, v := range detail {
		lower := strings.ToLower(k)
		switch {
		case sensitiveKeys[lower]:
			out[k] = "<redacted>"
		case lower == "text":
			var p *string
			switch t := v.(type) {
			case string:
				p = &t
			case *string:
				p = t
			}
			out[k] = RedactText(p)
		default:
			out[k] = v
		}
	}
	return out
}

// marshalJSON encodes like JSON.stringify: no HTML escaping, no trailing newline.
func marshalJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// limitDetailSize truncates an already sanitized detail so it never becomes a dump of
// arbitrary payload.
func limitDetailSize(detail map[string]any, maxBytes int) map[string]any {
	serialized, err := marshalJSON(detail)
	if err != nil {
		return map[string]any{"truncated": true, "error": "detail is not serializable"}
	}
	if len(serialized) <= maxBytes {
		return detail
	}
	cut := max(0, maxBytes-64)
	preview := serialized[:cut]
	// Like Buffer#toString, a multi-byte character cut in half becomes U+FFFD.
	if !utf8.Valid(preview) {
		preview = []byte(strings.ToValidUTF8(string(preview), "�"))
	}
	return map[string]any{
		"truncated":     true,
		"originalBytes": len(serialized),
		"preview":       string(preview),
	}
}
