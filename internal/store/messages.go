package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

// messageCols are the messages columns read into a StoredMessage, in scan order.
const messageCols = `m.id, m.chat_jid, m.sender_jid, m.sender_name, m.from_me, m.ts, m.type,
  m.text, m.caption, m.view_once, m.quoted_text, m.has_media, m.media_state,
  m.edited_at, m.deleted_at`

// scanner is a *sql.Row or *sql.Rows.
type scanner interface {
	Scan(dest ...any) error
}

// scanMessage reads messageCols (plus extra destinations) into a StoredMessage.
func scanMessage(sc scanner, extra ...any) (domain.StoredMessage, error) {
	var m domain.StoredMessage
	var fromMe, viewOnce, hasMedia int
	var typ, state string
	dest := []any{
		&m.ID, &m.ChatJID, &m.SenderJID, &m.SenderName, &fromMe, &m.TS, &typ,
		&m.Text, &m.Caption, &viewOnce, &m.QuotedText, &hasMedia, &state,
		&m.EditedAt, &m.DeletedAt,
	}
	if err := sc.Scan(append(dest, extra...)...); err != nil {
		return m, err
	}
	m.FromMe = fromMe == 1
	m.ViewOnce = viewOnce == 1
	m.HasMedia = hasMedia == 1
	m.Type = domain.MessageType(typ)
	m.MediaState = domain.MediaState(state)
	return m, nil
}

// messageArgs are the insert arguments of a message, in column order.
func messageArgs(m domain.StoredMessage, rawJSON string) []any {
	return []any{
		m.ID, m.ChatJID, m.SenderJID, m.SenderName, b2i(m.FromMe), m.TS, string(m.Type),
		m.Text, m.Caption, b2i(m.ViewOnce), m.QuotedText, b2i(m.HasMedia), string(m.MediaState),
		rawJSON,
	}
}

// UpsertMessage inserts or replaces a message with its raw JSON. Redelivery of the
// original does not undo an edit (the edited text stays), does not bring a deleted
// message back, and does not move media that is already processed back to pending.
func (s *Store) UpsertMessage(m domain.StoredMessage, rawJSON string) error {
	_, err := s.w.Exec(
		`INSERT INTO messages (id, chat_jid, sender_jid, sender_name, from_me, ts, type,
         text, caption, view_once, quoted_text, has_media, media_state, raw_json)
       VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
       ON CONFLICT(id) DO UPDATE SET
         chat_jid = excluded.chat_jid, sender_jid = excluded.sender_jid,
         sender_name = excluded.sender_name, from_me = excluded.from_me, ts = excluded.ts,
         type = excluded.type,
         text = CASE WHEN messages.edited_at IS NULL THEN excluded.text ELSE messages.text END,
         caption = CASE WHEN messages.edited_at IS NULL THEN excluded.caption ELSE messages.caption END,
         view_once = excluded.view_once, quoted_text = excluded.quoted_text,
         has_media = excluded.has_media,
         media_state = CASE WHEN messages.media_state IN ('ready', 'failed', 'expired')
                            THEN messages.media_state ELSE excluded.media_state END,
         raw_json = excluded.raw_json
       WHERE messages.deleted_at IS NULL`,
		messageArgs(m, rawJSON)...,
	)
	return err
}

// InsertMessageIfNew inserts the message only if its id does not exist yet and reports
// whether it inserted. For inputs that may repeat what is stored (the offline queue):
// nothing is overwritten, and callers only touch counters when the message is new.
func (s *Store) InsertMessageIfNew(m domain.StoredMessage, rawJSON string) (bool, error) {
	res, err := s.w.Exec(
		`INSERT INTO messages (id, chat_jid, sender_jid, sender_name, from_me, ts, type,
         text, caption, view_once, quoted_text, has_media, media_state, raw_json)
       VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
       ON CONFLICT(id) DO NOTHING`,
		messageArgs(m, rawJSON)...,
	)
	if err != nil {
		return false, err
	}
	n, err := changes(res)
	return n > 0, err
}

// ToFTSQuery turns free text into an FTS5 query that never has a syntax error: each term
// becomes a quoted phrase (all required) and "term*" becomes a prefix search. Without
// this, a '"', ':', '-' or NEAR typed by the agent would break MATCH. Returns "" when no
// term is left.
func ToFTSQuery(input string) string {
	var terms []string
	for _, raw := range strings.Fields(input) {
		prefix := strings.HasSuffix(raw, "*")
		core := strings.TrimSpace(strings.ReplaceAll(strings.TrimRight(raw, "*"), `"`, ""))
		if core == "" {
			continue
		}
		if prefix {
			terms = append(terms, `"`+core+`"*`)
		} else {
			terms = append(terms, `"`+core+`"`)
		}
	}
	return strings.Join(terms, " ")
}

// SearchMessagesOptions filters SearchMessages.
type SearchMessagesOptions struct {
	Query   string
	ChatJID *string
	Since   *int64
	Limit   int
}

// SearchMessages runs a full text search (FTS5) over message text and audio/video
// transcripts, newest first. The snippet marks the term between « and ». It never returns
// raw phone numbers: the result goes straight to the agent.
func (s *Store) SearchMessages(opts SearchMessagesOptions) ([]domain.SearchHit, error) {
	hits := make([]domain.SearchHit, 0)
	fts := ToFTSQuery(opts.Query)
	if fts == "" {
		return hits, nil
	}
	rows, err := s.r.Query(
		`WITH hits AS (
         SELECT m.id AS message_id, 'text' AS source,
                snippet(messages_fts, 0, '«', '»', '…', 12) AS snippet
           FROM messages_fts JOIN messages m ON m.rowid = messages_fts.rowid
          WHERE messages_fts MATCH ?1
         UNION ALL
         SELECT md.message_id, 'transcript',
                snippet(media_fts, 0, '«', '»', '…', 12)
           FROM media_fts JOIN media md ON md.rowid = media_fts.rowid
          WHERE media_fts MATCH ?1)
       SELECT `+messageCols+`,
              h.source AS hit_source, h.snippet AS hit_snippet,
              COALESCE(c.name, NULLIF(ct.saved_name, ''), ct.push_name) AS chat_name
         FROM hits h
         JOIN messages m ON m.id = h.message_id
         LEFT JOIN chats c ON c.jid = m.chat_jid
         LEFT JOIN contacts ct ON ct.jid = m.chat_jid
        WHERE (?2 IS NULL OR m.chat_jid = ?2) AND (?3 IS NULL OR m.ts >= ?3)
        ORDER BY m.ts DESC
        LIMIT ?4`,
		fts, opts.ChatJID, opts.Since, opts.Limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var source string
		var snippet, chatName *string
		m, err := scanMessage(rows, &source, &snippet, &chatName)
		if err != nil {
			return nil, err
		}
		hit := domain.SearchHit{Message: m, ChatName: chatName, Source: domain.SearchSource(source)}
		if snippet != nil {
			hit.Snippet = *snippet
		}
		hits = append(hits, hit)
	}
	return hits, rows.Err()
}

// ListMessages lists a chat's messages, newest first, optionally only from since on. Each
// message carries SenderPhoneJID: the real phone when the sender is a LID and the number
// is known (contacts.phone_jid), otherwise nil. The account's own messages also carry when
// they were delivered and read, when known.
func (s *Store) ListMessages(chatJID string, limit int, since *int64) ([]domain.StoredMessage, error) {
	base := `SELECT ` + messageCols + `,
             CASE WHEN m.sender_jid LIKE '%@lid' THEN ct.phone_jid END AS sender_phone_jid,
             CASE WHEN m.from_me = 1 THEN r.delivered_at END, CASE WHEN m.from_me = 1 THEN r.read_at END
        FROM messages m
        LEFT JOIN message_receipts r ON r.message_id = m.id
        LEFT JOIN contacts ct ON ct.jid = m.sender_jid`
	var rows *sql.Rows
	var err error
	if since != nil {
		rows, err = s.r.Query(base+` WHERE m.chat_jid = ? AND m.ts >= ? ORDER BY m.ts DESC LIMIT ?`, chatJID, *since, limit)
	} else {
		rows, err = s.r.Query(base+` WHERE m.chat_jid = ? ORDER BY m.ts DESC LIMIT ?`, chatJID, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.StoredMessage, 0)
	for rows.Next() {
		var phone *string
		var delivered, read *int64
		m, err := scanMessage(rows, &phone, &delivered, &read)
		if err != nil {
			return nil, err
		}
		m.SenderPhoneJID, m.DeliveredAt, m.ReadAt = phone, delivered, read
		out = append(out, m)
	}
	return out, rows.Err()
}

// GetMessage returns a message by id, or nil if it does not exist.
func (s *Store) GetMessage(id string) (*domain.StoredMessage, error) {
	m, err := scanMessage(s.r.QueryRow(`SELECT `+messageCols+` FROM messages m WHERE m.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// GetRawJSON returns the raw JSON stored for a message, or "" if there is none.
func (s *Store) GetRawJSON(messageID string) (string, error) {
	var raw *string
	err := s.r.QueryRow(`SELECT raw_json FROM messages WHERE id = ?`, messageID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) || raw == nil {
		return "", nil
	}
	return *raw, err
}

// Message change outcomes.
const (
	// ChangeApplied means the message changed.
	ChangeApplied = "applied"
	// ChangeMissing means the original is not in the database.
	ChangeMissing = "missing"
	// ChangeIgnored means the original exists but the change does not apply (another
	// chat, another author, already deleted).
	ChangeIgnored = "ignored"
)

// MessageChangeResult is what happened to a domain.MessageChange.
type MessageChangeResult struct {
	// Outcome is ChangeApplied, ChangeMissing or ChangeIgnored.
	Outcome string
	// MediaFiles are the files of a deleted message's media, for the caller to remove
	// from disk. Nil when there is nothing to remove.
	MediaFiles *domain.MediaFiles
}

// ApplyMessageChange applies an edit or a delete-for-everyone to the original message.
//
// It only applies in the same chat and from whoever wrote the original (WhatsApp says
// these types may come from anyone, so we check). The exception is deleting in a group:
// an admin may delete other people's messages. A deleted message loses text, caption,
// quote, media and the content of raw_json (only the key stays), as on the phone; the
// media files come back in MediaFiles for the caller to remove from disk.
func (s *Store) ApplyMessageChange(c domain.MessageChange) (MessageChangeResult, error) {
	result := MessageChangeResult{Outcome: ChangeIgnored}
	err := s.tx(func(tx *sql.Tx) error {
		ctx := context.Background()
		var row changeTarget
		var fromMe, hasMedia int
		err := tx.QueryRow(
			`SELECT chat_jid, sender_jid, from_me, has_media, deleted_at FROM messages WHERE id = ?`, c.TargetID,
		).Scan(&row.chatJID, &row.senderJID, &fromMe, &hasMedia, &row.deletedAt)
		if errors.Is(err, sql.ErrNoRows) {
			result.Outcome = ChangeMissing
			return nil
		}
		if err != nil {
			return err
		}
		row.fromMe = fromMe == 1
		if row.chatJID != c.ChatJID || row.deletedAt != nil {
			return nil
		}
		ok, err := canChangeMessage(ctx, tx, row, c)
		if err != nil || !ok {
			return err
		}

		if c.Kind == "edit" {
			if c.Text == nil {
				return nil
			}
			if _, err := tx.Exec(
				`UPDATE messages SET text = ?, caption = CASE WHEN has_media = 1 THEN ? ELSE caption END,
                edited_at = ?
          WHERE id = ?`, c.Text, c.Caption, c.At, c.TargetID); err != nil {
				return err
			}
			result.Outcome = ChangeApplied
			return nil
		}

		var path, frames *string
		err = tx.QueryRow(`SELECT path, frames_json FROM media WHERE message_id = ?`, c.TargetID).Scan(&path, &frames)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM media WHERE message_id = ?`, c.TargetID); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`UPDATE messages SET text = NULL, caption = NULL, quoted_text = NULL, has_media = 0,
              media_state = 'none', deleted_at = ?,
              raw_json = CASE WHEN json_valid(raw_json) AND json_type(raw_json, '$.key') = 'object'
                              THEN json_object('key', json(json_extract(raw_json, '$.key'))) END
        WHERE id = ?`, c.At, c.TargetID); err != nil {
			return err
		}
		result.Outcome = ChangeApplied
		if path != nil && *path != "" {
			result.MediaFiles = &domain.MediaFiles{
				MessageID:  c.TargetID,
				Path:       *path,
				FramePaths: parseFramePaths(frames),
			}
		}
		return nil
	})
	if err != nil {
		return MessageChangeResult{}, err
	}
	return result, nil
}

// changeTarget is the part of the original message ApplyMessageChange checks.
type changeTarget struct {
	chatJID   string
	senderJID *string
	fromMe    bool
	deletedAt *int64
}

// canChangeMessage reports whether whoever made the change may change this message.
func canChangeMessage(ctx context.Context, q querier, row changeTarget, c domain.MessageChange) (bool, error) {
	sameAuthor := false
	if row.fromMe {
		sameAuthor = c.FromMe
	} else if !c.FromMe && c.SenderJID != nil && row.senderJID != nil {
		same, err := samePerson(ctx, q, *row.senderJID, *c.SenderJID)
		if err != nil {
			return false, err
		}
		sameAuthor = same
	}
	if sameAuthor {
		return true, nil
	}
	if c.Kind != "revoke" || !strings.HasSuffix(row.chatJID, "@g.us") {
		return false, nil
	}
	// The user deleting someone else's message in a group where they are admin: it comes
	// from their own devices, and WhatsApp would already refuse if they were not.
	if c.FromMe {
		return true, nil
	}
	if c.SenderJID == nil {
		return false, nil
	}
	phone, err := phoneFor(ctx, q, *c.SenderJID)
	if err != nil {
		return false, err
	}
	var one int
	err = q.QueryRowContext(ctx,
		`SELECT 1 FROM group_participants
        WHERE group_jid = ? AND is_admin = 1 AND (jid = ? OR (phone_jid IS NOT NULL AND phone_jid = ?))`,
		row.chatJID, *c.SenderJID, phone).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// samePerson reports whether two JIDs are the same person: same JID, or a LID and a phone
// linked in contacts.
func samePerson(ctx context.Context, q querier, a, b string) (bool, error) {
	if a == b {
		return true, nil
	}
	pa, err := phoneFor(ctx, q, a)
	if err != nil {
		return false, err
	}
	pb, err := phoneFor(ctx, q, b)
	if err != nil {
		return false, err
	}
	return pa == pb, nil
}

// StoredMessageChange is an edit or delete that an older version stored as an 'unknown'
// message, with its raw JSON for the WhatsApp layer to parse and reapply.
type StoredMessageChange struct {
	ID      string
	RawJSON string
}

// ListStoredMessageChanges lists the edits and deletes that older versions stored as
// 'unknown' messages, oldest first, for the WhatsApp layer to reapply at boot.
func (s *Store) ListStoredMessageChanges() ([]StoredMessageChange, error) {
	rows, err := s.r.Query(
		`SELECT id, raw_json FROM messages
        WHERE type = 'unknown'
          AND CASE WHEN json_valid(raw_json)
                   THEN json_extract(raw_json, '$.message.protocolMessage.type') END
              IN ('REVOKE', 'MESSAGE_EDIT', 0, 14)
        ORDER BY ts`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]StoredMessageChange, 0)
	for rows.Next() {
		var c StoredMessageChange
		if err := rows.Scan(&c.ID, &c.RawJSON); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// DropMessage deletes a messages row (for example an edit stored as 'unknown') and fixes
// the chat: it leaves the list when empty, otherwise its last activity goes back to the
// remaining messages.
func (s *Store) DropMessage(id string) error {
	return s.tx(func(tx *sql.Tx) error {
		var chatJID string
		err := tx.QueryRow(`SELECT chat_jid FROM messages WHERE id = ?`, id).Scan(&chatJID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM messages WHERE id = ?`, id); err != nil {
			return err
		}
		return refreshChatAfterDelete(context.Background(), tx, chatJID)
	})
}

// UpsertChat inserts or updates a chat summary. UnreadCount is a DELTA to add, not an
// absolute value: the caller does not know the current total. Use ClearUnread to reset.
// Name is only overwritten when set, and LastMessageAt only moves forward.
func (s *Store) UpsertChat(c domain.ChatSummary) error {
	_, err := s.w.Exec(
		`INSERT INTO chats (jid, name, is_group, last_message_at, unread_count)
       VALUES (?, ?, ?, ?, ?)
       ON CONFLICT(jid) DO UPDATE SET
         name = COALESCE(excluded.name, chats.name), is_group = excluded.is_group,
         last_message_at = MAX(COALESCE(chats.last_message_at, 0), COALESCE(excluded.last_message_at, 0)),
         unread_count = chats.unread_count + excluded.unread_count`,
		c.JID, c.Name, b2i(c.IsGroup), c.LastMessageAt, c.UnreadCount,
	)
	return err
}

// GetChatName returns a chat's display name (group name or contact push name), or nil.
func (s *Store) GetChatName(jid string) (*string, error) {
	var name *string
	err := s.r.QueryRow(
		`SELECT COALESCE(c.name, NULLIF(ct.saved_name, ''), ct.push_name) AS name
         FROM (SELECT ? AS jid) q
         LEFT JOIN chats c ON c.jid = q.jid
         LEFT JOIN contacts ct ON ct.jid = q.jid`, jid).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return name, err
}

// ListChats lists chats by last message, optionally only those with unread messages.
// Each chat carries PhoneJID: the real phone when the jid is a LID and the number is known
// (contacts.phone_jid), otherwise nil. A one-to-one chat without a name falls back to the
// contact's push name.
func (s *Store) ListChats(limit int, onlyUnread bool) ([]domain.ChatSummary, error) {
	base := `SELECT c.jid, COALESCE(c.name, NULLIF(ct.saved_name, ''), ct.push_name) AS name, c.is_group,
             c.last_message_at, c.unread_count,
             CASE WHEN c.jid LIKE '%@lid' THEN ct.phone_jid END AS phone_jid
        FROM chats c
        LEFT JOIN contacts ct ON ct.jid = c.jid`
	q := base + ` ORDER BY c.last_message_at DESC LIMIT ?`
	if onlyUnread {
		q = base + ` WHERE c.unread_count > 0 ORDER BY c.last_message_at DESC LIMIT ?`
	}
	rows, err := s.r.Query(q, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.ChatSummary, 0)
	for rows.Next() {
		var c domain.ChatSummary
		var isGroup int
		if err := rows.Scan(&c.JID, &c.Name, &isGroup, &c.LastMessageAt, &c.UnreadCount, &c.PhoneJID); err != nil {
			return nil, err
		}
		c.IsGroup = isGroup == 1
		out = append(out, c)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	return out, s.fillMarks(out)
}

// ClearUnread resets a chat's unread counter (when the chat is marked as read).
func (s *Store) ClearUnread(chatJID string) error {
	_, err := s.w.Exec(`UPDATE chats SET unread_count = 0 WHERE jid = ?`, chatJID)
	return err
}

// ReadUpTo is a read made at readAt (ms) on another device: only messages from others after
// that moment stay unread. Reactions and messages of an unknown type, most of them votes,
// pins and notices, do not hold the chat unread, because the phone never reports them as
// read. A read never raises the counter, so a late or replayed read
// does not undo a newer one.
func (s *Store) ReadUpTo(chatJID string, readAt int64) error {
	_, err := s.w.Exec(`UPDATE chats SET unread_count = MIN(unread_count,
           (SELECT count(*) FROM messages WHERE chat_jid = ? AND from_me = 0 AND ts > ?
              AND type NOT IN ('reaction', 'unknown')))
         WHERE jid = ?`, chatJID, readAt, chatJID)
	return err
}

// MarkUnread flags a read chat as unread, as WhatsApp does: one unread, never more than the
// chat already had.
func (s *Store) MarkUnread(chatJID string) error {
	_, err := s.w.Exec(`UPDATE chats SET unread_count = 1 WHERE jid = ? AND unread_count = 0`, chatJID)
	return err
}

// parseFramePaths reads frames_json, tolerating missing or corrupt content.
func parseFramePaths(framesJSON *string) []string {
	out := make([]string, 0)
	if framesJSON == nil || *framesJSON == "" {
		return out
	}
	var parsed []any
	if err := json.Unmarshal([]byte(*framesJSON), &parsed); err != nil {
		return out
	}
	for _, p := range parsed {
		if s, ok := p.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// ListDirectPhoneChats lists the direct chats keyed by a phone JID. WhatsApp addresses
// most direct conversations by LID now, so these are candidates to merge into their LID.
func (s *Store) ListDirectPhoneChats() ([]string, error) {
	rows, err := s.r.Query(`SELECT jid FROM chats WHERE is_group = 0 AND jid LIKE '%@s.whatsapp.net'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var jid string
		if err := rows.Scan(&jid); err != nil {
			return nil, err
		}
		out = append(out, jid)
	}
	return out, rows.Err()
}

// MergeChat moves every message of chat from into chat to and folds the chat row: the
// name of to wins, the latest activity and the unread counts add up. It returns how many
// messages moved. Merging a chat into itself is a no-op.
func (s *Store) MergeChat(from, to string) (int, error) {
	if from == to {
		return 0, nil
	}
	tx, err := s.w.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.Exec(`UPDATE messages SET chat_jid = ? WHERE chat_jid = ?`, to, from)
	if err != nil {
		return 0, err
	}
	moved, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(
		`INSERT INTO chats (jid, name, is_group, last_message_at, unread_count)
         SELECT ?, name, is_group, last_message_at, unread_count FROM chats WHERE jid = ?
       ON CONFLICT(jid) DO UPDATE SET
         name = COALESCE(chats.name, excluded.name),
         last_message_at = MAX(COALESCE(chats.last_message_at, 0), COALESCE(excluded.last_message_at, 0)),
         unread_count = chats.unread_count + excluded.unread_count`, to, from); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`DELETE FROM chats WHERE jid = ?`, from); err != nil {
		return 0, err
	}
	return int(moved), tx.Commit()
}
