package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// Frozen literals used by published migrations. They are copies, not imports: a published
// migration must keep doing exactly what it did, whatever happens to the live filters.

// deviceSyncProtocolTypes are the protocolMessage types of sync between the account's own
// devices (proto Message.ProtocolMessage.Type), by name and number. Migration 3.
var deviceSyncProtocolTypes = []struct {
	name string
	id   int
}{
	{"EPHEMERAL_SYNC_RESPONSE", 4},
	{"HISTORY_SYNC_NOTIFICATION", 5},
	{"APP_STATE_SYNC_KEY_SHARE", 6},
	{"APP_STATE_SYNC_KEY_REQUEST", 7},
	{"MSG_FANOUT_BACKFILL_REQUEST", 8},
	{"INITIAL_SECURITY_NOTIFICATION_SETTING_SYNC", 9},
	{"APP_STATE_FATAL_EXCEPTION_NOTIFICATION", 10},
	{"PEER_DATA_OPERATION_REQUEST_MESSAGE", 16},
	{"PEER_DATA_OPERATION_REQUEST_RESPONSE_MESSAGE", 17},
	{"LID_MIGRATION_MAPPING_SYNC", 22},
}

// mediaCopyAssociationTypes are the messageAssociation types whose child is only another
// copy of a media item (proto MessageAssociation.AssociationType). Migration 5.
var mediaCopyAssociationTypes = []struct {
	name string
	id   int
}{
	{"HD_VIDEO_DUAL_UPLOAD", 5},
	{"HD_IMAGE_DUAL_UPLOAD", 10},
	{"MOTION_PHOTO", 12},
	{"HEVC_VIDEO_DUAL_UPLOAD", 19},
}

// migrationSteps are the schema steps in order; step i takes the database to version i+1.
// A new schema is a new step at the end. Never edit a published step.
var migrationSteps = []func(tx *sql.Tx) error{
	migrateBaseSchema,
	migrateSearchIndex,
	migrateDropDeviceSyncMessages,
	migrateSendFirstContact,
	migrateDropRedundantMessages,
	migrateMessageChanges,
	migrateContactSavedName,
	migrateAutoReply,
	migrateOwnerApprovals,
	migrateFollowUps,
	migrateReceiptsAndTimers,
	migrateLabelsAndMarks,
	migrateSilentUnread,
	migrateAutoReactions,
}

// SchemaLatest is the schema version Migrate brings the database to.
const SchemaLatest = 14

// Migrate evolves the schema by version (PRAGMA user_version). Each step runs once, in
// order, inside a transaction that also records the new version. Databases created before
// versioning are at version 0: step 1 is idempotent and only confirms what exists.
func (s *Store) Migrate() error {
	current, err := s.SchemaVersion()
	if err != nil {
		return err
	}
	for target := current + 1; target <= len(migrationSteps); target++ {
		step := migrationSteps[target-1]
		err := s.tx(func(tx *sql.Tx) error {
			if err := step(tx); err != nil {
				return err
			}
			_, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", target))
			return err
		})
		if err != nil {
			return fmt.Errorf("migration %d: %w", target, err)
		}
	}
	return nil
}

// SchemaVersion is the schema version recorded in the database (PRAGMA user_version).
func (s *Store) SchemaVersion() (int, error) {
	var v int
	err := s.w.QueryRow("PRAGMA user_version").Scan(&v)
	return v, err
}

// migrateBaseSchema is step 1: the original tables, indexes and contacts.phone_jid.
func migrateBaseSchema(tx *sql.Tx) error {
	_, err := tx.Exec(`
      CREATE TABLE IF NOT EXISTS chats (
        jid TEXT PRIMARY KEY, name TEXT, is_group INTEGER NOT NULL DEFAULT 0,
        last_message_at INTEGER, unread_count INTEGER NOT NULL DEFAULT 0);

      CREATE TABLE IF NOT EXISTS messages (
        id TEXT PRIMARY KEY, chat_jid TEXT NOT NULL, sender_jid TEXT, sender_name TEXT,
        from_me INTEGER NOT NULL, ts INTEGER NOT NULL, type TEXT NOT NULL,
        text TEXT, caption TEXT, view_once INTEGER NOT NULL DEFAULT 0, quoted_text TEXT,
        has_media INTEGER NOT NULL DEFAULT 0, media_state TEXT NOT NULL DEFAULT 'none',
        raw_json TEXT);
      CREATE INDEX IF NOT EXISTS idx_messages_chat_ts ON messages(chat_jid, ts DESC);

      CREATE TABLE IF NOT EXISTS media (
        message_id TEXT PRIMARY KEY, kind TEXT NOT NULL, mime TEXT, path TEXT,
        bytes INTEGER, duration_ms INTEGER, transcript TEXT, frames_json TEXT,
        view_once INTEGER NOT NULL DEFAULT 0, error TEXT, processed_at INTEGER);

      CREATE TABLE IF NOT EXISTS group_participants (
        group_jid TEXT NOT NULL, jid TEXT NOT NULL, phone_jid TEXT, name TEXT,
        is_admin INTEGER NOT NULL DEFAULT 0, updated_at INTEGER NOT NULL,
        PRIMARY KEY (group_jid, jid));

      CREATE TABLE IF NOT EXISTS contacts (
        jid TEXT PRIMARY KEY, push_name TEXT, alias TEXT, phone_jid TEXT,
        last_inbound_at INTEGER, last_outbound_at INTEGER);
      CREATE INDEX IF NOT EXISTS idx_contacts_alias ON contacts(alias);

      CREATE TABLE IF NOT EXISTS drafts (
        confirm_token TEXT PRIMARY KEY, chat_jid TEXT NOT NULL, payload_json TEXT NOT NULL,
        agent TEXT, trace_id TEXT, created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL,
        status TEXT NOT NULL DEFAULT 'pending');

      CREATE TABLE IF NOT EXISTS sends (
        send_id TEXT PRIMARY KEY, chat_jid TEXT NOT NULL, agent TEXT, trace_id TEXT,
        started_at INTEGER NOT NULL, finished_at INTEGER, stage TEXT NOT NULL,
        bubbles_total INTEGER, bubbles_sent INTEGER, cancelled INTEGER NOT NULL DEFAULT 0,
        message_ids_json TEXT);

      CREATE TABLE IF NOT EXISTS audit (
        id INTEGER PRIMARY KEY AUTOINCREMENT, ts INTEGER NOT NULL, trace_id TEXT,
        agent TEXT, action TEXT NOT NULL, chat_jid TEXT, outcome TEXT NOT NULL,
        detail_json TEXT);
      CREATE INDEX IF NOT EXISTS idx_audit_ts ON audit(ts DESC);

      CREATE TABLE IF NOT EXISTS metrics_calls (
        id INTEGER PRIMARY KEY AUTOINCREMENT, ts INTEGER NOT NULL, trace_id TEXT,
        agent TEXT NOT NULL, tool TEXT NOT NULL, duration_ms INTEGER NOT NULL,
        status TEXT NOT NULL, error TEXT);
      CREATE INDEX IF NOT EXISTS idx_metrics_ts ON metrics_calls(ts DESC);
    `)
	if err != nil {
		return err
	}
	return addColumnIfMissing(tx, "contacts", "phone_jid", "TEXT")
}

// migrateSearchIndex is step 2: the FTS5 index over messages.text and media.transcript.
//
// Both FTS tables are external content (index only, no copy of the text) kept in sync by
// triggers, so no write path has to remember them. remove_diacritics makes "reuniao" find
// "Reunião". They depend on the implicit rowid of messages and media: a manual VACUUM may
// renumber it, and then a 'rebuild' is needed. The code never runs VACUUM.
func migrateSearchIndex(tx *sql.Tx) error {
	_, err := tx.Exec(`
      CREATE INDEX IF NOT EXISTS idx_messages_ts ON messages(ts);

      CREATE VIRTUAL TABLE IF NOT EXISTS messages_fts USING fts5(
        text, content='messages', content_rowid='rowid',
        tokenize='unicode61 remove_diacritics 2');
      CREATE TRIGGER IF NOT EXISTS messages_fts_ai AFTER INSERT ON messages BEGIN
        INSERT INTO messages_fts(rowid, text) VALUES (new.rowid, new.text);
      END;
      CREATE TRIGGER IF NOT EXISTS messages_fts_ad AFTER DELETE ON messages BEGIN
        INSERT INTO messages_fts(messages_fts, rowid, text) VALUES ('delete', old.rowid, old.text);
      END;
      CREATE TRIGGER IF NOT EXISTS messages_fts_au AFTER UPDATE OF text ON messages BEGIN
        INSERT INTO messages_fts(messages_fts, rowid, text) VALUES ('delete', old.rowid, old.text);
        INSERT INTO messages_fts(rowid, text) VALUES (new.rowid, new.text);
      END;

      CREATE VIRTUAL TABLE IF NOT EXISTS media_fts USING fts5(
        transcript, content='media', content_rowid='rowid',
        tokenize='unicode61 remove_diacritics 2');
      CREATE TRIGGER IF NOT EXISTS media_fts_ai AFTER INSERT ON media BEGIN
        INSERT INTO media_fts(rowid, transcript) VALUES (new.rowid, new.transcript);
      END;
      CREATE TRIGGER IF NOT EXISTS media_fts_ad AFTER DELETE ON media BEGIN
        INSERT INTO media_fts(media_fts, rowid, transcript) VALUES ('delete', old.rowid, old.transcript);
      END;
      CREATE TRIGGER IF NOT EXISTS media_fts_au AFTER UPDATE OF transcript ON media BEGIN
        INSERT INTO media_fts(media_fts, rowid, transcript) VALUES ('delete', old.rowid, old.transcript);
        INSERT INTO media_fts(rowid, transcript) VALUES (new.rowid, new.transcript);
      END;

      INSERT INTO messages_fts(messages_fts) VALUES ('rebuild');
      INSERT INTO media_fts(media_fts) VALUES ('rebuild');
    `)
	return err
}

// migrateDropDeviceSyncMessages is step 3: deletes the device sync protocolMessages that
// older versions stored as 'unknown' in the user's chat with themselves. raw_json may hold
// the type by name or by number. Invalid raw_json is left alone.
//
// That chat only showed up in the list because of them: if it ends up empty it leaves
// chats; otherwise its last activity goes back to the remaining messages.
func migrateDropDeviceSyncMessages(tx *sql.Tx) error {
	args := make([]any, 0, 2*len(deviceSyncProtocolTypes))
	for _, t := range deviceSyncProtocolTypes {
		args = append(args, t.name)
	}
	for _, t := range deviceSyncProtocolTypes {
		args = append(args, t.id)
	}
	match := `type = 'unknown'
      AND CASE WHEN json_valid(raw_json)
               THEN json_extract(raw_json, '$.message.protocolMessage.type') END
          IN (` + placeholders(len(args)) + `)`

	rows, err := tx.Query(`SELECT DISTINCT chat_jid AS jid FROM messages WHERE `+match, args...)
	if err != nil {
		return err
	}
	var chats []string
	for rows.Next() {
		var jid string
		if err := rows.Scan(&jid); err != nil {
			rows.Close()
			return err
		}
		chats = append(chats, jid)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM messages WHERE `+match, args...); err != nil {
		return err
	}
	for _, jid := range chats {
		if err := refreshChatAfterDelete(context.Background(), tx, jid); err != nil {
			return err
		}
	}
	return nil
}

// migrateSendFirstContact is step 4: sends.first_contact, counted by the daily limit of
// new conversations.
func migrateSendFirstContact(tx *sql.Tx) error {
	return addColumnIfMissing(tx, "sends", "first_contact", "INTEGER NOT NULL DEFAULT 0")
}

// migrateDropRedundantMessages is step 5: deletes album headers (albumMessage) and media
// copies (associatedChildMessage of HD version or motion photo) that older versions stored
// as 'unknown'. The real photo or video of each is already a message of its own. Invalid
// raw_json is left alone.
func migrateDropRedundantMessages(tx *sql.Tx) error {
	args := make([]any, 0, 2*len(mediaCopyAssociationTypes))
	for _, t := range mediaCopyAssociationTypes {
		args = append(args, t.name)
	}
	for _, t := range mediaCopyAssociationTypes {
		args = append(args, t.id)
	}
	_, err := tx.Exec(`DELETE FROM messages
          WHERE type = 'unknown'
            AND CASE WHEN json_valid(raw_json) THEN
                  json_type(raw_json, '$.message.albumMessage') IS NOT NULL
                  OR (json_type(raw_json, '$.message.associatedChildMessage') IS NOT NULL
                      AND json_extract(raw_json, '$.message.messageContextInfo.messageAssociation.associationType')
                          IN (`+placeholders(len(args))+`))
                ELSE 0 END`, args...)
	return err
}

// migrateMessageChanges is step 6: messages.edited_at and messages.deleted_at
// (idempotent), for edits and delete-for-everyone. Changes that older versions stored as
// 'unknown' are reapplied at daemon boot by the WhatsApp layer.
func migrateMessageChanges(tx *sql.Tx) error {
	if err := addColumnIfMissing(tx, "messages", "edited_at", "INTEGER"); err != nil {
		return err
	}
	return addColumnIfMissing(tx, "messages", "deleted_at", "INTEGER")
}

// migrateContactSavedName is step 7: contacts.saved_name (idempotent), the name the account
// owner saved in the address book. The WhatsApp layer fills it from the session store on
// connect.
func migrateContactSavedName(tx *sql.Tx) error {
	return addColumnIfMissing(tx, "contacts", "saved_name", "TEXT")
}

// migrateAutoReply is step 8: sends.auto_reply (idempotent) and the tables of the
// autoreply mode (ADR 0013). autoreply_messages lists the messages that left through it,
// so a message from the account that is not there is a human taking over the chat.
// autoreply_chats holds the manual pause of a chat and when it was last resumed;
// autoreply_state is the single row of the global pause.
func migrateAutoReply(tx *sql.Tx) error {
	if err := addColumnIfMissing(tx, "sends", "auto_reply", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	_, err := tx.Exec(`
      CREATE INDEX IF NOT EXISTS idx_sends_auto_started ON sends(auto_reply, started_at);

      CREATE TABLE IF NOT EXISTS autoreply_messages (
        message_id TEXT PRIMARY KEY, chat_jid TEXT NOT NULL, send_id TEXT NOT NULL,
        ts INTEGER NOT NULL);
      CREATE INDEX IF NOT EXISTS idx_autoreply_messages_chat ON autoreply_messages(chat_jid);

      CREATE TABLE IF NOT EXISTS autoreply_chats (
        chat_jid TEXT PRIMARY KEY, paused INTEGER NOT NULL DEFAULT 0, paused_until INTEGER,
        resumed_at INTEGER, updated_at INTEGER NOT NULL);

      CREATE TABLE IF NOT EXISTS autoreply_state (
        id INTEGER PRIMARY KEY CHECK (id = 1), paused INTEGER NOT NULL, reason TEXT,
        changed_at INTEGER NOT NULL);
    `)
	return err
}

// migrateOwnerApprovals is step 9: the consultations of the owner about a client and the
// owner's /admin messages already spent on a reply, both written in the transaction of the
// send that made them.
func migrateOwnerApprovals(tx *sql.Tx) error {
	_, err := tx.Exec(`
      CREATE TABLE IF NOT EXISTS autoreply_consults (
        send_id TEXT PRIMARY KEY, client_jid TEXT NOT NULL, created_at INTEGER NOT NULL,
        resolved_at INTEGER, resolved_by TEXT);
      CREATE INDEX IF NOT EXISTS idx_autoreply_consults_client ON autoreply_consults(client_jid);

      CREATE TABLE IF NOT EXISTS autoreply_approvals (
        message_id TEXT PRIMARY KEY, chat_jid TEXT NOT NULL, send_id TEXT NOT NULL,
        used_at INTEGER NOT NULL);
      CREATE INDEX IF NOT EXISTS idx_autoreply_approvals_used ON autoreply_approvals(used_at);
    `)
	return err
}

// migrateFollowUps is step 10: the follow-ups of the autoreply mode (ADR 0014), one row per
// send, written in the transaction of the send, so their limits survive restarts, and the
// indexes by time that GET /auto/chats reads the mode's messages and consultations by.
func migrateFollowUps(tx *sql.Tx) error {
	_, err := tx.Exec(`
      CREATE TABLE IF NOT EXISTS autoreply_followups (
        send_id TEXT PRIMARY KEY, chat_jid TEXT NOT NULL, created_at INTEGER NOT NULL);
      CREATE INDEX IF NOT EXISTS idx_autoreply_followups_chat ON autoreply_followups(chat_jid, created_at);
      CREATE INDEX IF NOT EXISTS idx_autoreply_followups_created ON autoreply_followups(created_at);
      CREATE INDEX IF NOT EXISTS idx_autoreply_messages_ts ON autoreply_messages(ts);
      CREATE INDEX IF NOT EXISTS idx_autoreply_consults_created ON autoreply_consults(created_at);
    `)
	return err
}

// migrateReceiptsAndTimers is step 11: when each sent message was delivered and read, and
// the disappearing messages timer of each chat. Both have tables of their own because a
// receipt may arrive before its message is stored, and a timer before its chat.
func migrateReceiptsAndTimers(tx *sql.Tx) error {
	_, err := tx.Exec(`
      CREATE TABLE IF NOT EXISTS message_receipts (
        message_id TEXT PRIMARY KEY, delivered_at INTEGER, read_at INTEGER);
      CREATE TABLE IF NOT EXISTS chat_timers (
        chat_jid TEXT PRIMARY KEY, seconds INTEGER NOT NULL, set_at INTEGER NOT NULL);
    `)
	return err
}

// migrateLabelsAndMarks is step 12: the labels of the account and how each chat is organized
// (archived, pinned, muted, labeled), mirrored from WhatsApp. chat_marks keeps the address
// WhatsApp used, so a person may have rows under two. set_at is when the owner made the
// change, updated_at when the daemon wrote the row. app_state_syncs says which collections
// of WhatsApp were read in full.
func migrateLabelsAndMarks(tx *sql.Tx) error {
	_, err := tx.Exec(`
      CREATE TABLE IF NOT EXISTS labels (
        id TEXT PRIMARY KEY, name TEXT NOT NULL, deleted INTEGER NOT NULL DEFAULT 0,
        updated_at INTEGER NOT NULL);
      CREATE TABLE IF NOT EXISTS chat_marks (
        chat_jid TEXT NOT NULL, kind TEXT NOT NULL, label_id TEXT NOT NULL DEFAULT '',
        value INTEGER NOT NULL, set_at INTEGER NOT NULL, updated_at INTEGER NOT NULL,
        PRIMARY KEY (chat_jid, kind, label_id));
      CREATE TABLE IF NOT EXISTS app_state_syncs (
        name TEXT PRIMARY KEY, synced_at INTEGER NOT NULL);
    `)
	return err
}

// silentMessageKinds are the contents stored as 'unknown' that leave a chat as read on the
// phone (waproto.IsSilent).
var silentMessageKinds = []string{
	"encReactionMessage", "pollUpdateMessage", "pollAddOptionMessage", "commentMessage",
	"encCommentMessage", "encEventResponseMessage", "secretEncryptedMessage", "pinInChatMessage",
	"keepInChatMessage", "messageHistoryNotice", "messageHistoryBundle", "protocolMessage",
}

// migrateSilentUnread is step 13: takes off the unread counts the reactions, votes, pins and
// the like that older versions counted. The unread messages of a chat are the last ones
// received.
func migrateSilentUnread(tx *sql.Tx) error {
	paths := make([]string, len(silentMessageKinds))
	for i, kind := range silentMessageKinds {
		paths[i] = `json_type(raw_json, '$.message.` + kind + `') IS NOT NULL`
	}
	_, err := tx.Exec(`UPDATE chats SET unread_count = unread_count - (
          SELECT count(*) FROM (
            SELECT type, raw_json, row_number() OVER (ORDER BY ts DESC, rowid DESC) AS n
              FROM messages WHERE chat_jid = chats.jid AND from_me = 0)
           WHERE n <= chats.unread_count
             AND (type = 'reaction' OR (type = 'unknown'
                  AND CASE WHEN json_valid(raw_json) THEN ` + strings.Join(paths, " OR ") + ` ELSE 0 END)))
        WHERE unread_count > 0`)
	return err
}

// migrateAutoReactions is step 14: the messages the autoreply mode reacted to (ADR 0018), so
// each gets one reaction and a follow-up knows the message was dealt with.
func migrateAutoReactions(tx *sql.Tx) error {
	_, err := tx.Exec(`
      CREATE TABLE IF NOT EXISTS autoreply_reactions (
        message_id TEXT PRIMARY KEY, chat_jid TEXT NOT NULL, message_ts INTEGER NOT NULL,
        created_at INTEGER NOT NULL);
      CREATE INDEX IF NOT EXISTS idx_autoreply_reactions_chat ON autoreply_reactions(chat_jid, message_ts);
    `)
	return err
}

// addColumnIfMissing adds a column to an existing table unless it is already there.
// SQLite has no ADD COLUMN IF NOT EXISTS.
func addColumnIfMissing(tx *sql.Tx, table, column, decl string) error {
	rows, err := tx.Query(fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return err
	}
	found := false
	cols, err := rows.Columns()
	if err != nil {
		rows.Close()
		return err
	}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			rows.Close()
			return err
		}
		for i, c := range cols {
			if c == "name" && fmt.Sprint(vals[i]) == column {
				found = true
			}
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if found {
		return nil
	}
	_, err = tx.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, column, decl))
	return err
}

// placeholders returns n comma separated "?".
func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}

// refreshChatAfterDelete drops a chat left without messages, or resets its last activity
// to the newest remaining message.
func refreshChatAfterDelete(ctx context.Context, q querier, jid string) error {
	if _, err := q.ExecContext(ctx,
		`DELETE FROM chats WHERE jid = ? AND NOT EXISTS (SELECT 1 FROM messages WHERE chat_jid = ?)`,
		jid, jid); err != nil {
		return err
	}
	_, err := q.ExecContext(ctx,
		`UPDATE chats SET last_message_at = (SELECT MAX(ts) FROM messages WHERE chat_jid = ?) WHERE jid = ?`,
		jid, jid)
	return err
}
