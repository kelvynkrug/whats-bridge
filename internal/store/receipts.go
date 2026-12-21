package store

import (
	"database/sql"
	"errors"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

// SaveReceipt records that messages were delivered, or read when read is set, at at (epoch
// ms). The first time of each wins, and a read message counts as delivered. The messages
// may not be stored yet: the receipt can arrive before the send returns.
func (s *Store) SaveReceipt(messageIDs []string, read bool, at int64) error {
	var readAt *int64
	if read {
		readAt = &at
	}
	return s.tx(func(tx *sql.Tx) error {
		for _, id := range messageIDs {
			if _, err := tx.Exec(
				`INSERT INTO message_receipts (message_id, delivered_at, read_at) VALUES (?, ?, ?)
         ON CONFLICT(message_id) DO UPDATE SET
           delivered_at = MIN(delivered_at, excluded.delivered_at),
           read_at = COALESCE(MIN(read_at, excluded.read_at), read_at, excluded.read_at)`,
				id, at, readAt); err != nil {
				return err
			}
		}
		return nil
	})
}

// SetChatTimer records the disappearing messages timer of a chat (0 is off), set at setAt
// (epoch ms). An older setting never replaces a newer one.
func (s *Store) SetChatTimer(chatJID string, seconds uint32, setAt int64) error {
	_, err := s.w.Exec(
		`INSERT INTO chat_timers (chat_jid, seconds, set_at) VALUES (?, ?, ?)
       ON CONFLICT(chat_jid) DO UPDATE SET seconds = excluded.seconds, set_at = excluded.set_at
        WHERE chat_timers.set_at <= excluded.set_at`, chatJID, seconds, setAt)
	return err
}

// ChatTimer returns the disappearing messages timer of a chat, 0 when off or unknown, and
// when it was set (epoch ms). A person has two addresses, and the timer may have been
// learned under either: the newest setting of both counts. other may be empty.
func (s *Store) ChatTimer(chatJID, other string) (seconds uint32, setAt int64, err error) {
	err = s.r.QueryRow(
		`SELECT seconds, set_at FROM chat_timers WHERE chat_jid IN (?, ?) ORDER BY set_at DESC LIMIT 1`,
		chatJID, other).Scan(&seconds, &setAt)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, nil
	}
	return seconds, setAt, err
}

// OldestMessage returns the oldest stored message of a chat, or nil.
func (s *Store) OldestMessage(chatJID string) (*domain.StoredMessage, error) {
	m, err := scanMessage(s.r.QueryRow(
		`SELECT `+messageCols+` FROM messages m WHERE m.chat_jid = ? ORDER BY m.ts ASC LIMIT 1`, chatJID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}
