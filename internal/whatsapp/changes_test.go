package whatsapp

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"google.golang.org/protobuf/proto"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/rawmsg"
)

const (
	grupo1 = "120363000000000001@g.us"
	bia    = "5551977776666@s.whatsapp.net"
	caio   = "5551955554444@s.whatsapp.net"
	admin  = "5551966665555@s.whatsapp.net"
)

var t0 = time.Unix(1_800_000_000, 0)

// changeMessage is an edit or revoke protocolMessage. who "" means the user.
func changeMessage(kind waE2E.ProtocolMessage_Type, chat, target, who, newText string) *waE2E.Message {
	key := &waCommon.MessageKey{RemoteJID: proto.String(chat), ID: proto.String(target), FromMe: proto.Bool(who == "")}
	if who != "" && chat != who {
		key.Participant = proto.String(who)
	}
	p := &waE2E.ProtocolMessage{Type: kind.Enum(), Key: key}
	if newText != "" {
		p.EditedMessage = &waE2E.Message{Conversation: proto.String(newText)}
		p.TimestampMS = proto.Int64(t0.Add(time.Minute).UnixMilli())
	}
	return &waE2E.Message{ProtocolMessage: p}
}

func TestEditByAuthorChangesTextOnly(t *testing.T) {
	h := newHarness(t, 7)
	if !h.live(t, textEvent("m1", ana, ana, "oi", t0)) {
		t.Fatal("original")
	}
	edit := changeMessage(waE2E.ProtocolMessage_MESSAGE_EDIT, ana, "m1", ana, "oi, tudo bem?")
	if h.live(t, msgEvent("e1", ana, ana, t0.Add(time.Minute), edit)) {
		t.Fatal("the edit must not become a message")
	}
	m, _ := h.store.GetMessage("m1")
	if str(m.Text) != "oi, tudo bem?" || m.EditedAt == nil || *m.EditedAt != t0.Add(time.Minute).UnixMilli() {
		t.Errorf("edit not applied: %+v", m)
	}
	if got := h.store.chat(ana).UnreadCount; got != 1 {
		t.Errorf("only the original counts: %d", got)
	}

	h.live(t, textEvent("m1", ana, ana, "oi", t0))
	if m, _ := h.store.GetMessage("m1"); str(m.Text) != "oi, tudo bem?" {
		t.Error("redelivery of the original undid the edit")
	}

	// Newer clients wrap the edit in editedMessage; whatsmeow unwraps it.
	inner := changeMessage(waE2E.ProtocolMessage_MESSAGE_EDIT, ana, "m1", ana, "oi, tudo certo?")
	wrapped := &waE2E.Message{EditedMessage: &waE2E.FutureProofMessage{Message: inner}}
	if h.live(t, msgEvent("e1b", ana, ana, t0.Add(time.Minute), wrapped)) {
		t.Fatal("the wrapped edit must not become a message")
	}
	if m, _ := h.store.GetMessage("m1"); str(m.Text) != "oi, tudo certo?" {
		t.Errorf("wrapped edit not applied: %q", str(m.Text))
	}
}

func TestEditBySomeoneElseIsIgnored(t *testing.T) {
	h := newHarness(t, 7)
	h.live(t, textEvent("g1", grupo1, bia, "reunião às 10h", t0))
	h.live(t, msgEvent("e2", grupo1, caio, t0, changeMessage(waE2E.ProtocolMessage_MESSAGE_EDIT, grupo1, "g1", caio, "reunião cancelada")))
	m, _ := h.store.GetMessage("g1")
	if str(m.Text) != "reunião às 10h" || m.EditedAt != nil {
		t.Errorf("foreign edit applied: %+v", m)
	}
}

func TestEditOfMissingMessageBecomesTheMessage(t *testing.T) {
	h := newHarness(t, 7)
	now := time.Now()
	wm := &waWeb.WebMessageInfo{
		Key:              &waCommon.MessageKey{RemoteJID: proto.String(ana), ID: proto.String("e3"), FromMe: proto.Bool(false)},
		Message:          changeMessage(waE2E.ProtocolMessage_MESSAGE_EDIT, ana, "sumida", ana, "só veio na edição"),
		MessageTimestamp: proto.Uint64(uint64(now.Unix())),
	}
	h.client.emit(historyEvent(conversation(ana, "", now, &waHistorySync.HistorySyncMsg{Message: wm})))
	m, _ := h.store.GetMessage("sumida")
	if m == nil {
		t.Fatal("the edit must become the message")
	}
	if str(m.Text) != "só veio na edição" || m.FromMe || str(m.SenderJID) != ana || m.EditedAt == nil {
		t.Errorf("unexpected %+v", m)
	}
	if e, _ := h.store.GetMessage("e3"); e != nil {
		t.Error("the edit itself must not be stored")
	}
	if got := h.store.chat(ana).UnreadCount; got != 0 {
		t.Errorf("must not add unread: %d", got)
	}
}

func TestRevokeRemovesContentAndMedia(t *testing.T) {
	h := newHarness(t, 7)
	foto := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("foto do contrato"), Mimetype: proto.String("image/jpeg")}}
	h.live(t, msgEvent("f1", ana, ana, t0, foto))
	dir := filepath.Join(h.c.mediaDir, "chat")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "f1.jpg")
	if err := os.WriteFile(file, []byte("jpg"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.store.media["f1"] = domain.MediaFiles{MessageID: "f1", Path: file}

	h.live(t, msgEvent("r1", ana, ana, t0.Add(time.Minute), changeMessage(waE2E.ProtocolMessage_REVOKE, ana, "f1", ana, "")))
	m, _ := h.store.GetMessage("f1")
	if m.Text != nil || m.Caption != nil || m.HasMedia || m.DeletedAt == nil || *m.DeletedAt != t0.Add(time.Minute).UnixMilli() {
		t.Errorf("revoke not applied: %+v", m)
	}
	if r, _ := h.store.GetMessage("r1"); r != nil {
		t.Error("the revoke must not become a message")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(file); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the media file must leave the disk")
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.live(t, msgEvent("f1", ana, ana, t0, foto))
	if m, _ := h.store.GetMessage("f1"); m.Text != nil {
		t.Error("redelivery brought the deleted message back")
	}
}

func TestRemoveMediaFilesNeverLeavesMediaDir(t *testing.T) {
	root := t.TempDir()
	mediaDir := filepath.Join(root, "media")
	outsideDir := filepath.Join(root, "other")
	for _, d := range []string{mediaDir, outsideDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	outside := filepath.Join(outsideDir, "x.jpg")
	if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := removeMediaFiles(domain.MediaFiles{MessageID: "x", Path: outside}, mediaDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Error("a file outside mediaDir was removed")
	}
	inside := filepath.Join(mediaDir, "c", "x.jpg")
	frames := filepath.Join(mediaDir, "c", "x.frames")
	_ = os.MkdirAll(frames, 0o700)
	_ = os.WriteFile(inside, []byte("x"), 0o600)
	if err := removeMediaFiles(domain.MediaFiles{MessageID: "x", Path: inside}, mediaDir); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{inside, frames} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s still there", p)
		}
	}
}

func TestGroupAdminRevokes(t *testing.T) {
	h := newHarness(t, 7)
	_ = h.store.ReplaceGroupParticipants(grupo, []domain.GroupParticipant{
		{GroupJID: grupo, JID: bia, PhoneJID: domain.Ptr(bia)},
		{GroupJID: grupo, JID: caio, PhoneJID: domain.Ptr(caio)},
		{GroupJID: grupo, JID: admin, PhoneJID: domain.Ptr(admin), IsAdmin: true},
	}, time.Now().UnixMilli())
	h.live(t, textEvent("g2", grupo, bia, "spam", t0))
	h.live(t, msgEvent("r2", grupo, caio, t0, changeMessage(waE2E.ProtocolMessage_REVOKE, grupo, "g2", caio, "")))
	if m, _ := h.store.GetMessage("g2"); m.DeletedAt != nil {
		t.Error("caio is not admin")
	}
	h.live(t, msgEvent("r3", grupo, admin, t0, changeMessage(waE2E.ProtocolMessage_REVOKE, grupo, "g2", admin, "")))
	if m, _ := h.store.GetMessage("g2"); m.DeletedAt == nil {
		t.Error("the admin delete must apply")
	}
}

func TestReapplyStoredChanges(t *testing.T) {
	h := newHarness(t, 7)
	base := domain.StoredMessage{ChatJID: ana, SenderJID: domain.Ptr(ana), SenderName: domain.Ptr("Ana"), TS: t0.UnixMilli(), Type: domain.TypeText, MediaState: domain.MediaNone}
	v1, v2 := base, base
	v1.ID, v1.Text = "v1", domain.Ptr("versão 1")
	v2.ID, v2.Text = "v2", domain.Ptr("vai sumir")
	_ = h.store.UpsertMessage(v1, "{}")
	_ = h.store.UpsertMessage(v2, "{}")
	stored := func(id string, kind waE2E.ProtocolMessage_Type, target, text string) {
		raw, err := rawmsg.Marshal(&waWeb.WebMessageInfo{
			Key:              &waCommon.MessageKey{RemoteJID: proto.String(ana), ID: proto.String(id), FromMe: proto.Bool(false)},
			Message:          changeMessage(kind, ana, target, ana, text),
			MessageTimestamp: proto.Uint64(uint64(t0.Add(time.Minute).Unix())),
		})
		if err != nil {
			t.Fatal(err)
		}
		m := base
		m.ID, m.Type, m.TS = id, domain.TypeUnknown, t0.Add(time.Minute).UnixMilli()
		_ = h.store.UpsertMessage(m, raw)
	}
	stored("u1", waE2E.ProtocolMessage_MESSAGE_EDIT, "v1", "versão 2")
	stored("u2", waE2E.ProtocolMessage_REVOKE, "v2", "")
	stored("u3", waE2E.ProtocolMessage_MESSAGE_EDIT, "v3", "só existia na edição")

	n, err := h.c.ReapplyStoredChanges()
	if err != nil || n != 3 {
		t.Fatalf("reapplied %d, %v", n, err)
	}
	if m, _ := h.store.GetMessage("v1"); str(m.Text) != "versão 2" {
		t.Errorf("v1 %q", str(m.Text))
	}
	if m, _ := h.store.GetMessage("v2"); m.DeletedAt == nil {
		t.Error("v2 not deleted")
	}
	if m, _ := h.store.GetMessage("v3"); m == nil || str(m.Text) != "só existia na edição" {
		t.Error("v3 must be created from the edit")
	}
	for _, id := range []string{"u1", "u2", "u3"} {
		if m, _ := h.store.GetMessage(id); m != nil {
			t.Errorf("%s still stored", id)
		}
	}
	if n, _ := h.c.ReapplyStoredChanges(); n != 0 {
		t.Errorf("second boot reapplied %d", n)
	}
}
