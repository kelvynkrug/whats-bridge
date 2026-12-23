package store

import (
	"database/sql"
	"errors"
)

// The autoreply mode's records (ADR 0013): which messages it sent, the manual pause of a
// chat and the global pause.

// AutoReplyChat is the manual state of one chat in the autoreply mode.
type AutoReplyChat struct {
	ChatJID string
	Paused  bool
	// PausedUntil ends a manual pause; nil while Paused means until resumed.
	PausedUntil *int64
	// ResumedAt is the last manual resume: a takeover before it no longer counts.
	ResumedAt *int64
	UpdatedAt int64
}

// AutoReplyState is the global pause of the autoreply mode.
type AutoReplyState struct {
	Paused    bool
	Reason    *string
	ChangedAt *int64
}

// InsertAutoReplyMessage records a message the autoreply mode sent.
func (s *Store) InsertAutoReplyMessage(messageID, chatJID, sendID string, ts int64) error {
	_, err := s.w.Exec(
		`INSERT INTO autoreply_messages (message_id, chat_jid, send_id, ts) VALUES (?, ?, ?, ?)
       ON CONFLICT(message_id) DO NOTHING`, messageID, chatJID, sendID, ts)
	return err
}

// AutoReplyGrant is what an autoreply send records in the same transaction as its sends
// row: the owner approval it spends and the consultation it resolves, the client it
// consults the owner about, or that it is a follow-up (ADR 0014).
type AutoReplyGrant struct {
	ApprovalMessageID string `json:"approvalMessageId,omitempty"`
	ConsultSendID     string `json:"consultSendId,omitempty"`
	ConsultFor        string `json:"consultFor,omitempty"`
	FollowUp          bool   `json:"followUp,omitempty"`
}

// ErrApprovalSpent means the approval was already used, or the consultation it answers was
// already resolved, when the send tried to record it.
var ErrApprovalSpent = errors.New("owner approval already used or consultation already resolved")

func recordGrant(tx *sql.Tx, g AutoReplyGrant, r SendRecord) error {
	if g.ApprovalMessageID != "" {
		res, err := tx.Exec(`INSERT INTO autoreply_approvals (message_id, chat_jid, send_id, used_at) VALUES (?, ?, ?, ?)
         ON CONFLICT(message_id) DO NOTHING`, g.ApprovalMessageID, r.ChatJID, r.SendID, r.StartedAt)
		if err != nil {
			return err
		}
		if n, err := changes(res); err != nil || n != 1 {
			return errors.Join(err, ErrApprovalSpent)
		}
	}
	if g.ConsultSendID != "" {
		res, err := tx.Exec(`UPDATE autoreply_consults SET resolved_at = ?, resolved_by = ?
         WHERE send_id = ? AND resolved_at IS NULL`, r.StartedAt, r.SendID, g.ConsultSendID)
		if err != nil {
			return err
		}
		if n, err := changes(res); err != nil || n != 1 {
			return errors.Join(err, ErrApprovalSpent)
		}
	}
	if g.ConsultFor != "" {
		if _, err := tx.Exec(`INSERT INTO autoreply_consults (send_id, client_jid, created_at) VALUES (?, ?, ?)`,
			r.SendID, g.ConsultFor, r.StartedAt); err != nil {
			return err
		}
	}
	if g.FollowUp {
		if _, err := tx.Exec(`INSERT INTO autoreply_followups (send_id, chat_jid, created_at) VALUES (?, ?, ?)`,
			r.SendID, r.ChatJID, r.StartedAt); err != nil {
			return err
		}
	}
	return nil
}

// followUpCounts leaves out a follow-up that delivered nothing: held back before its first
// message, or failed on it. One that delivered a bubble counts, whatever its end.
const followUpCounts = `NOT EXISTS (SELECT 1 FROM sends s WHERE s.send_id = f.send_id
    AND s.stage IN ('cancelled', 'failed') AND COALESCE(s.bubbles_sent, 0) = 0)`

// CountFollowUpsSince counts the follow-ups started at or after sinceMs, in chatJID only
// when it is not empty, and returns the oldest of them.
func (s *Store) CountFollowUpsSince(chatJID string, sinceMs int64) (int, *int64, error) {
	var n int
	var oldest *int64
	err := s.r.QueryRow(`SELECT COUNT(*), MIN(f.created_at) FROM autoreply_followups f
       WHERE f.created_at >= ? AND (? = '' OR f.chat_jid = ?) AND `+followUpCounts,
		sinceMs, chatJID, chatJID).Scan(&n, &oldest)
	return n, oldest, err
}

// LastOutboundMessageAt is the newest message from the account in chatJID, from the mode
// or not, nil if none. A reaction is not a message here: a thumbs up from the phone is no
// answer of the account.
func (s *Store) LastOutboundMessageAt(chatJID string) (*int64, error) {
	var ts *int64
	err := s.r.QueryRow(`SELECT MAX(ts) FROM messages WHERE chat_jid = ? AND from_me = 1 AND type != 'reaction'`, chatJID).Scan(&ts)
	return ts, err
}

// ReserveAutoReaction records that the mode reacts to the message, and reports false when it
// already did.
func (s *Store) ReserveAutoReaction(messageID, chatJID string, messageTS, now int64) (bool, error) {
	res, err := s.w.Exec(`INSERT INTO autoreply_reactions (message_id, chat_jid, message_ts, created_at) VALUES (?, ?, ?, ?)
       ON CONFLICT(message_id) DO NOTHING`, messageID, chatJID, messageTS, now)
	if err != nil {
		return false, err
	}
	n, err := changes(res)
	return n == 1, err
}

// ReleaseAutoReaction undoes ReserveAutoReaction for a reaction that did not go.
func (s *Store) ReleaseAutoReaction(messageID string) error {
	_, err := s.w.Exec(`DELETE FROM autoreply_reactions WHERE message_id = ?`, messageID)
	return err
}

// LastAutoReactedMessageAt is the time of the newest message of chatJID the mode reacted to,
// nil if none.
func (s *Store) LastAutoReactedMessageAt(chatJID string) (*int64, error) {
	var ts *int64
	err := s.r.QueryRow(`SELECT MAX(message_ts) FROM autoreply_reactions WHERE chat_jid = ?`, chatJID).Scan(&ts)
	return ts, err
}

// OwnerApprovalUsed reports whether the owner's approval message already released a reply.
func (s *Store) OwnerApprovalUsed(messageID string) (bool, error) {
	var n int
	err := s.r.QueryRow(`SELECT COUNT(*) FROM autoreply_approvals WHERE message_id = ?`, messageID).Scan(&n)
	return n > 0, err
}

// CountOwnerApprovalsSince counts the approvals used at or after sinceMs.
func (s *Store) CountOwnerApprovalsSince(sinceMs int64) (int, error) {
	var n int
	err := s.r.QueryRow(`SELECT COUNT(*) FROM autoreply_approvals WHERE used_at >= ?`, sinceMs).Scan(&n)
	return n, err
}

// OpenConsult is the newest unresolved consultation of the owner about clientJID that was
// delivered at or after sinceMs and before beforeMs. It returns the consultation's send id,
// empty when there is none.
func (s *Store) OpenConsult(clientJID string, sinceMs, beforeMs int64) (string, error) {
	var sendID string
	err := s.r.QueryRow(`SELECT c.send_id FROM autoreply_consults c
       JOIN autoreply_messages m ON m.send_id = c.send_id
       WHERE c.client_jid = ? AND c.resolved_at IS NULL
       GROUP BY c.send_id HAVING MIN(m.ts) >= ? AND MIN(m.ts) < ?
       ORDER BY MIN(m.ts) DESC LIMIT 1`, clientJID, sinceMs, beforeMs).Scan(&sendID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return sendID, err
}

// LastInboundMessageAt is the newest message from the other person in chatJID, nil if none.
// A reaction is not a message here: it neither answers nor holds back a follow-up.
func (s *Store) LastInboundMessageAt(chatJID string) (*int64, error) {
	var ts *int64
	err := s.r.QueryRow(`SELECT MAX(ts) FROM messages WHERE chat_jid = ? AND from_me = 0 AND type != 'reaction'`, chatJID).Scan(&ts)
	return ts, err
}

// IsAutoReplyMessage reports whether the autoreply mode sent the message.
func (s *Store) IsAutoReplyMessage(messageID string) (bool, error) {
	var n int
	err := s.r.QueryRow(`SELECT COUNT(*) FROM autoreply_messages WHERE message_id = ?`, messageID).Scan(&n)
	return n > 0, err
}

// LastHumanMessageAt is the newest message from the account in the chat, at or after
// since, that the autoreply mode did not send, leaving out excludeID. Nil when none. A
// reaction is not a message here: a thumbs up from the phone takes no chat over.
func (s *Store) LastHumanMessageAt(chatJID string, since int64, excludeID string) (*int64, error) {
	var ts *int64
	err := s.r.QueryRow(
		`SELECT MAX(m.ts) FROM messages m
        WHERE m.chat_jid = ? AND m.from_me = 1 AND m.type != 'reaction' AND m.ts >= ? AND m.id != ?
          AND NOT EXISTS (SELECT 1 FROM autoreply_messages a WHERE a.message_id = m.id)`,
		chatJID, since, excludeID).Scan(&ts)
	return ts, err
}

// CountAutoReplySendsSince counts the autoreply mode's sends started since since.
func (s *Store) CountAutoReplySendsSince(since int64) (int, error) {
	var n int
	err := s.r.QueryRow(`SELECT COUNT(*) FROM sends WHERE auto_reply = 1 AND started_at >= ?`, since).Scan(&n)
	return n, err
}

// CountAutoReplyFailedSince counts the autoreply mode's sends started since since that
// ended failed.
func (s *Store) CountAutoReplyFailedSince(since int64) (int, error) {
	var n int
	err := s.r.QueryRow(
		`SELECT COUNT(*) FROM sends WHERE auto_reply = 1 AND started_at >= ? AND stage = 'failed'`, since).Scan(&n)
	return n, err
}

// OldestAutoReplySendSince is the start of the oldest autoreply send since since, or nil.
func (s *Store) OldestAutoReplySendSince(since int64) (*int64, error) {
	var ts *int64
	err := s.r.QueryRow(`SELECT MIN(started_at) FROM sends WHERE auto_reply = 1 AND started_at >= ?`, since).Scan(&ts)
	return ts, err
}

// LastAutoReplySendToChatAt is the start of the latest autoreply send to the chat, or nil.
func (s *Store) LastAutoReplySendToChatAt(chatJID string) (*int64, error) {
	var ts *int64
	err := s.r.QueryRow(`SELECT MAX(started_at) FROM sends WHERE auto_reply = 1 AND chat_jid = ?`, chatJID).Scan(&ts)
	return ts, err
}

// CountAutoReplySendsToChatsSince counts the autoreply sends to any of chats started at or
// after sinceMs, and returns the oldest of them.
func (s *Store) CountAutoReplySendsToChatsSince(chats []string, sinceMs int64) (int, *int64, error) {
	if len(chats) == 0 {
		return 0, nil, nil
	}
	args := []any{sinceMs}
	for _, c := range chats {
		args = append(args, c)
	}
	var n int
	var oldest *int64
	err := s.r.QueryRow(`SELECT COUNT(*), MIN(started_at) FROM sends WHERE auto_reply = 1 AND started_at >= ?
		AND chat_jid IN (`+placeholders(len(chats))+`)`, args...).Scan(&n, &oldest)
	return n, oldest, err
}

// PendingAutoReplySendsToChat counts the autoreply sends to chatJID that did not reach a
// final stage yet: queued, waiting for their turn or sending.
func (s *Store) PendingAutoReplySendsToChat(chatJID string) (int, error) {
	var n int
	err := s.r.QueryRow(`SELECT COUNT(*) FROM sends WHERE auto_reply = 1 AND chat_jid = ?
		AND stage NOT IN ('done', 'failed', 'cancelled')`, chatJID).Scan(&n)
	return n, err
}

// LastAutoReplyMessageAt is when the mode last delivered a message in chatJID, nil if never.
func (s *Store) LastAutoReplyMessageAt(chatJID string) (*int64, error) {
	var ts *int64
	err := s.r.QueryRow(`SELECT MAX(ts) FROM autoreply_messages WHERE chat_jid = ?`, chatJID).Scan(&ts)
	return ts, err
}

const autoReplyChatCols = `chat_jid, paused, paused_until, resumed_at, updated_at`

func scanAutoReplyChat(sc scanner) (AutoReplyChat, error) {
	var c AutoReplyChat
	var paused int
	err := sc.Scan(&c.ChatJID, &paused, &c.PausedUntil, &c.ResumedAt, &c.UpdatedAt)
	c.Paused = paused == 1
	return c, err
}

// GetAutoReplyChat returns the manual state of a chat, or nil when it never had one.
func (s *Store) GetAutoReplyChat(chatJID string) (*AutoReplyChat, error) {
	c, err := scanAutoReplyChat(s.r.QueryRow(`SELECT `+autoReplyChatCols+` FROM autoreply_chats WHERE chat_jid = ?`, chatJID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// PauseAutoReplyChat pauses the chat by hand until pausedUntil (nil: until resumed).
func (s *Store) PauseAutoReplyChat(chatJID string, pausedUntil *int64, now int64) error {
	_, err := s.w.Exec(
		`INSERT INTO autoreply_chats (chat_jid, paused, paused_until, updated_at) VALUES (?, 1, ?, ?)
       ON CONFLICT(chat_jid) DO UPDATE SET paused = 1, paused_until = excluded.paused_until,
         updated_at = excluded.updated_at`, chatJID, pausedUntil, now)
	return err
}

// ResumeAutoReplyChat ends the manual pause of a chat and any takeover before now.
func (s *Store) ResumeAutoReplyChat(chatJID string, now int64) error {
	_, err := s.w.Exec(
		`INSERT INTO autoreply_chats (chat_jid, paused, resumed_at, updated_at) VALUES (?, 0, ?, ?)
       ON CONFLICT(chat_jid) DO UPDATE SET paused = 0, paused_until = NULL,
         resumed_at = excluded.resumed_at, updated_at = excluded.updated_at`, chatJID, now, now)
	return err
}

// ListPausedAutoReplyChats lists the chats paused by hand whose pause has not ended.
func (s *Store) ListPausedAutoReplyChats(now int64) ([]AutoReplyChat, error) {
	rows, err := s.r.Query(
		`SELECT `+autoReplyChatCols+` FROM autoreply_chats
        WHERE paused = 1 AND (paused_until IS NULL OR paused_until > ?) ORDER BY updated_at`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AutoReplyChat{}
	for rows.Next() {
		c, err := scanAutoReplyChat(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// GetAutoReplyState returns the global pause; never set means not paused.
func (s *Store) GetAutoReplyState() (AutoReplyState, error) {
	var st AutoReplyState
	var paused int
	var changed int64
	err := s.r.QueryRow(`SELECT paused, reason, changed_at FROM autoreply_state WHERE id = 1`).Scan(&paused, &st.Reason, &changed)
	if errors.Is(err, sql.ErrNoRows) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	st.Paused = paused == 1
	st.ChangedAt = &changed
	return st, nil
}

// SetAutoReplyState sets the global pause.
func (s *Store) SetAutoReplyState(paused bool, reason *string, now int64) error {
	_, err := s.w.Exec(
		`INSERT INTO autoreply_state (id, paused, reason, changed_at) VALUES (1, ?, ?, ?)
       ON CONFLICT(id) DO UPDATE SET paused = excluded.paused, reason = excluded.reason,
         changed_at = excluded.changed_at`, b2i(paused), reason, now)
	return err
}
