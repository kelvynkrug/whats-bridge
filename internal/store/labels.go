package store

import (
	"database/sql"
	"slices"
	"strings"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

// LabelsCollection is the WhatsApp collection the labels come from, in app_state_syncs.
const LabelsCollection = "regular"

// Labels returns the labels of the account by name, and whether they were ever read from
// WhatsApp.
func (s *Store) Labels() (domain.Labels, error) {
	out := domain.Labels{Labels: []domain.Label{}}
	synced, err := s.AppStateSynced(LabelsCollection)
	if err != nil {
		return out, err
	}
	out.Synced = synced
	rows, err := s.r.Query(`SELECT id, name FROM labels WHERE deleted = 0 ORDER BY name COLLATE NOCASE, id`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var l domain.Label
		if err := rows.Scan(&l.ID, &l.Name); err != nil {
			return out, err
		}
		out.Labels = append(out.Labels, l)
	}
	return out, rows.Err()
}

const upsertLabel = `INSERT INTO labels (id, name, deleted, updated_at) VALUES (?, ?, ?, ?)
       ON CONFLICT(id) DO UPDATE SET name = excluded.name, deleted = excluded.deleted, updated_at = excluded.updated_at`

const upsertMark = `INSERT INTO chat_marks (chat_jid, kind, label_id, value, set_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)
       ON CONFLICT(chat_jid, kind, label_id) DO UPDATE SET
         value = excluded.value, set_at = excluded.set_at, updated_at = excluded.updated_at`

// SaveLabel records a label the owner created, renamed or deleted.
func (s *Store) SaveLabel(l domain.Label, deleted bool) error {
	_, err := s.w.Exec(upsertLabel, l.ID, l.Name, b2i(deleted), s.nowMs())
	return err
}

// SaveChatMarks records settings of chats. The last one written wins: WhatsApp delivers the
// changes in the order that counts, and the clocks of the devices differ.
func (s *Store) SaveChatMarks(marks ...domain.ChatMark) error {
	return s.saveMarks(upsertMark, marks)
}

// SaveSentMarks records settings the daemon sent at sentAt (epoch ms). A row written after
// that came from WhatsApp, which knows the order, and stays.
func (s *Store) SaveSentMarks(sentAt int64, marks ...domain.ChatMark) error {
	return s.saveMarks(upsertMark+` WHERE chat_marks.updated_at <= ?`, marks, sentAt)
}

func (s *Store) saveMarks(query string, marks []domain.ChatMark, extra ...any) error {
	now := s.nowMs()
	return s.tx(func(tx *sql.Tx) error {
		for _, m := range marks {
			args := append([]any{m.ChatJID, m.Kind, m.LabelID, m.Value, m.SetAt, now}, extra...)
			if _, err := tx.Exec(query, args...); err != nil {
				return err
			}
		}
		return nil
	})
}

// ChatMarks returns the settings stored under any of the addresses of a chat.
func (s *Store) ChatMarks(jids ...string) ([]domain.ChatMark, error) {
	if len(jids) == 0 {
		return nil, nil
	}
	args := make([]any, len(jids))
	for i, jid := range jids {
		args[i] = jid
	}
	rows, err := s.r.Query(`SELECT chat_jid, kind, label_id, value, set_at FROM chat_marks
        WHERE chat_jid IN (?`+strings.Repeat(", ?", len(jids)-1)+`) ORDER BY set_at, updated_at`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.ChatMark
	for rows.Next() {
		var m domain.ChatMark
		if err := rows.Scan(&m.ChatJID, &m.Kind, &m.LabelID, &m.Value, &m.SetAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// AppStateSnapshot is everything one WhatsApp collection says about labels and chats.
type AppStateSnapshot struct {
	// Name is the collection and Kinds the marks it holds.
	Name  string
	Kinds []domain.MarkKind
	// Labels is only used by the collection of MarkLabel.
	Labels []domain.Label
	Marks  []domain.ChatMark
	// StartedAt is when the read began (epoch ms): a row written since then came from a
	// newer change and stays.
	StartedAt int64
}

// ReplaceAppState makes the database match a snapshot, removing what it does not have.
func (s *Store) ReplaceAppState(snap AppStateSnapshot) error {
	now := s.nowMs()
	return s.tx(func(tx *sql.Tx) error {
		if slices.Contains(snap.Kinds, domain.MarkLabel) {
			if _, err := tx.Exec(`DELETE FROM labels WHERE updated_at < ?`, snap.StartedAt); err != nil {
				return err
			}
			for _, l := range snap.Labels {
				if _, err := tx.Exec(`INSERT OR IGNORE INTO labels (id, name, updated_at) VALUES (?, ?, ?)`, l.ID, l.Name, now); err != nil {
					return err
				}
			}
		}
		for _, kind := range snap.Kinds {
			if _, err := tx.Exec(`DELETE FROM chat_marks WHERE kind = ? AND updated_at < ?`, kind, snap.StartedAt); err != nil {
				return err
			}
		}
		for _, m := range snap.Marks {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO chat_marks (chat_jid, kind, label_id, value, set_at, updated_at)
             VALUES (?, ?, ?, ?, ?, ?)`, m.ChatJID, m.Kind, m.LabelID, m.Value, m.SetAt, now); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`INSERT INTO app_state_syncs (name, synced_at) VALUES (?, ?)
         ON CONFLICT(name) DO UPDATE SET synced_at = excluded.synced_at`, snap.Name, now)
		return err
	})
}

// AppStateSynced reports whether a collection was ever read in full.
func (s *Store) AppStateSynced(name string) (bool, error) {
	var synced bool
	err := s.r.QueryRow(`SELECT EXISTS (SELECT 1 FROM app_state_syncs WHERE name = ?)`, name).Scan(&synced)
	return synced, err
}

// ForgetAppState marks a collection as never read. What was read stays until the next read.
func (s *Store) ForgetAppState(name string) error {
	_, err := s.w.Exec(`DELETE FROM app_state_syncs WHERE name = ?`, name)
	return err
}

// HasChat reports whether the daemon knows a chat under any of its addresses.
func (s *Store) HasChat(jids ...string) (bool, error) {
	for _, jid := range jids {
		var found bool
		if err := s.r.QueryRow(`SELECT EXISTS (SELECT 1 FROM chats WHERE jid = ?)`, jid).Scan(&found); err != nil || found {
			return found, err
		}
	}
	return false, nil
}

// KnowsContact reports whether there is a chat or a contact under any of the addresses. An
// alias alone does not count, because anyone with the API can set one for any number.
func (s *Store) KnowsContact(jids ...string) (bool, error) {
	known, err := s.HasChat(jids...)
	for _, jid := range jids {
		if err != nil || known {
			break
		}
		err = s.r.QueryRow(`SELECT EXISTS (SELECT 1 FROM contacts WHERE jid = ?
           AND COALESCE(push_name, saved_name, phone_jid, last_inbound_at, last_outbound_at) IS NOT NULL)`, jid).Scan(&known)
	}
	return known, err
}

// marksByChat returns every stored setting under both known addresses of its chat, oldest
// first.
func (s *Store) marksByChat() (map[string][]domain.ChatMark, error) {
	rows, err := s.r.Query(`SELECT m.chat_jid, m.kind, m.label_id, m.value, m.set_at, COALESCE(p.phone_jid, l.jid, '')
         FROM chat_marks m
         LEFT JOIN contacts p ON p.jid = m.chat_jid
         LEFT JOIN contacts l ON l.phone_jid = m.chat_jid
        ORDER BY m.set_at, m.updated_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]domain.ChatMark{}
	for rows.Next() {
		var m domain.ChatMark
		var other string
		if err := rows.Scan(&m.ChatJID, &m.Kind, &m.LabelID, &m.Value, &m.SetAt, &other); err != nil {
			return nil, err
		}
		out[m.ChatJID] = append(out[m.ChatJID], m)
		if other != "" && other != m.ChatJID {
			out[other] = append(out[other], m)
		}
	}
	return out, rows.Err()
}

// fillMarks adds to each chat how the owner organized it.
func (s *Store) fillMarks(chats []domain.ChatSummary) error {
	byChat, err := s.marksByChat()
	if err != nil || len(byChat) == 0 {
		return err
	}
	labels, err := s.Labels()
	if err != nil {
		return err
	}
	now := s.nowMs()
	for i := range chats {
		c := &chats[i]
		labeled := map[string]bool{}
		for _, m := range domain.LatestMarks(byChat[c.JID]) {
			switch on := m.Value != 0; m.Kind {
			case domain.MarkArchived:
				c.Archived = on
			case domain.MarkPinned:
				c.Pinned = on
			case domain.MarkMuted:
				c.Muted = m.Value == domain.MutedForever || m.Value > now
				if c.Muted && m.Value > 0 {
					c.MutedUntil = domain.Ptr(m.Value)
				}
			case domain.MarkLabel:
				labeled[m.LabelID] = on
			}
		}
		for _, l := range labels.Labels {
			if labeled[l.ID] {
				c.Labels = append(c.Labels, l.Name)
			}
		}
	}
	return nil
}
