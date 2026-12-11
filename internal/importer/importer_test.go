package importer

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kelvynkrug/whats-bridge/internal/rawmsg"
	"github.com/kelvynkrug/whats-bridge/internal/store"
)

// sourceSchema is the schema DDL of the earlier Node.js bridge by migration step,
// copied verbatim so the fixture is a real source database.
var sourceSchema = []string{
	// 1: base schema
	`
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
    `,
	// 2: full text search
	`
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
    `,
	// 3: data only (drops device sync messages); nothing to create.
	``,
	// 4: sends.first_contact
	`ALTER TABLE sends ADD COLUMN first_contact INTEGER NOT NULL DEFAULT 0`,
	// 5: data only (drops album headers and media copies); nothing to create.
	``,
	// 6: edits and deletes
	`ALTER TABLE messages ADD COLUMN edited_at INTEGER;
	 ALTER TABLE messages ADD COLUMN deleted_at INTEGER`,
}

const (
	chatAna   = "5551999998888@s.whatsapp.net"
	chatGroup = "120363000000000001@g.us"
	lidAna    = "123456789012345@lid"
)

var quietLog = slog.New(slog.NewTextHandler(io.Discard, nil))

// fixture is a synthetic state folder of the earlier bridge.
type fixture struct {
	home  string
	db    string
	media string
}

// sqlQuote quotes a string for SQL text built in tests.
func sqlQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// openRaw opens a plain read-write connection to a database file.
func openRaw(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", store.DSN(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// exec runs SQL and fails the test on error.
func exec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("exec %q: %v", q, err)
	}
}

// writeFile creates a file with its folders.
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// newSource builds a source database at schema version upTo (1 to 6), empty.
func newSource(t *testing.T, upTo int) (fixture, *sql.DB) {
	t.Helper()
	home := filepath.Join(t.TempDir(), "old-bridge")
	f := fixture{home: home, db: filepath.Join(home, "wa.db"), media: filepath.Join(home, "media")}
	if err := os.MkdirAll(f.media, 0o700); err != nil {
		t.Fatal(err)
	}
	db := openRaw(t, f.db)
	for i := 0; i < upTo; i++ {
		if sourceSchema[i] != "" {
			exec(t, db, sourceSchema[i])
		}
		exec(t, db, "PRAGMA user_version = "+string(rune('0'+i+1)))
	}
	return f, db
}

// Raw JSON shapes written by the earlier bridge (Baileys WAMessage through JSON.stringify).
const (
	rawNumberTS = `{"key":{"remoteJid":"5551999998888@s.whatsapp.net","fromMe":false,"id":"m-text"},` +
		`"message":{"conversation":"Reunião amanhã às 10h"},"messageTimestamp":1800000000,"pushName":"Ana",` +
		`"participantAlt":"x","addressingMode":"pn","unknownField":{"a":1}}`
	rawStringTS = `{"key":{"remoteJid":"5551999998888@s.whatsapp.net","fromMe":true,"id":"m-string"},` +
		`"message":{"extendedTextMessage":{"text":"orçamento enviado"}},"messageTimestamp":"1800000100"}`
	rawLongAudio = `{"key":{"remoteJid":"5551999998888@s.whatsapp.net","fromMe":false,"id":"m-audio"},` +
		`"message":{"audioMessage":{"mimetype":"audio/ogg; codecs=opus","seconds":7,"ptt":true,` +
		`"mediaKey":{"type":"Buffer","data":[1,2,3,4]},"fileSha256":"AQIDBA==",` +
		`"fileLength":{"low":2048,"high":0,"unsigned":true}}},` +
		`"messageTimestamp":{"low":1800000200,"high":0,"unsigned":true}}`
	rawVideo = `{"key":{"remoteJid":"120363000000000001@g.us","fromMe":false,"id":"m-video",` +
		`"participant":"123456789012345@lid"},"message":{"videoMessage":{"mimetype":"video/mp4",` +
		`"jpegThumbnail":{"type":"Buffer","data":"/9j/"},"fileEncSha256":{"0":9,"1":8,"2":7}}},` +
		`"messageTimestamp":"1800000300"}`
	rawInvalid = `{"key":{"remoteJid":` // truncated JSON
)

// seed fills a schema 6 source with chats, messages, media, contacts and the rest.
func seed(t *testing.T, f fixture, db *sql.DB) {
	t.Helper()
	exec(t, db, `INSERT INTO chats VALUES (?, 'Ana', 0, 1800000300000, 2), (?, 'Família', 1, 1800000300000, 0)`, chatAna, chatGroup)

	msg := `INSERT INTO messages (id, chat_jid, sender_jid, sender_name, from_me, ts, type, text, caption,
		view_once, quoted_text, has_media, media_state, raw_json, edited_at, deleted_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL, 0, NULL, ?, ?, ?, ?, NULL)`
	exec(t, db, msg, "m-text", chatAna, chatAna, "Ana", 0, 1800000000000, "text", "Reunião amanhã às 10h", 0, "none", rawNumberTS, 1800000050000)
	exec(t, db, msg, "m-string", chatAna, nil, nil, 1, 1800000100000, "text", "orçamento enviado", 0, "none", rawStringTS, nil)
	exec(t, db, msg, "m-audio", chatAna, chatAna, "Ana", 0, 1800000200000, "audio", "[Áudio enviado]", 1, "ready", rawLongAudio, nil)
	exec(t, db, msg, "m-video", chatGroup, lidAna, "Ana", 0, 1800000300000, "video", "[Vídeo enviado]", 1, "ready", rawVideo, nil)
	exec(t, db, msg, "m-invalid", chatAna, chatAna, "Ana", 0, 1800000400000, "text", "linha com json quebrado", 0, "none", rawInvalid, nil)
	exec(t, db, msg, "m-noraw", chatAna, chatAna, "Ana", 0, 1800000500000, "image", "[Imagem enviada]", 1, "ready", nil, nil)
	exec(t, db, msg, "m-escape", chatAna, chatAna, "Ana", 0, 1800000600000, "document", "[Documento enviado]", 1, "ready", nil, nil)

	anaDir := filepath.Join(f.media, chatAna)
	groupDir := filepath.Join(f.media, chatGroup)
	writeFile(t, filepath.Join(anaDir, "m-audio.ogg"), "OGGDATA")
	writeFile(t, filepath.Join(anaDir, "m-audio.transcript.txt"), "pode trazer o contrato assinado")
	writeFile(t, filepath.Join(groupDir, "m-video.mp4"), "MP4DATA")
	writeFile(t, filepath.Join(groupDir, "m-video.frames", "frame-001.jpg"), "JPG1")
	writeFile(t, filepath.Join(groupDir, "m-video.frames", "frame-002.jpg"), "JPG2")
	// A secret right next to the media folder that a crafted path tries to reach.
	writeFile(t, filepath.Join(f.home, "token"), "SECRET")

	frames := `["` + filepath.Join(groupDir, "m-video.frames", "frame-001.jpg") + `","` +
		filepath.Join(groupDir, "m-video.frames", "frame-002.jpg") + `","` +
		filepath.Join(groupDir, "m-video.frames", "frame-003.jpg") + `"]`
	media := `INSERT INTO media VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?)`
	exec(t, db, media, "m-audio", "audio", "audio/ogg", filepath.Join(anaDir, "m-audio.ogg"), 7, 7000,
		"pode trazer o contrato assinado", "[]", nil, 1800000201000)
	exec(t, db, media, "m-video", "video", "video/mp4", filepath.Join(groupDir, "m-video.mp4"), 7, 9000,
		"churrasco no sábado", frames, nil, 1800000301000)
	exec(t, db, media, "m-noraw", "image", "image/jpeg", filepath.Join(anaDir, "m-noraw.jpg"), 99, nil,
		nil, "[]", nil, 1800000501000)
	exec(t, db, media, "m-escape", "document", "application/pdf", filepath.Join(f.media, "..", "token"), 6, nil,
		nil, "[]", nil, 1800000601000)

	exec(t, db, `INSERT INTO contacts VALUES (?, 'Ana', 'aninha', '5551999998888@s.whatsapp.net', 1800000200000, 1800000100000),
		('5551888887777@s.whatsapp.net', 'Bruno', NULL, NULL, NULL, NULL)`, lidAna)
	exec(t, db, `INSERT INTO group_participants VALUES (?, ?, ?, 'Ana', 1, 1800000000000)`, chatGroup, lidAna, chatAna)
	exec(t, db, `INSERT INTO drafts VALUES ('tok-pending', ?, '{"kind":"text","text":"oi"}', 'agent-a', 'tr1', 1800000000000, 1800000600000, 'pending'),
		('tok-consumed', ?, '{"kind":"text","text":"ok"}', 'agent-a', 'tr2', 1800000000000, 1800000600000, 'consumed')`, chatAna, chatAna)
	exec(t, db, `INSERT INTO sends VALUES ('send-1', ?, 'agent-a', 'tr2', 1800000100000, 1800000101000, 'done', 1, 1, 0, '["m-string"]', 1)`, chatAna)
	exec(t, db, `INSERT INTO audit (id, ts, trace_id, agent, action, chat_jid, outcome, detail_json) VALUES
		(7, 1800000000000, 'tr1', 'agent-a', 'draft', ?, 'ok', '{"bubbles":1}'),
		(9, 1800000100000, 'tr2', 'agent-a', 'confirm', ?, 'ok', NULL)`, chatAna, chatAna)
	exec(t, db, `INSERT INTO metrics_calls (id, ts, trace_id, agent, tool, duration_ms, status, error) VALUES
		(3, 1800000000000, 'tr1', 'agent-a', 'wa_send_text', 12, 'ok', NULL)`)
}

// newSeededSource is a seeded schema 6 source.
func newSeededSource(t *testing.T) fixture {
	t.Helper()
	f, db := newSource(t, 6)
	seed(t, f, db)
	return f
}

// destination returns destination paths in a fresh folder.
func destination(t *testing.T) (dbPath, mediaDir string) {
	t.Helper()
	home := filepath.Join(t.TempDir(), "whats-bridge")
	return filepath.Join(home, "wa.db"), filepath.Join(home, "media")
}

// count returns SELECT COUNT(*) for a query.
func count(t *testing.T, db *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", q, err)
	}
	return n
}

func TestImportFull(t *testing.T) {
	src := newSeededSource(t)
	// Keep a connection open on the source, like a running source daemon, with a write still
	// in the WAL: the snapshot must see it.
	live := openRaw(t, src.db)
	exec(t, live, `INSERT INTO chats VALUES ('5551777776666@s.whatsapp.net', 'Carla', 0, NULL, 0)`)

	dbPath, mediaDir := destination(t)
	rep, err := Run(context.Background(), Options{From: src.home, DBPath: dbPath, MediaDir: mediaDir, Log: quietLog})
	if err != nil {
		t.Fatalf("run: %v", err)
	}

	want := map[string]int{"chats": 3, "messages": 7, "contacts": 2, "group_participants": 1, "media": 4,
		"drafts": 2, "sends": 1, "audit": 2, "metrics_calls": 1}
	for table, n := range want {
		if rep.Tables[table] != n {
			t.Errorf("report %s = %d, want %d", table, rep.Tables[table], n)
		}
	}
	if rep.SourceSchema != 6 || rep.DryRun {
		t.Errorf("schema %d dryRun %v", rep.SourceSchema, rep.DryRun)
	}
	if rep.RawRefused != 1 || len(rep.RawRefusedIDs) != 1 || rep.RawRefusedIDs[0] != "m-invalid" {
		t.Errorf("raw refused = %d %v", rep.RawRefused, rep.RawRefusedIDs)
	}
	if rep.DraftsExpired != 1 {
		t.Errorf("drafts expired = %d", rep.DraftsExpired)
	}
	// audio + transcript + video + 2 frames
	if rep.Files != 5 || rep.Linked != 5 || rep.Copied != 0 || rep.Bytes != int64(7+31+7+4+4) || rep.BytesCopied != 0 {
		t.Errorf("files %+v", rep)
	}
	// frame-003 and m-noraw.jpg missing; the escaping path refused.
	if rep.MediaMissing != 2 || rep.MediaRefused != 1 {
		t.Errorf("missing %d refused %d", rep.MediaMissing, rep.MediaRefused)
	}
	if s := rep.String(); !strings.Contains(s, "messages            7") || !strings.Contains(s, "m-invalid") {
		t.Errorf("report string:\n%s", s)
	}

	dst := openRaw(t, dbPath)
	for table, n := range want {
		if got := count(t, dst, `SELECT COUNT(*) FROM `+table); got != n {
			t.Errorf("%s rows = %d, want %d", table, got, n)
		}
	}

	// raw_json converted, timestamps normalized, unknown fields dropped.
	for id, wantTS := range map[string]uint64{"m-text": 1800000000, "m-string": 1800000100, "m-audio": 1800000200, "m-video": 1800000300} {
		var raw string
		if err := dst.QueryRow(`SELECT raw_json FROM messages WHERE id = ?`, id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		wmi, err := rawmsg.Decode(raw)
		if err != nil {
			t.Fatalf("%s decode: %v", id, err)
		}
		if wmi.GetMessageTimestamp() != wantTS || wmi.GetKey().GetID() != id {
			t.Errorf("%s: ts %d key %v", id, wmi.GetMessageTimestamp(), wmi.GetKey())
		}
		if strings.Contains(raw, "participantAlt") || strings.Contains(raw, "unknownField") {
			t.Errorf("%s kept unknown fields: %s", id, raw)
		}
	}
	var audioRaw string
	_ = dst.QueryRow(`SELECT raw_json FROM messages WHERE id = 'm-audio'`).Scan(&audioRaw)
	wmi, _ := rawmsg.Decode(audioRaw)
	if a := wmi.GetMessage().GetAudioMessage(); string(a.GetMediaKey()) != "\x01\x02\x03\x04" || a.GetFileLength() != 2048 {
		t.Errorf("audio bytes not normalized: %s", audioRaw)
	}
	var videoRaw string
	_ = dst.QueryRow(`SELECT raw_json FROM messages WHERE id = 'm-video'`).Scan(&videoRaw)
	wmi, _ = rawmsg.Decode(videoRaw)
	if v := wmi.GetMessage().GetVideoMessage(); string(v.GetFileEncSHA256()) != "\x09\x08\x07" || wmi.GetKey().GetParticipant() != lidAna {
		t.Errorf("video not normalized: %s", videoRaw)
	}
	// The refused row is kept with everything but raw_json.
	var invalidRaw sql.NullString
	var invalidText string
	var editedAt sql.NullInt64
	if err := dst.QueryRow(`SELECT raw_json, text FROM messages WHERE id = 'm-invalid'`).Scan(&invalidRaw, &invalidText); err != nil {
		t.Fatal(err)
	}
	if invalidRaw.Valid || invalidText != "linha com json quebrado" {
		t.Errorf("invalid row: %v %q", invalidRaw, invalidText)
	}
	_ = dst.QueryRow(`SELECT edited_at FROM messages WHERE id = 'm-text'`).Scan(&editedAt)
	if editedAt.Int64 != 1800000050000 {
		t.Errorf("edited_at = %v", editedAt)
	}
	if n := count(t, dst, `SELECT COUNT(*) FROM messages WHERE id = 'm-noraw' AND raw_json IS NULL`); n != 1 {
		t.Errorf("NULL raw_json should stay NULL")
	}

	// Contacts keep alias, phone_jid and dates; audit and metrics keep ids.
	if n := count(t, dst, `SELECT COUNT(*) FROM contacts WHERE jid = ? AND alias = 'aninha' AND phone_jid = ?
		AND last_inbound_at = 1800000200000 AND last_outbound_at = 1800000100000`, lidAna, chatAna); n != 1 {
		t.Errorf("contact not kept")
	}
	if n := count(t, dst, `SELECT COUNT(*) FROM audit WHERE id IN (7, 9)`); n != 2 {
		t.Errorf("audit ids not kept")
	}
	if n := count(t, dst, `SELECT COUNT(*) FROM metrics_calls WHERE id = 3 AND tool = 'wa_send_text'`); n != 1 {
		t.Errorf("metrics id not kept")
	}
	if n := count(t, dst, `SELECT COUNT(*) FROM sends WHERE send_id = 'send-1' AND first_contact = 1`); n != 1 {
		t.Errorf("send not kept")
	}

	// Drafts: pending arrives expired, others untouched.
	var status string
	_ = dst.QueryRow(`SELECT status FROM drafts WHERE confirm_token = 'tok-pending'`).Scan(&status)
	if status != "expired" {
		t.Errorf("pending draft status = %q", status)
	}
	_ = dst.QueryRow(`SELECT status FROM drafts WHERE confirm_token = 'tok-consumed'`).Scan(&status)
	if status != "consumed" {
		t.Errorf("consumed draft status = %q", status)
	}

	// Media: paths rewritten into the destination, files hard linked.
	absMedia, _ := filepath.Abs(mediaDir)
	var audioPath, videoPath, videoFrames string
	_ = dst.QueryRow(`SELECT path FROM media WHERE message_id = 'm-audio'`).Scan(&audioPath)
	_ = dst.QueryRow(`SELECT path, frames_json FROM media WHERE message_id = 'm-video'`).Scan(&videoPath, &videoFrames)
	if audioPath != filepath.Join(absMedia, chatAna, "m-audio.ogg") {
		t.Errorf("audio path = %q", audioPath)
	}
	if videoPath != filepath.Join(absMedia, chatGroup, "m-video.mp4") {
		t.Errorf("video path = %q", videoPath)
	}
	wantFrames := `["` + filepath.Join(absMedia, chatGroup, "m-video.frames", "frame-001.jpg") + `","` +
		filepath.Join(absMedia, chatGroup, "m-video.frames", "frame-002.jpg") + `"]`
	if videoFrames != wantFrames {
		t.Errorf("frames = %s, want %s", videoFrames, wantFrames)
	}
	sameFile(t, filepath.Join(src.media, chatAna, "m-audio.ogg"), audioPath)
	sameFile(t, filepath.Join(src.media, chatAna, "m-audio.transcript.txt"), filepath.Join(absMedia, chatAna, "m-audio.transcript.txt"))
	sameFile(t, filepath.Join(src.media, chatGroup, "m-video.frames", "frame-002.jpg"),
		filepath.Join(absMedia, chatGroup, "m-video.frames", "frame-002.jpg"))

	// Missing file and refused path: rows kept, marked pruned like retention does.
	for _, id := range []string{"m-noraw", "m-escape"} {
		var path, frames, errText string
		var bytes int64
		if err := dst.QueryRow(`SELECT path, bytes, frames_json, error FROM media WHERE message_id = ?`, id).
			Scan(&path, &bytes, &frames, &errText); err != nil {
			t.Fatal(err)
		}
		if path != "" || bytes != 0 || frames != "[]" || errText != "PRUNED" {
			t.Errorf("%s not pruned: %q %d %q %q", id, path, bytes, frames, errText)
		}
		var state string
		_ = dst.QueryRow(`SELECT media_state FROM messages WHERE id = ?`, id).Scan(&state)
		if state != "pending" {
			t.Errorf("%s media_state = %q", id, state)
		}
	}
	// The secret outside the media folder never reached the destination.
	_ = filepath.Walk(filepath.Dir(dbPath), func(p string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			if b, _ := os.ReadFile(p); string(b) == "SECRET" {
				t.Errorf("secret copied to %s", p)
			}
		}
		return nil
	})

	// The destination opens with the store and search works on text and transcripts.
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Migrate(); err != nil {
		t.Fatal(err)
	}
	for q, wantID := range map[string]string{"reuniao": "m-text", "orcamento": "m-string", "contrato": "m-audio", "churrasco": "m-video"} {
		hits, err := st.SearchMessages(store.SearchMessagesOptions{Query: q, Limit: 10})
		if err != nil {
			t.Fatalf("search %q: %v", q, err)
		}
		if len(hits) != 1 || hits[0].Message.ID != wantID {
			t.Errorf("search %q = %+v", q, hits)
		}
	}
	got, err := st.GetMessage("m-text")
	if err != nil || got == nil || got.TS != 1800000000000 {
		t.Errorf("GetMessage = %+v %v", got, err)
	}

	// The source was never written.
	var srcStatus string
	var srcRaw string
	_ = live.QueryRow(`SELECT status FROM drafts WHERE confirm_token = 'tok-pending'`).Scan(&srcStatus)
	_ = live.QueryRow(`SELECT raw_json FROM messages WHERE id = 'm-string'`).Scan(&srcRaw)
	if srcStatus != "pending" || srcRaw != rawStringTS {
		t.Errorf("source changed: %q %q", srcStatus, srcRaw)
	}
	if _, err := os.Stat(filepath.Join(src.media, chatAna, "m-audio.ogg")); err != nil {
		t.Errorf("source media gone: %v", err)
	}
}

// sameFile asserts two paths are hard links to one file.
func sameFile(t *testing.T, a, b string) {
	t.Helper()
	ia, err := os.Stat(a)
	if err != nil {
		t.Fatal(err)
	}
	ib, err := os.Stat(b)
	if err != nil {
		t.Fatalf("destination file: %v", err)
	}
	if !os.SameFile(ia, ib) {
		t.Errorf("%s is not a hard link of %s", b, a)
	}
}

func TestImportCopiesWhenLinkFails(t *testing.T) {
	orig := linkFile
	linkFile = func(string, string) error { return errors.New("cross-device link") }
	t.Cleanup(func() { linkFile = orig })

	src := newSeededSource(t)
	dbPath, mediaDir := destination(t)
	rep, err := Run(context.Background(), Options{From: src.home, DBPath: dbPath, MediaDir: mediaDir, Log: quietLog})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if rep.Linked != 0 || rep.Copied != 5 || rep.BytesCopied != rep.Bytes || rep.Bytes == 0 {
		t.Errorf("copy counters: %+v", rep)
	}
	srcPath := filepath.Join(src.media, chatAna, "m-audio.ogg")
	dstPath := filepath.Join(mediaDir, chatAna, "m-audio.ogg")
	ia, _ := os.Stat(srcPath)
	ib, err := os.Stat(dstPath)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(ia, ib) {
		t.Error("expected a copy, got a link")
	}
	if b, _ := os.ReadFile(dstPath); string(b) != "OGGDATA" {
		t.Errorf("copied content = %q", b)
	}
	if ib.Mode().Perm() != 0o600 {
		t.Errorf("copied mode = %v", ib.Mode().Perm())
	}
}

func TestImportDryRunWritesNothing(t *testing.T) {
	src := newSeededSource(t)
	dbPath, mediaDir := destination(t)
	rep, err := Run(context.Background(), Options{From: src.home, DBPath: dbPath, MediaDir: mediaDir, Log: quietLog, DryRun: true})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !rep.DryRun || rep.Tables["messages"] != 7 || rep.RawRefused != 1 || rep.DraftsExpired != 1 ||
		rep.Files != 5 || rep.Linked != 0 || rep.Copied != 0 || rep.MediaMissing != 2 || rep.MediaRefused != 1 {
		t.Errorf("dry run report: %+v", rep)
	}
	if !strings.HasPrefix(rep.String(), "Dry run") {
		t.Errorf("report string: %s", rep.String())
	}
	if _, err := os.Stat(filepath.Dir(dbPath)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("dry run created the destination: %v", err)
	}
}

func TestImportRefusesNonEmptyDestination(t *testing.T) {
	src := newSeededSource(t)
	dbPath, mediaDir := destination(t)
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	// An existing but empty (migrated) destination is fine for a dry run.
	if _, err := Run(context.Background(), Options{From: src.home, DBPath: dbPath, MediaDir: mediaDir, Log: quietLog, DryRun: true}); err != nil {
		t.Fatalf("empty destination refused: %v", err)
	}

	db := openRaw(t, dbPath)
	exec(t, db, `INSERT INTO messages (id, chat_jid, from_me, ts, type) VALUES ('x', 'y', 0, 1, 'text')`)
	_ = db.Close()
	_, err = Run(context.Background(), Options{From: src.home, DBPath: dbPath, MediaDir: mediaDir, Log: quietLog})
	if !errors.Is(err, ErrDestinationNotEmpty) {
		t.Fatalf("err = %v, want ErrDestinationNotEmpty", err)
	}
	if _, err := os.Stat(mediaDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("media written despite refusal")
	}
}

func TestImportRefusesSameDatabase(t *testing.T) {
	src := newSeededSource(t)
	_, err := Run(context.Background(), Options{From: src.home, DBPath: src.db, MediaDir: src.media, Log: quietLog})
	if err == nil || !strings.Contains(err.Error(), "same database") {
		t.Fatalf("err = %v", err)
	}
}

func TestImportRefusesOldSource(t *testing.T) {
	for _, v := range []int{0, 2, 5} {
		f, db := newSource(t, v)
		if v == 0 {
			exec(t, db, sourceSchema[0])
		}
		_ = db.Close()
		dbPath, mediaDir := destination(t)
		_, err := Run(context.Background(), Options{From: f.home, DBPath: dbPath, MediaDir: mediaDir, Log: quietLog})
		if !errors.Is(err, ErrSourceTooOld) || !strings.Contains(err.Error(), "start the earlier bridge once") {
			t.Errorf("version %d: err = %v", v, err)
		}
		if _, err := os.Stat(dbPath); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("version %d: destination created", v)
		}
	}
}

func TestImportRefusesMissingSource(t *testing.T) {
	dbPath, mediaDir := destination(t)
	_, err := Run(context.Background(), Options{From: t.TempDir(), DBPath: dbPath, MediaDir: mediaDir, Log: quietLog})
	if err == nil || !strings.Contains(err.Error(), "no source database") {
		t.Fatalf("err = %v", err)
	}
}

func TestImportRefusesSymlinkOutsideMedia(t *testing.T) {
	f, db := newSource(t, 6)
	outside := filepath.Join(t.TempDir(), "private.txt")
	writeFile(t, outside, "SECRET")
	link := filepath.Join(f.media, chatAna, "m-link.jpg")
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	// A relative path with .. is also refused.
	exec(t, db, `INSERT INTO messages (id, chat_jid, from_me, ts, type, has_media, media_state, edited_at, deleted_at)
		VALUES ('m-link', ?, 0, 1, 'image', 1, 'ready', NULL, NULL), ('m-rel', ?, 0, 2, 'image', 1, 'ready', NULL, NULL)`, chatAna, chatAna)
	exec(t, db, `INSERT INTO media (message_id, kind, path, frames_json) VALUES ('m-link', 'image', ?, '[]'),
		('m-rel', 'image', '../../outside.jpg', `+sqlQuote(`["`+filepath.Join(f.media, "..", "token")+`"]`)+`)`, link)
	_ = db.Close()

	dbPath, mediaDir := destination(t)
	rep, err := Run(context.Background(), Options{From: f.home, DBPath: dbPath, MediaDir: mediaDir, Log: quietLog})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if rep.MediaRefused != 2 || rep.Files != 0 {
		t.Errorf("report: %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(mediaDir, chatAna, "m-link.jpg")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("symlink target imported")
	}
}

func TestImportCancelled(t *testing.T) {
	src := newSeededSource(t)
	dbPath, mediaDir := destination(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Run(ctx, Options{From: src.home, DBPath: dbPath, MediaDir: mediaDir, Log: quietLog}); err == nil {
		t.Fatal("expected an error from a cancelled context")
	}
	if st, err := os.Stat(dbPath); err == nil {
		db := openRaw(t, dbPath)
		if n := count(t, db, `SELECT COUNT(*) FROM messages`); n != 0 {
			t.Errorf("partial import committed: %d messages (%v)", n, st.Size())
		}
	}
}

func TestImportFromStoppedSource(t *testing.T) {
	f, db := newSource(t, 6)
	seed(t, f, db)
	// Closing the last connection checkpoints the WAL and removes -wal and -shm, like a
	// stopped source daemon.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(f.db, 0o400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(f.db, 0o600) })
	dbPath, mediaDir := destination(t)
	rep, err := Run(context.Background(), Options{From: f.home, DBPath: dbPath, MediaDir: mediaDir, Log: quietLog})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if rep.Tables["messages"] != 7 {
		t.Errorf("messages = %d", rep.Tables["messages"])
	}
	t.Log("\n" + rep.String())
}
