package store

import "github.com/kelvynkrug/whats-bridge/internal/domain"

// The reads behind GET /auto/chats: which chats the autoreply mode is looking after, their
// latest messages and the owner's consultations about them.

// AutoReplyChatCandidates lists the person chats the mode is looking after: those it
// delivered a message to at or after since, those paused by hand, those with a consultation
// of the owner created at or after since and still open, and those where the person wrote
// at or after inboundSince. The caller drops the owner's chat and orders them.
func (s *Store) AutoReplyChatCandidates(since, inboundSince, now int64) ([]string, error) {
	rows, err := s.r.Query(`
      SELECT chat_jid FROM autoreply_messages WHERE ts >= ?1
      UNION
      SELECT chat_jid FROM autoreply_chats WHERE paused = 1 AND (paused_until IS NULL OR paused_until > ?3)
      UNION
      SELECT client_jid FROM autoreply_consults WHERE resolved_at IS NULL AND created_at >= ?1
      UNION
      SELECT chat_jid FROM messages WHERE from_me = 0 AND ts >= ?2
        AND (chat_jid LIKE '%@s.whatsapp.net' OR chat_jid LIKE '%@lid')`, since, inboundSince, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var jid string
		if err := rows.Scan(&jid); err != nil {
			return nil, err
		}
		out = append(out, jid)
	}
	return out, rows.Err()
}

// AutoReplyChatMessage is a stored message and whether the autoreply mode sent it.
type AutoReplyChatMessage struct {
	domain.StoredMessage
	Auto bool
}

// LatestChatMessages lists the latest limit messages of chatJID, newest first, leaving out
// reactions, each with whether the autoreply mode sent it.
func (s *Store) LatestChatMessages(chatJID string, limit int) ([]AutoReplyChatMessage, error) {
	rows, err := s.r.Query(`SELECT `+messageCols+`,
        EXISTS (SELECT 1 FROM autoreply_messages a WHERE a.message_id = m.id)
        FROM messages m WHERE m.chat_jid = ? AND m.type != 'reaction'
        ORDER BY m.ts DESC LIMIT ?`, chatJID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AutoReplyChatMessage{}
	for rows.Next() {
		var auto int
		m, err := scanMessage(rows, &auto)
		if err != nil {
			return nil, err
		}
		out = append(out, AutoReplyChatMessage{StoredMessage: m, Auto: auto == 1})
	}
	return out, rows.Err()
}

// AutoReplyConsult is a consultation of the owner about a client, delivered at AskedAt.
type AutoReplyConsult struct {
	ClientJID string
	AskedAt   int64
	Open      bool
}

// DeliveredConsultsSince lists the consultations of the owner whose first message was
// delivered at or after since, oldest first.
func (s *Store) DeliveredConsultsSince(since int64) ([]AutoReplyConsult, error) {
	rows, err := s.r.Query(`SELECT c.client_jid, MIN(m.ts), c.resolved_at IS NULL FROM autoreply_consults c
       JOIN autoreply_messages m ON m.send_id = c.send_id
       GROUP BY c.send_id HAVING MIN(m.ts) >= ? ORDER BY MIN(m.ts)`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AutoReplyConsult{}
	for rows.Next() {
		var c AutoReplyConsult
		var open int
		if err := rows.Scan(&c.ClientJID, &c.AskedAt, &open); err != nil {
			return nil, err
		}
		c.Open = open == 1
		out = append(out, c)
	}
	return out, rows.Err()
}

// CountAutoReplyChatsSince counts the chats the mode delivered a message to at or after
// since, leaving out the chats in except.
func (s *Store) CountAutoReplyChatsSince(since int64, except []string) (int, error) {
	q := `SELECT COUNT(DISTINCT chat_jid) FROM autoreply_messages WHERE ts >= ?`
	args := []any{since}
	if len(except) > 0 {
		q += ` AND chat_jid NOT IN (` + placeholders(len(except)) + `)`
		for _, c := range except {
			args = append(args, c)
		}
	}
	var n int
	err := s.r.QueryRow(q, args...).Scan(&n)
	return n, err
}
