package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

// ------------------------------------------------------------------------------ media

// mediaStateFor derives messages.media_state from the error recorded on the media artifact.
func mediaStateFor(errText *string) domain.MediaState {
	if errText == nil {
		return domain.MediaReady
	}
	e := *errText
	switch {
	case strings.HasPrefix(e, "MEDIA_EXPIRED"):
		return domain.MediaExpired
	case strings.HasPrefix(e, "PRUNED"):
		// File removed by retention: gone from disk, but wa_media can download it again.
		return domain.MediaPending
	case strings.HasPrefix(e, "WHISPER_"), strings.HasPrefix(e, "FFMPEG_"):
		// Soft failures leave the downloaded file usable.
		return domain.MediaReady
	}
	return domain.MediaFailed
}

// marshalJSON encodes v like JSON.stringify: no HTML escaping, no trailing newline.
func marshalJSON(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

// ErrMessageGone means the message of a media artifact is not stored: it was never known, or
// its chat was forgotten while the media was on its way.
var ErrMessageGone = errors.New("message not stored")

// SaveMedia stores (or replaces) the media artifact materialized for a message and
// derives messages.media_state from it. Media never outlives its message: without one,
// nothing is stored and the error is ErrMessageGone.
func (s *Store) SaveMedia(a domain.MediaArtifact) error {
	frames, err := marshalJSON(domain.NonNil(a.FramePaths))
	if err != nil {
		return err
	}
	return s.tx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE messages SET media_state = ? WHERE id = ?`, string(mediaStateFor(a.Error)), a.MessageID)
		if err != nil {
			return err
		}
		if n, err := changes(res); err != nil {
			return err
		} else if n == 0 {
			return ErrMessageGone
		}
		_, err = tx.Exec(
			`INSERT INTO media (message_id, kind, mime, path, bytes, duration_ms, transcript,
         frames_json, view_once, error, processed_at)
       VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
       ON CONFLICT(message_id) DO UPDATE SET
         kind = excluded.kind, mime = excluded.mime, path = excluded.path,
         bytes = excluded.bytes, duration_ms = excluded.duration_ms,
         transcript = excluded.transcript, frames_json = excluded.frames_json,
         view_once = excluded.view_once, error = excluded.error,
         processed_at = excluded.processed_at`,
			a.MessageID, string(a.Kind), a.Mime, a.Path, a.Bytes, a.DurationMs, a.Transcript,
			frames, b2i(a.ViewOnce), a.Error, s.nowMs())
		return err
	})
}

// GetMedia returns a message's media artifact, or nil if not materialized yet.
func (s *Store) GetMedia(messageID string) (*domain.MediaArtifact, error) {
	var a domain.MediaArtifact
	var kind string
	var mime, path, frames *string
	var size *int64
	var viewOnce int
	err := s.r.QueryRow(
		`SELECT message_id, kind, mime, path, bytes, duration_ms, transcript, frames_json, view_once, error
       FROM media WHERE message_id = ?`, messageID,
	).Scan(&a.MessageID, &kind, &mime, &path, &size, &a.DurationMs, &a.Transcript, &frames, &viewOnce, &a.Error)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	a.Kind = domain.MediaKind(kind)
	a.Mime = deref(mime)
	a.Path = deref(path)
	if size != nil {
		a.Bytes = *size
	}
	a.FramePaths = parseFramePaths(frames)
	a.ViewOnce = viewOnce == 1
	return &a, nil
}

// ----------------------------------------------------------------------------- drafts

// DraftStatus is the state of a send draft.
type DraftStatus string

// Draft states.
const (
	DraftPending   DraftStatus = "pending"
	DraftConsumed  DraftStatus = "consumed"
	DraftExpired   DraftStatus = "expired"
	DraftCancelled DraftStatus = "cancelled"
)

// DraftRecord is a persisted send draft waiting for the human to confirm.
type DraftRecord struct {
	ConfirmToken string
	ChatJID      string
	PayloadJSON  string
	Agent        *string
	TraceID      *string
	CreatedAt    int64
	ExpiresAt    int64
	Status       DraftStatus
}

// draftCols are the drafts columns in scan order.
const draftCols = `confirm_token, chat_jid, payload_json, agent, trace_id, created_at, expires_at, status`

// scanDraft reads draftCols into a DraftRecord.
func scanDraft(sc scanner) (DraftRecord, error) {
	var d DraftRecord
	var status string
	err := sc.Scan(&d.ConfirmToken, &d.ChatJID, &d.PayloadJSON, &d.Agent, &d.TraceID, &d.CreatedAt, &d.ExpiresAt, &status)
	d.Status = DraftStatus(status)
	return d, err
}

// optionalDraft maps "no rows" to nil.
func optionalDraft(d DraftRecord, err error) (*DraftRecord, error) {
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// InsertDraft inserts a new send draft.
func (s *Store) InsertDraft(d DraftRecord) error {
	if d.Status == "" {
		d.Status = DraftPending
	}
	_, err := s.w.Exec(
		`INSERT INTO drafts (`+draftCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ConfirmToken, d.ChatJID, d.PayloadJSON, d.Agent, d.TraceID, d.CreatedAt, d.ExpiresAt, string(d.Status))
	return err
}

// GetDraft returns a draft by token, in any status, or nil.
func (s *Store) GetDraft(confirmToken string) (*DraftRecord, error) {
	return optionalDraft(scanDraft(s.r.QueryRow(`SELECT `+draftCols+` FROM drafts WHERE confirm_token = ?`, confirmToken)))
}

// ConsumeDraft consumes a draft atomically: it is only marked consumed if still pending
// and not expired. Returns the consumed draft, or nil if another consumer won the race
// (or the token does not exist or expired).
func (s *Store) ConsumeDraft(confirmToken string, now int64) (*DraftRecord, error) {
	var out *DraftRecord
	err := s.tx(func(tx *sql.Tx) error {
		var err error
		out, err = consumeDraft(tx, confirmToken, now)
		return err
	})
	return out, err
}

// ConsumeDraftAndInsertSend is ConsumeDraft plus InsertSend in one transaction: the send
// row is only inserted when the draft was consumed, and a failed insert leaves the draft
// pending, so a token is never burned without its send.
func (s *Store) ConsumeDraftAndInsertSend(confirmToken string, now int64, r SendRecord, grants ...AutoReplyGrant) (*DraftRecord, error) {
	var out *DraftRecord
	err := s.tx(func(tx *sql.Tx) error {
		d, err := consumeDraft(tx, confirmToken, now)
		if err != nil || d == nil {
			return err
		}
		if err := insertSend(tx, r); err != nil {
			return err
		}
		for _, g := range grants {
			if err := recordGrant(tx, g, r); err != nil {
				return err
			}
		}
		out = d
		return nil
	})
	return out, err
}

func consumeDraft(tx *sql.Tx, confirmToken string, now int64) (*DraftRecord, error) {
	res, err := tx.Exec(
		`UPDATE drafts SET status = 'consumed'
       WHERE confirm_token = ? AND status = 'pending' AND expires_at > ?`, confirmToken, now)
	if err != nil {
		return nil, err
	}
	if n, err := changes(res); err != nil || n != 1 {
		return nil, err
	}
	return optionalDraft(scanDraft(tx.QueryRow(`SELECT `+draftCols+` FROM drafts WHERE confirm_token = ?`, confirmToken)))
}

// ExpireDrafts marks every overdue pending draft as expired and returns how many.
func (s *Store) ExpireDrafts(now int64) (int, error) {
	res, err := s.w.Exec(`UPDATE drafts SET status = 'expired' WHERE status = 'pending' AND expires_at <= ?`, now)
	if err != nil {
		return 0, err
	}
	return changes(res)
}

// CancelDraft cancels a pending draft and reports whether it did.
func (s *Store) CancelDraft(confirmToken string) (bool, error) {
	res, err := s.w.Exec(`UPDATE drafts SET status = 'cancelled' WHERE confirm_token = ? AND status = 'pending'`, confirmToken)
	if err != nil {
		return false, err
	}
	n, err := changes(res)
	return n == 1, err
}

// ActiveDraftForChat returns the chat's active pending draft, if any (one draft per chat).
// The expiry filter is required: an overdue draft stays 'pending' until ExpireDrafts runs,
// and without it the chat would be blocked forever by a dead token.
func (s *Store) ActiveDraftForChat(chatJID string) (*DraftRecord, error) {
	return optionalDraft(scanDraft(s.r.QueryRow(
		`SELECT `+draftCols+` FROM drafts
        WHERE chat_jid = ? AND status = 'pending' AND expires_at > ?
        ORDER BY created_at DESC LIMIT 1`, chatJID, s.nowMs())))
}

// ListPendingDrafts lists pending, unexpired drafts, oldest first (for the dashboard).
func (s *Store) ListPendingDrafts(now int64) ([]DraftRecord, error) {
	rows, err := s.r.Query(
		`SELECT `+draftCols+` FROM drafts WHERE status = 'pending' AND expires_at > ? ORDER BY created_at`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]DraftRecord, 0)
	for rows.Next() {
		d, err := scanDraft(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// EquivalentJIDs returns the other addresses recorded for the same person, in contacts
// and in the group member lists: the phone JID of a LID, and the LIDs whose phone is jid.
// The send gate uses it so a blocked phone also blocks its LID and the other way around.
func (s *Store) EquivalentJIDs(jid string) ([]string, error) {
	rows, err := s.r.Query(
		`SELECT phone_jid FROM contacts WHERE jid = ? AND phone_jid IS NOT NULL
     UNION SELECT jid FROM contacts WHERE phone_jid = ?
     UNION SELECT phone_jid FROM group_participants WHERE jid = ? AND phone_jid IS NOT NULL
     UNION SELECT jid FROM group_participants WHERE phone_jid = ?`, jid, jid, jid, jid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var j string
		if err := rows.Scan(&j); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// ------------------------------------------------------------------------------ sends

// SendRecord is a send (human delay plan) in progress or finished.
type SendRecord struct {
	SendID         string
	ChatJID        string
	Agent          *string
	TraceID        *string
	StartedAt      int64
	FinishedAt     *int64
	Stage          string
	BubblesTotal   *int
	BubblesSent    *int
	Cancelled      bool
	MessageIDsJSON *string
	// FirstContact marks the first message to someone who never talked to the user: it
	// counts in the daily new-contacts limit.
	FirstContact bool
	// AutoReply marks a send of the autoreply mode (ADR 0013): it counts in that mode's
	// limits, not in the gate's hourly and daily ones.
	AutoReply bool
}

// sendCols are the sends columns in scan order.
const sendCols = `send_id, chat_jid, agent, trace_id, started_at, finished_at, stage,
  bubbles_total, bubbles_sent, cancelled, message_ids_json, first_contact, auto_reply`

// InsertSend records the start of a send.
func (s *Store) InsertSend(r SendRecord) error {
	return insertSend(s.w, r)
}

func insertSend(q querier, r SendRecord) error {
	_, err := q.ExecContext(context.Background(),
		`INSERT INTO sends (`+sendCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.SendID, r.ChatJID, r.Agent, r.TraceID, r.StartedAt, r.FinishedAt, r.Stage,
		r.BubblesTotal, r.BubblesSent, b2i(r.Cancelled), r.MessageIDsJSON, b2i(r.FirstContact), b2i(r.AutoReply))
	return err
}

// UpdateSendOptions are the mutable fields of a send; nil fields are left unchanged.
type UpdateSendOptions struct {
	FinishedAt     *int64
	Stage          *string
	BubblesSent    *int
	Cancelled      *bool
	MessageIDsJSON *string
}

// UpdateSend updates the mutable fields of a send (stage, progress, cancellation).
// Unknown sends are ignored.
func (s *Store) UpdateSend(sendID string, patch UpdateSendOptions) error {
	return s.tx(func(tx *sql.Tx) error {
		cur, err := scanSend(tx.QueryRow(`SELECT `+sendCols+` FROM sends WHERE send_id = ?`, sendID))
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if patch.FinishedAt != nil {
			cur.FinishedAt = patch.FinishedAt
		}
		if patch.Stage != nil {
			cur.Stage = *patch.Stage
		}
		if patch.BubblesSent != nil {
			cur.BubblesSent = patch.BubblesSent
		}
		if patch.Cancelled != nil {
			cur.Cancelled = *patch.Cancelled
		}
		if patch.MessageIDsJSON != nil {
			cur.MessageIDsJSON = patch.MessageIDsJSON
		}
		_, err = tx.Exec(
			`UPDATE sends SET finished_at = ?, stage = ?, bubbles_sent = ?, cancelled = ?, message_ids_json = ?
       WHERE send_id = ?`,
			cur.FinishedAt, cur.Stage, cur.BubblesSent, b2i(cur.Cancelled), cur.MessageIDsJSON, sendID)
		return err
	})
}

// scanSend reads sendCols into a SendRecord.
func scanSend(sc scanner) (SendRecord, error) {
	var r SendRecord
	var cancelled, first, auto int
	err := sc.Scan(&r.SendID, &r.ChatJID, &r.Agent, &r.TraceID, &r.StartedAt, &r.FinishedAt, &r.Stage,
		&r.BubblesTotal, &r.BubblesSent, &cancelled, &r.MessageIDsJSON, &first, &auto)
	r.Cancelled = cancelled == 1
	r.FirstContact = first == 1
	r.AutoReply = auto == 1
	return r, err
}

// GetSend returns a send by id, or nil.
func (s *Store) GetSend(sendID string) (*SendRecord, error) {
	r, err := scanSend(s.r.QueryRow(`SELECT `+sendCols+` FROM sends WHERE send_id = ?`, sendID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// FailOrphanSends closes as 'failed' the sends left without finished_at. That only happens
// when the daemon dies in the middle of a send: the in-memory plan died with it, and the
// dashboard would show the send in progress forever. Called once at boot, before any new
// send exists.
func (s *Store) FailOrphanSends(now int64) (int, error) {
	res, err := s.w.Exec(`UPDATE sends SET stage = 'failed', finished_at = ? WHERE finished_at IS NULL`, now)
	if err != nil {
		return 0, err
	}
	return changes(res)
}

// CountSendsSince counts sends started since since (for the hourly and daily limits).
// Sends of the autoreply mode have limits of their own and are left out.
func (s *Store) CountSendsSince(since int64) (int, error) {
	var n int
	err := s.r.QueryRow(`SELECT COUNT(*) FROM sends WHERE started_at >= ? AND auto_reply = 0`, since).Scan(&n)
	return n, err
}

// CountFirstContactSendsSince counts first-contact sends since since.
func (s *Store) CountFirstContactSendsSince(since int64) (int, error) {
	var n int
	err := s.r.QueryRow(`SELECT COUNT(*) FROM sends WHERE started_at >= ? AND first_contact = 1`, since).Scan(&n)
	return n, err
}

// LastSendToChatAt is the start of the latest send to the chat, or nil if never.
func (s *Store) LastSendToChatAt(chatJID string) (*int64, error) {
	var ts *int64
	err := s.r.QueryRow(`SELECT MAX(started_at) FROM sends WHERE chat_jid = ?`, chatJID).Scan(&ts)
	return ts, err
}

// ------------------------------------------------------------------------------ audit

// InsertAudit inserts an audit event. Append-only: audit rows are never changed or deleted.
func (s *Store) InsertAudit(e domain.AuditEvent) error {
	detail := e.Detail
	if detail == nil {
		detail = map[string]any{}
	}
	detailJSON, err := marshalJSON(detail)
	if err != nil {
		return err
	}
	_, err = s.w.Exec(
		`INSERT INTO audit (ts, trace_id, agent, action, chat_jid, outcome, detail_json)
       VALUES (?, ?, ?, ?, ?, ?, ?)`,
		e.TS, e.TraceID, e.Agent, string(e.Action), e.ChatJID, string(e.Outcome), detailJSON)
	return err
}

// RecentAudit lists the latest audit events, newest first.
func (s *Store) RecentAudit(limit int) ([]domain.AuditEvent, error) {
	return s.queryAudit(`SELECT id, ts, trace_id, agent, action, chat_jid, outcome, detail_json
       FROM audit ORDER BY ts DESC LIMIT ?`, limit)
}

// AuditSince lists audit events since since, newest first (indexed, used by the metrics).
func (s *Store) AuditSince(since int64) ([]domain.AuditEvent, error) {
	return s.queryAudit(`SELECT id, ts, trace_id, agent, action, chat_jid, outcome, detail_json
       FROM audit WHERE ts >= ? ORDER BY ts DESC`, since)
}

// queryAudit runs an audit query and converts the rows.
func (s *Store) queryAudit(q string, arg any) ([]domain.AuditEvent, error) {
	rows, err := s.r.Query(q, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.AuditEvent, 0)
	for rows.Next() {
		var e domain.AuditEvent
		var id int64
		var traceID, agent, detailJSON *string
		var action, outcome string
		if err := rows.Scan(&id, &e.TS, &traceID, &agent, &action, &e.ChatJID, &outcome, &detailJSON); err != nil {
			return nil, err
		}
		e.ID = &id
		e.TraceID = deref(traceID)
		e.Agent = "unknown"
		if agent != nil {
			e.Agent = *agent
		}
		e.Action = domain.AuditAction(action)
		e.Outcome = domain.CallStatus(outcome)
		e.Detail = map[string]any{}
		if detailJSON != nil && *detailJSON != "" {
			var parsed map[string]any
			if json.Unmarshal([]byte(*detailJSON), &parsed) == nil && parsed != nil {
				e.Detail = parsed
			}
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------- metrics

// InsertCall inserts one tool or route call, for the dashboard metrics.
func (s *Store) InsertCall(c domain.CallRecord) error {
	_, err := s.w.Exec(
		`INSERT INTO metrics_calls (ts, trace_id, agent, tool, duration_ms, status, error)
       VALUES (?, ?, ?, ?, ?, ?, ?)`,
		c.TS, c.TraceID, c.Agent, c.Tool, c.DurationMs, string(c.Status), c.Error)
	return err
}

// RecentCalls lists the latest calls, newest first.
func (s *Store) RecentCalls(limit int) ([]domain.CallRecord, error) {
	return s.queryCalls(`SELECT id, ts, trace_id, agent, tool, duration_ms, status, error
       FROM metrics_calls ORDER BY ts DESC LIMIT ?`, limit)
}

// CallsSince lists every call since since, newest first (for the metrics window).
func (s *Store) CallsSince(since int64) ([]domain.CallRecord, error) {
	return s.queryCalls(`SELECT id, ts, trace_id, agent, tool, duration_ms, status, error
       FROM metrics_calls WHERE ts >= ? ORDER BY ts DESC`, since)
}

// queryCalls runs a metrics_calls query and converts the rows.
func (s *Store) queryCalls(q string, arg any) ([]domain.CallRecord, error) {
	rows, err := s.r.Query(q, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.CallRecord, 0)
	for rows.Next() {
		var c domain.CallRecord
		var id int64
		var traceID *string
		var status string
		if err := rows.Scan(&id, &c.TS, &traceID, &c.Agent, &c.Tool, &c.DurationMs, &status, &c.Error); err != nil {
			return nil, err
		}
		c.ID = &id
		c.TraceID = deref(traceID)
		c.Status = domain.CallStatus(status)
		out = append(out, c)
	}
	return out, rows.Err()
}

// -------------------------------------------------------------------------- retention

// DeleteMessagesBefore deletes messages older than before and their media (the search
// index follows by trigger). It returns how many messages left and the files that were on
// disk, for the caller to remove.
func (s *Store) DeleteMessagesBefore(before int64) (int, []domain.MediaFiles, error) {
	var files []domain.MediaFiles
	deleted := 0
	err := s.tx(func(tx *sql.Tx) error {
		var err error
		files, err = scanMediaFiles(tx.Query(
			`SELECT md.message_id, md.path, md.frames_json
           FROM media md JOIN messages m ON m.id = md.message_id
          WHERE m.ts < ?`, before))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM media WHERE message_id IN (SELECT id FROM messages WHERE ts < ?)`, before); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM message_receipts
          WHERE delivered_at < ? OR message_id IN (SELECT id FROM messages WHERE ts < ?)`, before, before); err != nil {
			return err
		}
		res, err := tx.Exec(`DELETE FROM messages WHERE ts < ?`, before)
		if err != nil {
			return err
		}
		if deleted, err = changes(res); err != nil || deleted == 0 {
			return err
		}
		return dropDeletedWords(tx)
	})
	if err != nil {
		return 0, nil, err
	}
	return deleted, files, nil
}

// MediaFilesProcessedBefore lists media with a file on disk processed before before:
// retention candidates, oldest first.
func (s *Store) MediaFilesProcessedBefore(before int64, limit int) ([]domain.MediaFiles, error) {
	return scanMediaFiles(s.r.Query(
		`SELECT message_id, path, frames_json FROM media
        WHERE path IS NOT NULL AND path != '' AND processed_at < ?
        ORDER BY processed_at LIMIT ?`, before, limit))
}

// scanMediaFiles reads and closes rows of message_id, path and frames_json. It takes the
// result of a Query as it comes.
func scanMediaFiles(rows *sql.Rows, err error) ([]domain.MediaFiles, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.MediaFiles, 0)
	for rows.Next() {
		var f domain.MediaFiles
		var path, frames *string
		if err := rows.Scan(&f.MessageID, &path, &frames); err != nil {
			return nil, err
		}
		f.Path, f.FramePaths = deref(path), parseFramePaths(frames)
		out = append(out, f)
	}
	return out, rows.Err()
}

// MarkMediaPruned marks media as pruned: the file left the disk, the transcript stays (and
// stays searchable). messages.media_state goes back to pending, because wa_media can still
// download it while WhatsApp keeps the file.
func (s *Store) MarkMediaPruned(messageID string) error {
	return s.tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(
			`UPDATE media SET path = '', bytes = 0, frames_json = '[]', error = 'PRUNED'
        WHERE message_id = ?`, messageID); err != nil {
			return err
		}
		pruned := "PRUNED"
		_, err := tx.Exec(`UPDATE messages SET media_state = ? WHERE id = ?`, string(mediaStateFor(&pruned)), messageID)
		return err
	})
}

// DeleteCallsBefore deletes call records older than before and returns how many.
func (s *Store) DeleteCallsBefore(before int64) (int, error) {
	res, err := s.w.Exec(`DELETE FROM metrics_calls WHERE ts < ?`, before)
	if err != nil {
		return 0, err
	}
	return changes(res)
}

// DeleteDraftsExpiredBefore deletes drafts that expired before before (the payload holds
// the text) and returns how many.
func (s *Store) DeleteDraftsExpiredBefore(before int64) (int, error) {
	res, err := s.w.Exec(`DELETE FROM drafts WHERE expires_at < ?`, before)
	if err != nil {
		return 0, err
	}
	return changes(res)
}
