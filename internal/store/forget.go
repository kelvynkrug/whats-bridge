package store

import (
	"database/sql"
	"errors"
	"os"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/logx"
)

// The statements of ForgetChat take one argument: the JSON array of the person's addresses.
const (
	ofPerson = `IN (SELECT value FROM json_each(?1))`
	// consultSends are the sends that asked the owner about the person.
	consultSends = `(SELECT send_id FROM autoreply_consults WHERE client_jid ` + ofPerson + `)`
	// questions are the messages those sends left in the owner's chat.
	questions = `autoreply_messages WHERE send_id IN ` + consultSends
	// conversation is every message of the chat, and in the owner's chat the questions about
	// the person, the messages that answered them and the ones that quote them, because the
	// quote repeats the question. The quoted id is contextInfo.stanzaID, stanzaId in an
	// imported database, and the path to it depends on the message type. quoted_text cannot
	// tell them: only a text message fills it.
	conversation = `(SELECT id FROM messages WHERE chat_jid ` + ofPerson + `
         UNION SELECT message_id FROM ` + questions + `
         UNION SELECT message_id FROM autoreply_approvals WHERE chat_jid ` + ofPerson + `
         UNION SELECT m.id FROM messages m, json_tree(CASE WHEN json_valid(m.raw_json) THEN m.raw_json END) quote
          WHERE m.chat_jid IN (SELECT chat_jid FROM ` + questions + `)
            AND lower(quote.key) = 'stanzaid' AND quote.value IN (SELECT message_id FROM ` + questions + `))`
)

// ForgetChat deletes the conversation with a person, given by all of their addresses: the
// messages with their media and receipts, the drafts, the names and the open questions to
// the owner. It returns how many messages left and the files that were on disk, for
// RemoveChatFiles. EmptyLog finishes the job.
//
// What holds only addresses and times stays, because something still depends on it: sends,
// follow-ups and approvals (limits, single use), the pause of the chat, the marks and the
// timer mirrored from WhatsApp, and the audit. Groups are left alone.
func (s *Store) ForgetChat(jids []string) (int, []domain.MediaFiles, error) {
	person, err := marshalJSON(jids)
	if err != nil {
		return 0, nil, err
	}
	deleted := 0
	var files []domain.MediaFiles
	err = s.tx(func(tx *sql.Tx) error {
		var err error
		files, err = scanMediaFiles(tx.Query(
			`SELECT message_id, path, frames_json FROM media WHERE path != '' AND message_id IN `+conversation, person))
		if err != nil {
			return err
		}
		for _, table := range []string{"media", "message_receipts"} {
			if _, err := tx.Exec(`DELETE FROM `+table+` WHERE message_id IN `+conversation, person); err != nil {
				return err
			}
		}
		res, err := tx.Exec(`DELETE FROM messages WHERE id IN `+conversation, person)
		if err != nil {
			return err
		}
		if deleted, err = changes(res); err != nil {
			return err
		}
		for _, query := range []string{
			`DELETE FROM drafts WHERE chat_jid ` + ofPerson + `
          OR CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.grant.consultFor') END ` + ofPerson,
			`DELETE FROM autoreply_messages WHERE chat_jid ` + ofPerson + ` OR send_id IN ` + consultSends,
			`DELETE FROM autoreply_consults WHERE client_jid ` + ofPerson,
			`DELETE FROM autoreply_reactions WHERE chat_jid ` + ofPerson,
			`DELETE FROM chats WHERE jid ` + ofPerson,
			`DELETE FROM contacts WHERE jid ` + ofPerson,
		} {
			if _, err := tx.Exec(query, person); err != nil {
				return err
			}
		}
		return dropDeletedWords(tx)
	})
	if err != nil {
		return 0, nil, err
	}
	return deleted, files, nil
}

// EmptyLog moves the write-ahead log into the database and truncates it: until then it holds
// the pages as they were before a delete. It fails while a read still uses the log.
func (s *Store) EmptyLog() error {
	var busy, frames, moved int
	if err := s.w.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &frames, &moved); err != nil {
		return err
	}
	if busy != 0 {
		return errors.New("the write-ahead log is still being read")
	}
	return nil
}

// dropDeletedWords merges the parts of the search index, which until then keep the words of
// the texts already deleted.
func dropDeletedWords(tx *sql.Tx) error {
	for _, index := range []string{"messages_fts", "media_fts"} {
		if _, err := tx.Exec(`INSERT INTO ` + index + `(` + index + `) VALUES ('optimize')`); err != nil {
			return err
		}
	}
	return nil
}

// RemoveChatFiles deletes from disk the files ForgetChat returned and, for each address of
// the person, the folders of the chat's media and of the profile photo. A call repeated
// after a failure finds what was left in those folders.
func RemoveChatFiles(files []domain.MediaFiles, jids []string, mediaDir string) error {
	if mediaDir == "" {
		return nil
	}
	var failed error
	remove := func(err error) {
		if err != nil {
			failed = errors.Join(failed, logx.WithoutPath(err))
		}
	}
	for _, f := range files {
		remove(RemoveMediaFiles(f, mediaDir))
	}
	for _, jid := range jids {
		remove(os.RemoveAll(ChatMediaDir(mediaDir, jid)))
		remove(os.RemoveAll(ProfilePhotoDir(mediaDir, jid)))
	}
	return failed
}
