package store

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/rawmsg"
)

const (
	me  = "100000000000001@lid"
	ana = "5551999998888@s.whatsapp.net"
)

// unknownMsg is an 'unknown' message as older versions stored it.
func unknownMsg(id, chat string, ts int64) domain.StoredMessage {
	return domain.StoredMessage{ID: id, ChatJID: chat, FromMe: true, TS: ts, Type: domain.TypeUnknown, MediaState: domain.MediaNone}
}

// rawProtocol is raw_json as the earlier Node.js bridge stored it: protobuf toJSON writes the enum by name.
func rawProtocol(typ string) string {
	return fmt.Sprintf(`{"key":{"remoteJid":%q,"fromMe":true},"message":{"protocolMessage":{"type":%q}}}`, me, typ)
}

// fromBaileys converts a Baileys raw_json into the new form, failing the test on error.
func fromBaileys(t *testing.T, raw string) string {
	t.Helper()
	out, err := rawmsg.FromBaileys(raw)
	if err != nil {
		t.Fatalf("FromBaileys: %v", err)
	}
	return out
}

// reopenAt sets user_version to version and migrates the database again.
func reopenAt(t *testing.T, path string, version int) *Store {
	t.Helper()
	rawExec(t, path, fmt.Sprintf("PRAGMA user_version = %d", version))
	s := openAt(t, path)
	if v := must(s.SchemaVersion()); v != SchemaLatest {
		t.Fatalf("version %d", v)
	}
	return s
}

func TestMigration3DropsDeviceSyncMessages(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	s := openAt(t, path)
	ok(t, s.UpsertMessage(unknownMsg("hist", me, 1000), rawProtocol("HISTORY_SYNC_NOTIFICATION")))
	ok(t, s.UpsertMessage(unknownMsg("chave", me, 1000), rawProtocol("APP_STATE_SYNC_KEY_SHARE")))
	ok(t, s.UpsertMessage(unknownMsg("numero", me, 1000), `{"message":{"protocolMessage":{"type":5}}}`))
	// The new raw_json form (enum numbers) is caught as well.
	ok(t, s.UpsertMessage(unknownMsg("novo", me, 1000), fromBaileys(t, rawProtocol("LID_MIGRATION_MAPPING_SYNC"))))
	ok(t, s.UpsertMessage(unknownMsg("edicao", me, 1000), rawProtocol("MESSAGE_EDIT")))
	ok(t, s.UpsertMessage(unknownMsg("quebrado", me, 1000), "{nao e json"))
	text := unknownMsg("texto", me, 1000)
	text.Type, text.Text = domain.TypeText, domain.Ptr("reunião amanhã")
	ok(t, s.UpsertMessage(text, rawProtocol("HISTORY_SYNC_NOTIFICATION")))

	onlySync := "100000000000002@lid"
	withNote := "100000000000003@lid"
	ok(t, s.UpsertChat(domain.ChatSummary{JID: onlySync, LastMessageAt: domain.Ptr[int64](9000)}))
	ok(t, s.UpsertMessage(unknownMsg("so-sync", onlySync, 9000), rawProtocol("HISTORY_SYNC_NOTIFICATION")))
	ok(t, s.UpsertChat(domain.ChatSummary{JID: withNote, LastMessageAt: domain.Ptr[int64](8000)}))
	note := unknownMsg("nota", withNote, 2000)
	note.Type, note.Text = domain.TypeText, domain.Ptr("lembrar do pix")
	ok(t, s.UpsertMessage(note, "{}"))
	ok(t, s.UpsertMessage(unknownMsg("nota-sync", withNote, 8000), rawProtocol("APP_STATE_SYNC_KEY_SHARE")))
	ok(t, s.Close())

	m := reopenAt(t, path, 2)
	for _, id := range []string{"hist", "chave", "numero", "novo"} {
		if must(m.GetMessage(id)) != nil {
			t.Errorf("%s should be gone", id)
		}
	}
	for _, id := range []string{"edicao", "quebrado", "texto"} {
		if must(m.GetMessage(id)) == nil {
			t.Errorf("%s should stay", id)
		}
	}
	if got := searchIDs(t, m, SearchMessagesOptions{Query: "reuniao", Limit: 5}); len(got) != 1 || got[0] != "texto" {
		t.Fatalf("search after migration: %v", got)
	}
	chats := must(m.ListChats(50, false))
	for _, c := range chats {
		if c.JID == onlySync {
			t.Fatalf("chat with only sync messages must leave the list")
		}
		if c.JID == withNote && (c.LastMessageAt == nil || *c.LastMessageAt != 2000) {
			t.Fatalf("last activity goes back to the note: %v", c.LastMessageAt)
		}
	}
}

// rawChild is a child message as protobuf toJSON writes it.
func rawChild(associationType any) string {
	b, _ := json.Marshal(map[string]any{
		"message": map[string]any{
			"messageContextInfo":     map[string]any{"messageAssociation": map[string]any{"associationType": associationType, "parentMessageKey": map[string]any{"id": "foto"}}},
			"associatedChildMessage": map[string]any{"message": map[string]any{"imageMessage": map[string]any{}}},
		},
	})
	return string(b)
}

func TestMigration5DropsRedundantMessages(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	s := openAt(t, path)
	cases := []struct {
		id, raw string
		gone    bool
	}{
		{"album", `{"message":{"albumMessage":{"expectedImageCount":2}}}`, true},
		{"hd", rawChild("HD_IMAGE_DUAL_UPLOAD"), true},
		{"movimento", rawChild("MOTION_PHOTO"), true},
		{"hevc-numero", rawChild(19), true},
		{"novo-hd", fromBaileys(t, rawChild("HD_VIDEO_DUAL_UPLOAD")), true},
		{"figurinha", rawChild("STICKER_ANNOTATION"), false},
		{"quebrado", "{nao e json", false},
	}
	for _, c := range cases {
		ok(t, s.UpsertMessage(unknownMsg(c.id, ana, 1000), c.raw))
	}
	photo := unknownMsg("foto", ana, 1000)
	photo.Type, photo.HasMedia, photo.MediaState = domain.TypeImage, true, domain.MediaPending
	ok(t, s.UpsertMessage(photo, rawChild("HD_IMAGE_DUAL_UPLOAD")))
	ok(t, s.Close())

	m := reopenAt(t, path, 4)
	for _, c := range cases {
		if gone := must(m.GetMessage(c.id)) == nil; gone != c.gone {
			t.Errorf("%s: gone=%v, want %v", c.id, gone, c.gone)
		}
	}
	if must(m.GetMessage("foto")) == nil {
		t.Errorf("the real photo stays")
	}
}

func TestMigration6AddsChangeColumnsIdempotently(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wa.db")
	s := openAt(t, path)
	ok(t, s.UpsertMessage(textMsg("m", ana, nil, "oi", 1), "{}"))
	if m := must(s.GetMessage("m")); m.EditedAt != nil || m.DeletedAt != nil {
		t.Fatalf("new columns start null")
	}
	ok(t, s.Close())
	reopenAt(t, path, 5)
}

func TestMigration7AddsSavedNameIdempotently(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wa.db")
	s := openAt(t, path)
	ok(t, s.UpsertContact(domain.ContactRecord{JID: ana, PushName: domain.Ptr("Ana")}))
	ok(t, s.Close())
	s = reopenAt(t, path, 6)
	if ms := must(s.ResolveContact("ana")); len(ms) != 1 || str(ms[0].Name) != "Ana" {
		t.Fatalf("contact after the migration: %+v", ms)
	}
	ok(t, s.UpsertContact(domain.ContactRecord{JID: ana, SavedName: domain.Ptr("Ana Trabalho")}))
	if ms := must(s.ResolveContact("trabalho")); len(ms) != 1 {
		t.Fatalf("saved name after the migration: %+v", ms)
	}
}
