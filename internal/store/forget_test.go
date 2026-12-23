package store

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

const (
	forgottenPhone = "5551999998888@s.whatsapp.net"
	forgottenLID   = "111111111111111@lid"
	keptChat       = "222222222222222@lid"
	ownerChat      = "5551999990000@s.whatsapp.net"
	// Words that no other term shares a prefix with, so the search index holds them whole.
	forgottenWord = "zqxforgotten"
	keptWord      = "wvkkept"
)

// seedForgetChat stores the same data for the person to forget (word forgottenWord) and for
// another one (word keptWord): a text, an audio with transcript and files, a receipt, names,
// a draft, a reaction, a pause, and a question to the owner that he quoted in two texts and
// in an audio and that a /admin answered.
func seedForgetChat(t *testing.T, s *Store, mediaDir string) {
	t.Helper()
	for i, p := range []struct{ chat, word string }{{forgottenLID, forgottenWord}, {keptChat, keptWord}} {
		at := int64(1000 * (i + 1))
		id := func(name string) string { return fmt.Sprintf("%s-%d", name, i) }
		ok(t, s.UpsertChat(domain.ChatSummary{JID: p.chat, Name: domain.Ptr("Nome " + p.word)}))
		ok(t, s.UpsertMessage(textMsg(id("text"), p.chat, domain.Ptr(p.chat), "oi "+p.word, at), `{"t":"`+p.word+`"}`))
		audio := retentionMsg(id("audio"), at+1)
		audio.ChatJID = p.chat
		ok(t, s.UpsertMessage(audio, "{}"))
		dir := ChatMediaDir(mediaDir, p.chat)
		ok(t, os.MkdirAll(dir, 0o700))
		path := MediaPathsIn(dir, id("audio"), "ogg").File
		ok(t, os.WriteFile(path, []byte("audio"), 0o600))
		ok(t, s.SaveMedia(domain.MediaArtifact{MessageID: id("audio"), Kind: domain.KindAudio, Mime: "audio/ogg",
			Path: path, Bytes: 5, Transcript: domain.Ptr("fala " + p.word)}))
		photos := ProfilePhotoDir(mediaDir, p.chat)
		ok(t, os.MkdirAll(photos, 0o700))
		ok(t, os.WriteFile(filepath.Join(photos, "1.jpg"), []byte("jpg"), 0o600))
		ok(t, s.SaveReceipt([]string{id("text")}, true, at+2))
		ok(t, s.UpsertContact(domain.ContactRecord{JID: p.chat, PushName: domain.Ptr("Nome " + p.word)}))
		ok(t, s.InsertDraft(DraftRecord{ConfirmToken: id("draft"), ChatJID: p.chat, PayloadJSON: `{"text":"` + p.word + `"}`,
			CreatedAt: at, ExpiresAt: at + 1, Status: DraftPending}))
		if reserved := must(s.ReserveAutoReaction(id("text"), p.chat, at, at)); !reserved {
			t.Fatal("reaction not reserved")
		}
		ok(t, s.PauseAutoReplyChat(p.chat, nil, at))

		// The question to the owner and its draft, then the answer that resolved it.
		ok(t, s.InsertDraft(DraftRecord{ConfirmToken: id("ask-draft"), ChatJID: ownerChat, CreatedAt: at, ExpiresAt: at + 100, Status: DraftPending,
			PayloadJSON: `{"text":"` + p.word + `","grant":{"consultFor":"` + p.chat + `"}}`}))
		ask := SendRecord{SendID: id("ask"), ChatJID: ownerChat, StartedAt: at, Stage: "done", AutoReply: true}
		if d := must(s.ConsumeDraftAndInsertSend(id("ask-draft"), at, ask, AutoReplyGrant{ConsultFor: p.chat})); d == nil {
			t.Fatal("ask draft not consumed")
		}
		ok(t, s.UpsertMessage(textMsg(id("ask-msg"), ownerChat, nil, "#1: "+p.word, at+3), "{}"))
		ok(t, s.InsertAutoReplyMessage(id("ask-msg"), ownerChat, id("ask"), at+3))
		for _, key := range []string{"stanzaID", "stanzaId"} {
			quote := textMsg(id("quote-"+key), ownerChat, domain.Ptr(ownerChat), "deixa comigo", at+4)
			quote.QuotedText = domain.Ptr("#1: " + p.word)
			ok(t, s.UpsertMessage(quote, `{"message":{"extendedTextMessage":{"contextInfo":{"`+key+`":"`+id("ask-msg")+`"}}}}`))
		}
		voice := domain.StoredMessage{
			ID: id("quote-audio"), ChatJID: ownerChat, SenderJID: domain.Ptr(ownerChat), TS: at + 4,
			Type: domain.TypeAudio, MediaState: domain.MediaPending,
		}
		ok(t, s.UpsertMessage(voice, `{"message":{"audioMessage":{"contextInfo":{"stanzaID":"`+id("ask-msg")+`","quotedMessage":{"conversation":"#1: `+p.word+`"}}}}}`))
		ok(t, s.UpsertMessage(textMsg(id("admin"), ownerChat, domain.Ptr(ownerChat), "/admin #1 "+p.word, at+4), "{}"))
		ok(t, s.InsertDraft(DraftRecord{ConfirmToken: id("answer-draft"), ChatJID: p.chat, PayloadJSON: "{}", CreatedAt: at, ExpiresAt: at + 100, Status: DraftPending}))
		answer := SendRecord{SendID: id("answer"), ChatJID: p.chat, StartedAt: at + 5, Stage: "done", AutoReply: true}
		if d := must(s.ConsumeDraftAndInsertSend(id("answer-draft"), at, answer,
			AutoReplyGrant{ApprovalMessageID: id("admin"), ConsultSendID: id("ask"), FollowUp: true})); d == nil {
			t.Fatal("answer draft not consumed")
		}
	}
	ok(t, s.UpsertContact(domain.ContactRecord{JID: forgottenPhone, SavedName: domain.Ptr("Agenda " + forgottenWord)}))
	other := textMsg("owner-text", ownerChat, domain.Ptr(ownerChat), "bom dia", 9000)
	other.QuotedText = domain.Ptr("outro assunto")
	ok(t, s.UpsertMessage(other, "not json"))
}

// inFile counts word in the files of the database, write-ahead log included.
func inFile(t *testing.T, dbPath, word string) int {
	t.Helper()
	n := 0
	for _, p := range []string{dbPath, dbPath + "-wal"} {
		b, err := os.ReadFile(p)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		n += bytes.Count(b, []byte(word))
	}
	return n
}

func (s *Store) countRows(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	ok(t, s.r.QueryRow(`SELECT COUNT(*) FROM `+query, args...).Scan(&n))
	return n
}

func TestForgetChatLeavesNoTraceOfTheConversation(t *testing.T) {
	dir := t.TempDir()
	dbPath, mediaDir := filepath.Join(dir, "wa.db"), filepath.Join(dir, "media")
	s := openAt(t, dbPath)
	seedForgetChat(t, s, mediaDir)
	keptBefore := s.countRows(t, `messages`)
	if inFile(t, dbPath, forgottenWord) < 5 || inFile(t, dbPath, keptWord) < 5 {
		t.Fatal("precondition: the words must be in the file, search index included")
	}

	person := []string{forgottenPhone, forgottenLID}
	messages, files, err := s.ForgetChat(person)
	ok(t, err)
	// Two of the chat, and in the owner's the question, its three quotes and the answer.
	if messages != 7 || len(files) != 1 || files[0].MessageID != "audio-0" {
		t.Fatalf("messages %d, files %+v", messages, files)
	}
	ok(t, RemoveChatFiles(files, person, mediaDir))
	ok(t, s.EmptyLog())

	if n := inFile(t, dbPath, forgottenWord); n != 0 {
		t.Errorf("the conversation is still in the file %d times", n)
	}
	if hits := searchIDs(t, s, SearchMessagesOptions{Query: forgottenWord, Limit: 5}); len(hits) != 0 {
		t.Errorf("still searchable: %v", hits)
	}
	for _, left := range []string{ChatMediaDir(mediaDir, forgottenLID), ProfilePhotoDir(mediaDir, forgottenLID)} {
		if exists(left) {
			t.Errorf("%s still on disk", left)
		}
	}
	for _, query := range []string{`contacts WHERE jid IN (?1, ?2)`, `chats WHERE jid IN (?1, ?2)`, `drafts WHERE chat_jid IN (?1, ?2)`,
		`autoreply_consults WHERE client_jid IN (?1, ?2)`, `autoreply_reactions WHERE chat_jid IN (?1, ?2)`} {
		if n := s.countRows(t, query, forgottenPhone, forgottenLID); n != 0 {
			t.Errorf("%s: %d rows left", query, n)
		}
	}

	// What limits, single use and the owner's decisions depend on has no text and stays.
	for _, query := range []string{`sends WHERE chat_jid = ?`, `autoreply_approvals WHERE chat_jid = ?`,
		`autoreply_followups WHERE chat_jid = ?`, `autoreply_chats WHERE paused = 1 AND chat_jid = ?`} {
		if n := s.countRows(t, query, forgottenLID); n != 1 {
			t.Errorf("%s: %d rows, want 1", query, n)
		}
	}

	// Nothing of anybody else changed.
	if n := s.countRows(t, `messages`); n != keptBefore-7 {
		t.Errorf("%d messages left, want %d", n, keptBefore-7)
	}
	if hits := searchIDs(t, s, SearchMessagesOptions{Query: keptWord, Limit: 9}); len(hits) != 4 {
		t.Errorf("the other conversation lost messages: %v", hits)
	}
	if n := s.countRows(t, `drafts WHERE payload_json LIKE ?`, "%"+keptWord+"%"); n != 2 {
		t.Errorf("the other person has %d drafts, want 2", n)
	}
	if must(s.GetMessage("owner-text")) == nil || !exists(must(s.GetMedia("audio-1")).Path) || !exists(ProfilePhotoDir(mediaDir, keptChat)) {
		t.Error("the owner's message or the other person's files are gone")
	}
	if messages, files, err = s.ForgetChat(person); err != nil || messages != 0 || len(files) != 0 {
		t.Errorf("second call: %d %v %v", messages, files, err)
	}
}

// A draft with a payload that is not JSON must not stop the others from leaving.
func TestForgetChatIgnoresAnUnreadableDraft(t *testing.T) {
	s := openTest(t)
	for _, d := range []DraftRecord{
		{ConfirmToken: "bad", ChatJID: ownerChat, PayloadJSON: "not json"},
		{ConfirmToken: "ask", ChatJID: ownerChat, PayloadJSON: `{"grant":{"consultFor":"` + forgottenLID + `"}}`},
	} {
		d.Status = DraftPending
		ok(t, s.InsertDraft(d))
	}
	_, _, err := s.ForgetChat([]string{forgottenLID})
	ok(t, err)
	if must(s.GetDraft("bad")) == nil || must(s.GetDraft("ask")) != nil {
		t.Error("only the draft about the person must leave")
	}
}

// The log still has the deleted text while a read uses it, and the caller has to know.
func TestEmptyLogFailsDuringARead(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "wa.db")
	s := openAt(t, dbPath)
	_, err := s.w.Exec(`PRAGMA busy_timeout = 1`)
	ok(t, err)
	ok(t, s.UpsertMessage(textMsg("a1", forgottenLID, nil, forgottenWord, 1), "{}"))
	rows, err := s.r.Query(`SELECT id FROM messages`)
	ok(t, err)
	rows.Next()
	_, _, err = s.ForgetChat([]string{forgottenLID})
	ok(t, err)
	if err := s.EmptyLog(); err == nil {
		t.Error("the log was in use")
	}
	ok(t, rows.Close())
	ok(t, s.EmptyLog())
	if n := inFile(t, dbPath, forgottenWord); n != 0 {
		t.Errorf("still in the file %d times", n)
	}
}

func TestSaveMediaNeedsItsMessage(t *testing.T) {
	s := openTest(t)
	err := s.SaveMedia(domain.MediaArtifact{MessageID: "gone", Kind: domain.KindAudio, Path: "/x.ogg", Transcript: domain.Ptr("fala")})
	if !errors.Is(err, ErrMessageGone) {
		t.Fatalf("err = %v", err)
	}
	if must(s.GetMedia("gone")) != nil {
		t.Error("media stored without its message")
	}
}

func TestRemoveChatFilesStaysInsideTheMediaFolder(t *testing.T) {
	dir := t.TempDir()
	mediaDir, outside := filepath.Join(dir, "media"), filepath.Join(dir, "outside.ogg")
	ok(t, os.WriteFile(outside, []byte("x"), 0o600))
	other := ChatMediaDir(mediaDir, keptChat)
	ok(t, os.MkdirAll(other, 0o700))
	ok(t, RemoveChatFiles([]domain.MediaFiles{{MessageID: "outside", Path: outside}}, []string{"..", ".", ""}, mediaDir))
	ok(t, RemoveChatFiles(nil, []string{forgottenLID}, ""))
	if !exists(outside) || !exists(other) {
		t.Error("deleted something that is not of the chat")
	}
}
