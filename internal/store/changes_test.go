package store

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

const (
	changesGroup = "120363000000000001@g.us"
	bia          = "5551977776666@s.whatsapp.net"
	caio         = "5551955554444@s.whatsapp.net"
	admin        = "5551966665555@s.whatsapp.net"
	tsBase       = int64(1_800_000_000_000)
)

// edit builds an edit change from sender (nil means the user).
func edit(chat, target string, sender *string, text string) domain.MessageChange {
	return domain.MessageChange{Kind: "edit", ChatJID: chat, TargetID: target, FromMe: sender == nil, SenderJID: sender, At: tsBase + 60_000, Text: domain.Ptr(text)}
}

// revoke builds a delete-for-everyone change from sender (nil means the user).
func revoke(chat, target string, sender *string) domain.MessageChange {
	return domain.MessageChange{Kind: "revoke", ChatJID: chat, TargetID: target, FromMe: sender == nil, SenderJID: sender, At: tsBase + 60_000}
}

func TestApplyMessageChangeEdit(t *testing.T) {
	s := openTest(t)
	ok(t, s.UpsertMessage(textMsg("m1", ana, domain.Ptr(ana), "oi", tsBase), "{}"))

	res := must(s.ApplyMessageChange(edit(ana, "m1", domain.Ptr(ana), "oi, tudo bem?")))
	if res.Outcome != ChangeApplied || res.MediaFiles != nil {
		t.Fatalf("res = %+v", res)
	}
	m := must(s.GetMessage("m1"))
	if str(m.Text) != "oi, tudo bem?" || m.EditedAt == nil || *m.EditedAt != tsBase+60_000 {
		t.Fatalf("m = %+v", m)
	}
	if got := searchIDs(t, s, SearchMessagesOptions{Query: "tudo", Limit: 5}); !reflect.DeepEqual(got, []string{"m1"}) {
		t.Fatalf("edited text is searchable: %v", got)
	}
	// Redelivery of the original (retry) does not undo the edit.
	ok(t, s.UpsertMessage(textMsg("m1", ana, domain.Ptr(ana), "oi", tsBase), "{}"))
	if got := must(s.GetMessage("m1")); str(got.Text) != "oi, tudo bem?" {
		t.Fatalf("redelivery undid the edit: %q", str(got.Text))
	}
}

func TestApplyMessageChangeOutcomes(t *testing.T) {
	s := openTest(t)
	ok(t, s.UpsertMessage(textMsg("g1", changesGroup, domain.Ptr(bia), "reunião às 10h", tsBase), "{}"))
	ok(t, s.UpsertMessage(textMsg("mine", ana, nil, "meu", tsBase), "{}"))
	cases := []struct {
		name string
		c    domain.MessageChange
		want string
	}{
		{"edit by someone else", edit(changesGroup, "g1", domain.Ptr(caio), "cancelada"), ChangeIgnored},
		{"missing original", edit(ana, "sumida", domain.Ptr(ana), "x"), ChangeMissing},
		{"other chat", edit(ana, "g1", domain.Ptr(bia), "x"), ChangeIgnored},
		{"others cannot edit mine", edit(ana, "mine", domain.Ptr(ana), "x"), ChangeIgnored},
		{"edit without text", domain.MessageChange{Kind: "edit", ChatJID: ana, TargetID: "mine", FromMe: true}, ChangeIgnored},
		{"I edit mine", edit(ana, "mine", nil, "meu editado"), ChangeApplied},
	}
	for _, c := range cases {
		if got := must(s.ApplyMessageChange(c.c)); got.Outcome != c.want {
			t.Errorf("%s: %s, want %s", c.name, got.Outcome, c.want)
		}
	}
	if m := must(s.GetMessage("g1")); str(m.Text) != "reunião às 10h" || m.EditedAt != nil {
		t.Fatalf("g1 changed: %+v", m)
	}
}

func TestApplyMessageChangeEditByLinkedLID(t *testing.T) {
	s := openTest(t)
	lid := "123456789012345@lid"
	ok(t, s.UpsertContact(domain.ContactRecord{JID: lid, PhoneJID: domain.Ptr(bia)}))
	ok(t, s.UpsertContact(domain.ContactRecord{JID: bia, PhoneJID: domain.Ptr(bia)}))
	ok(t, s.UpsertMessage(textMsg("g", changesGroup, domain.Ptr(bia), "antes", tsBase), "{}"))
	if got := must(s.ApplyMessageChange(edit(changesGroup, "g", domain.Ptr(lid), "depois"))); got.Outcome != ChangeApplied {
		t.Fatalf("LID and phone of the same person: %s", got.Outcome)
	}
}

func TestApplyMessageChangeRevoke(t *testing.T) {
	s := openTest(t)
	photo := textMsg("f1", ana, domain.Ptr(ana), "[Imagem]", tsBase)
	photo.Type, photo.Caption, photo.HasMedia, photo.MediaState = domain.TypeImage, domain.Ptr("foto do contrato"), true, domain.MediaPending
	raw := `{"key":{"remoteJID":"` + ana + `","ID":"f1"},"message":{"imageMessage":{"caption":"foto do contrato"}}}`
	ok(t, s.UpsertMessage(photo, raw))
	ok(t, s.SaveMedia(domain.MediaArtifact{MessageID: "f1", Kind: domain.KindImage, Mime: "image/jpeg", Path: "/media/f1.jpg", Bytes: 3, FramePaths: []string{"/media/f1.frames/1.jpg"}}))

	res := must(s.ApplyMessageChange(revoke(ana, "f1", domain.Ptr(ana))))
	want := &domain.MediaFiles{MessageID: "f1", Path: "/media/f1.jpg", FramePaths: []string{"/media/f1.frames/1.jpg"}}
	if res.Outcome != ChangeApplied || !reflect.DeepEqual(res.MediaFiles, want) {
		t.Fatalf("res = %+v", res)
	}
	m := must(s.GetMessage("f1"))
	if m.Text != nil || m.Caption != nil || m.HasMedia || m.MediaState != domain.MediaNone || m.DeletedAt == nil || *m.DeletedAt != tsBase+60_000 {
		t.Fatalf("m = %+v", m)
	}
	if must(s.GetMedia("f1")) != nil {
		t.Fatalf("media row must go")
	}
	var kept map[string]any
	ok(t, json.Unmarshal([]byte(must(s.GetRawJSON("f1"))), &kept))
	if len(kept) != 1 || kept["key"] == nil {
		t.Fatalf("only the key stays in raw_json: %v", kept)
	}
	// Redelivery does not bring it back, and a second revoke is ignored.
	ok(t, s.UpsertMessage(photo, raw))
	if got := must(s.GetMessage("f1")); got.Text != nil {
		t.Fatalf("redelivery revived the message")
	}
	if got := must(s.ApplyMessageChange(revoke(ana, "f1", domain.Ptr(ana)))); got.Outcome != ChangeIgnored {
		t.Fatalf("second revoke: %s", got.Outcome)
	}
}

func TestApplyMessageChangeGroupAdminRevoke(t *testing.T) {
	s := openTest(t)
	ok(t, s.ReplaceGroupParticipants(changesGroup, []domain.GroupParticipant{
		{JID: bia, PhoneJID: domain.Ptr(bia)},
		{JID: caio, PhoneJID: domain.Ptr(caio)},
		{JID: admin, PhoneJID: domain.Ptr(admin), IsAdmin: true},
	}, 1))
	ok(t, s.UpsertMessage(textMsg("g2", changesGroup, domain.Ptr(bia), "spam", tsBase), "{}"))
	ok(t, s.UpsertMessage(textMsg("g3", changesGroup, domain.Ptr(bia), "spam 2", tsBase), "{}"))
	if got := must(s.ApplyMessageChange(revoke(changesGroup, "g2", domain.Ptr(caio)))); got.Outcome != ChangeIgnored {
		t.Fatalf("caio is not admin: %s", got.Outcome)
	}
	if got := must(s.ApplyMessageChange(revoke(changesGroup, "g2", domain.Ptr(admin)))); got.Outcome != ChangeApplied {
		t.Fatalf("admin revoke: %s", got.Outcome)
	}
	if got := must(s.ApplyMessageChange(revoke(changesGroup, "g3", nil))); got.Outcome != ChangeApplied {
		t.Fatalf("the user revoking in a group is trusted: %s", got.Outcome)
	}
	// Admins cannot edit other people's messages.
	ok(t, s.UpsertMessage(textMsg("g4", changesGroup, domain.Ptr(bia), "x", tsBase), "{}"))
	if got := must(s.ApplyMessageChange(edit(changesGroup, "g4", domain.Ptr(admin), "y"))); got.Outcome != ChangeIgnored {
		t.Fatalf("admin edit: %s", got.Outcome)
	}
}

func TestListStoredMessageChangesAndDropMessage(t *testing.T) {
	s := openTest(t)
	ok(t, s.UpsertChat(domain.ChatSummary{JID: ana, Name: domain.Ptr("Ana"), LastMessageAt: domain.Ptr(tsBase)}))
	ok(t, s.UpsertMessage(textMsg("v1", ana, domain.Ptr(ana), "versão 1", tsBase), "{}"))
	stored := func(id string, ts int64, typ any) {
		raw := fmt.Sprintf(`{"key":{"remoteJid":%q,"id":%q},"message":{"protocolMessage":{"type":%s}}}`, ana, id, must(json.Marshal(typ)))
		ok(t, s.UpsertMessage(unknownMsg(id, ana, ts), raw))
	}
	stored("u2", tsBase+2, "REVOKE")
	stored("u1", tsBase+1, "MESSAGE_EDIT")
	stored("u3", tsBase+3, 14)
	stored("u4", tsBase+4, 0)
	stored("sync", tsBase+5, "HISTORY_SYNC_NOTIFICATION")
	ok(t, s.UpsertMessage(unknownMsg("new-form", ana, tsBase+6), fromBaileys(t,
		fmt.Sprintf(`{"key":{"remoteJid":%q,"id":"new-form"},"message":{"protocolMessage":{"type":"REVOKE","key":{"id":"v1"}}}}`, ana))))

	got := must(s.ListStoredMessageChanges())
	var ids []string
	for _, c := range got {
		ids = append(ids, c.ID)
	}
	if !reflect.DeepEqual(ids, []string{"u1", "u2", "u3", "u4", "new-form"}) {
		t.Fatalf("ids = %v", ids)
	}

	for _, id := range ids {
		ok(t, s.DropMessage(id))
	}
	ok(t, s.DropMessage("sync"))
	ok(t, s.DropMessage("does-not-exist"))
	chats := must(s.ListChats(5, false))
	if len(chats) != 1 || *chats[0].LastMessageAt != tsBase {
		t.Fatalf("chat activity goes back to v1: %+v", chats)
	}
	ok(t, s.DropMessage("v1"))
	if chats := must(s.ListChats(5, false)); len(chats) != 0 {
		t.Fatalf("empty chat leaves the list: %+v", chats)
	}
}

func TestInsertMessageIfNewAndMediaState(t *testing.T) {
	s := openTest(t)
	audio := textMsg("a1", ana, domain.Ptr(ana), "[Áudio]", tsBase)
	audio.Type, audio.HasMedia, audio.MediaState = domain.TypeAudio, true, domain.MediaPending
	if !must(s.InsertMessageIfNew(audio, "{}")) {
		t.Fatalf("first insert")
	}
	if must(s.InsertMessageIfNew(audio, "{}")) {
		t.Fatalf("second insert must report false")
	}
	ok(t, s.SaveMedia(domain.MediaArtifact{MessageID: "a1", Kind: domain.KindAudio, Mime: "audio/ogg", Path: "/tmp/a1.ogg", Bytes: 1, Transcript: domain.Ptr("oi")}))
	ok(t, s.UpsertMessage(audio, "{}"))
	if got := must(s.GetMessage("a1")).MediaState; got != domain.MediaReady {
		t.Fatalf("redelivery must not reset processed media: %s", got)
	}
	media := must(s.GetMedia("a1"))
	if media.FramePaths == nil || len(media.FramePaths) != 0 {
		t.Fatalf("frame paths never nil: %#v", media.FramePaths)
	}

	states := []struct {
		err  *string
		want domain.MediaState
	}{
		{nil, domain.MediaReady},
		{domain.Ptr("MEDIA_EXPIRED: gone"), domain.MediaExpired},
		{domain.Ptr("PRUNED"), domain.MediaPending},
		{domain.Ptr("WHISPER_FAILED"), domain.MediaReady},
		{domain.Ptr("FFMPEG_FAILED"), domain.MediaReady},
		{domain.Ptr("DOWNLOAD_FAILED"), domain.MediaFailed},
	}
	for _, c := range states {
		ok(t, s.SaveMedia(domain.MediaArtifact{MessageID: "a1", Kind: domain.KindAudio, Error: c.err}))
		if got := must(s.GetMessage("a1")).MediaState; got != c.want {
			t.Errorf("%s: %s, want %s", str(c.err), got, c.want)
		}
	}
}

func TestChatsUnreadAndNames(t *testing.T) {
	s := openTest(t)
	ok(t, s.UpsertChat(domain.ChatSummary{JID: ana, Name: domain.Ptr("Ana"), LastMessageAt: domain.Ptr[int64](2000), UnreadCount: 1}))
	ok(t, s.UpsertChat(domain.ChatSummary{JID: ana, LastMessageAt: domain.Ptr[int64](1000), UnreadCount: 2}))
	chats := must(s.ListChats(10, true))
	if len(chats) != 1 || chats[0].UnreadCount != 3 || str(chats[0].Name) != "Ana" || *chats[0].LastMessageAt != 2000 {
		t.Fatalf("chats = %+v", chats)
	}
	ok(t, s.ClearUnread(ana))
	if got := must(s.ListChats(10, true)); len(got) != 0 {
		t.Fatalf("after clear: %+v", got)
	}
	ok(t, s.MarkUnread(ana))
	ok(t, s.MarkUnread(ana))
	if got := must(s.ListChats(10, true)); len(got) != 1 || got[0].UnreadCount != 1 {
		t.Fatalf("marked unread: %+v", got)
	}
	ok(t, s.UpsertChat(domain.ChatSummary{JID: ana, UnreadCount: 2}))
	ok(t, s.MarkUnread(ana))
	if got := must(s.ListChats(10, true)); got[0].UnreadCount != 3 {
		t.Fatalf("marking unread must keep a real count: %+v", got)
	}
	ok(t, s.ClearUnread(ana))
	if got := must(s.GetChatName(ana)); str(got) != "Ana" {
		t.Fatalf("name %q", str(got))
	}
	if got := must(s.GetChatName("nobody@s.whatsapp.net")); got != nil {
		t.Fatalf("unknown chat name: %q", *got)
	}
	if got := must(s.GetRawJSON("missing")); got != "" {
		t.Fatalf("missing raw json: %q", got)
	}
}

// A read on another device leaves unread only what arrived after it, never raises the
// counter, and counts neither our own messages nor other chats.
func TestReadUpTo(t *testing.T) {
	s := openTest(t)
	sender := domain.Ptr(ana)
	for _, m := range []domain.StoredMessage{
		textMsg("u1", ana, sender, "antes", 1000),
		textMsg("u2", ana, sender, "depois", 3000),
		textMsg("u3", ana, sender, "depois também", 4000),
		textMsg("u4", ana, nil, "minha", 5000),
		textMsg("u5", "outro@s.whatsapp.net", nil, "outra conversa", 6000),
	} {
		must(s.InsertMessageIfNew(m, "{}"))
	}
	ok(t, s.UpsertChat(domain.ChatSummary{JID: ana, UnreadCount: 3}))
	ok(t, s.ReadUpTo(ana, 2000))
	if got := must(s.ListChats(10, true)); len(got) != 1 || got[0].UnreadCount != 2 {
		t.Fatalf("after a read at 2000: %+v", got)
	}
	ok(t, s.ReadUpTo(ana, 4000))
	ok(t, s.ReadUpTo(ana, 0))
	if got := must(s.ListChats(10, true)); len(got) != 0 {
		t.Fatalf("a late read raised the counter: %+v", got)
	}

	// The chat list action covers up to the last message; what came after it was a reaction.
	for id, typ := range map[string]domain.MessageType{"u6": domain.TypeReaction, "u7": domain.TypeUnknown} {
		m := textMsg(id, ana, sender, "", 9000)
		m.Type = typ
		must(s.InsertMessageIfNew(m, "{}"))
	}
	ok(t, s.UpsertChat(domain.ChatSummary{JID: ana, UnreadCount: 3}))
	ok(t, s.ReadUpTo(ana, 4000))
	if got := must(s.ListChats(10, true)); len(got) != 0 {
		t.Fatalf("a reaction kept the chat unread: %+v", got)
	}
}
