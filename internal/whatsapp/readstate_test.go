package whatsapp

import (
	"context"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waSyncAction"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func ownReceipt(chat types.JID, fromMe bool, kind types.ReceiptType, at time.Time) *events.Receipt {
	return &events.Receipt{
		MessageSource: types.MessageSource{Chat: chat, IsFromMe: fromMe},
		MessageIDs:    []types.MessageID{"r1"},
		Timestamp:     at,
		Type:          kind,
	}
}

// Reading a chat on the phone or on WhatsApp Web zeroes the local counter, with read
// receipts on or off. Someone else reading our messages, or a delivery receipt, does not.
func TestReadOnAnotherDeviceClearsUnread(t *testing.T) {
	chat := types.NewJID("5551999998888", types.DefaultUserServer)
	now := time.Now()
	later := now.Add(time.Minute)
	cases := []struct {
		name   string
		evt    *events.Receipt
		unread int
	}{
		{"read", ownReceipt(chat, true, types.ReceiptTypeRead, later), 0},
		{"read with receipts off", ownReceipt(chat, true, types.ReceiptTypeReadSelf, later), 0},
		{"someone else read", ownReceipt(chat, false, types.ReceiptTypeRead, later), 2},
		{"delivered", ownReceipt(chat, true, types.ReceiptTypeDelivered, later), 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, 7)
			h.live(t, textEvent("m1", ana, ana, "oi", now))
			h.live(t, textEvent("m2", ana, ana, "tudo bem?", now.Add(time.Second)))
			h.client.emit(tc.evt)
			if got := h.store.chat(ana).UnreadCount; got != tc.unread {
				t.Errorf("unread %d, want %d", got, tc.unread)
			}
		})
	}
}

// What arrived after the read stays unread, and a late read never raises the counter.
func TestReadKeepsWhatArrivedAfterIt(t *testing.T) {
	h := newHarness(t, 7)
	chat := types.NewJID("5551999998888", types.DefaultUserServer)
	now := time.Now()
	h.live(t, textEvent("a1", ana, ana, "antes", now))
	h.live(t, textEvent("a2", ana, ana, "depois", now.Add(2*time.Second)))
	h.live(t, textEvent("a3", ana, ana, "depois também", now.Add(3*time.Second)))
	h.client.emit(ownReceipt(chat, true, types.ReceiptTypeRead, now.Add(time.Second)))
	if got := h.store.chat(ana).UnreadCount; got != 2 {
		t.Fatalf("unread %d, want 2", got)
	}
	h.client.emit(ownReceipt(chat, true, types.ReceiptTypeRead, now.Add(5*time.Second)))
	h.client.emit(ownReceipt(chat, true, types.ReceiptTypeRead, now.Add(-time.Minute)))
	if got := h.store.chat(ana).UnreadCount; got != 0 {
		t.Errorf("a late read raised the counter to %d", got)
	}
}

// A receipt addresses the chat by phone while the chat is stored by LID: the canonical key
// is the one read.
func TestReadReceiptByPhoneClearsTheLIDChat(t *testing.T) {
	h := newHarness(t, 7)
	lid := types.NewJID("777777777777777", types.HiddenUserServer)
	pn := types.NewJID("5551999990012", types.DefaultUserServer)
	h.client.lids[lid] = pn
	now := time.Now()
	h.live(t, textEvent("l1", lid.String(), lid.String(), "oi", now))
	h.client.emit(ownReceipt(pn, true, types.ReceiptTypeRead, now.Add(time.Second)))
	if got := h.store.chat(lid.String()).UnreadCount; got != 0 {
		t.Errorf("unread %d, want 0", got)
	}
}

// Marking a chat as read or unread from the chat list of another device. A read replayed
// by a full sync covers only the messages up to its last message.
func TestMarkChatAsReadFromAnotherDevice(t *testing.T) {
	h := newHarness(t, 7)
	chat := types.NewJID("5551999998888", types.DefaultUserServer)
	now := time.Now().Truncate(time.Second)
	h.live(t, textEvent("k1", ana, ana, "oi", now))
	h.live(t, textEvent("k2", ana, ana, "chegou depois", now.Add(10*time.Second)))
	mark := func(read bool, last time.Time) {
		h.client.emit(&events.MarkChatAsRead{JID: chat, Timestamp: now.Add(time.Hour), Action: &waSyncAction.MarkChatAsReadAction{
			Read:         proto.Bool(read),
			MessageRange: &waSyncAction.SyncActionMessageRange{LastMessageTimestamp: proto.Int64(last.Unix())},
		}})
	}
	mark(true, now)
	if got := h.store.chat(ana).UnreadCount; got != 1 {
		t.Fatalf("after a read up to the first message: %d", got)
	}
	mark(true, now.Add(10*time.Second))
	if got := h.store.chat(ana).UnreadCount; got != 0 {
		t.Fatalf("after read: %d", got)
	}
	mark(false, now)
	if got := h.store.chat(ana).UnreadCount; got != 1 {
		t.Fatalf("after unread: %d", got)
	}
}

// The phone keeps a read chat as read when a reaction, a vote or a notice arrives, and never
// sends a receipt for it. A business template is a real message, even with an unknown type.
func TestOnlyRealMessagesMakeAChatUnread(t *testing.T) {
	now := time.Now()
	key := &waCommon.MessageKey{ID: proto.String("m1")}
	cases := []struct {
		name   string
		msg    *waE2E.Message
		unread int
	}{
		{"text", &waE2E.Message{Conversation: proto.String("oi")}, 1},
		{"template", &waE2E.Message{TemplateMessage: &waE2E.TemplateMessage{}}, 1},
		{"group invite", &waE2E.Message{GroupInviteMessage: &waE2E.GroupInviteMessage{}}, 1},
		{"reaction", &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{Key: key, Text: proto.String("👍")}}, 0},
		{"encrypted reaction", &waE2E.Message{EncReactionMessage: &waE2E.EncReactionMessage{}}, 0},
		{"vote", &waE2E.Message{PollUpdateMessage: &waE2E.PollUpdateMessage{}}, 0},
		{"new poll option", &waE2E.Message{PollAddOptionMessage: &waE2E.PollAddOptionMessage{}}, 0},
		{"comment", &waE2E.Message{CommentMessage: &waE2E.CommentMessage{}}, 0},
		{"encrypted comment", &waE2E.Message{EncCommentMessage: &waE2E.EncCommentMessage{}}, 0},
		{"event answer", &waE2E.Message{EncEventResponseMessage: &waE2E.EncEventResponseMessage{}}, 0},
		{"encrypted edit", &waE2E.Message{SecretEncryptedMessage: &waE2E.SecretEncryptedMessage{}}, 0},
		{"pin", &waE2E.Message{PinInChatMessage: &waE2E.PinInChatMessage{}}, 0},
		{"keep", &waE2E.Message{KeepInChatMessage: &waE2E.KeepInChatMessage{}}, 0},
		{"history notice", &waE2E.Message{MessageHistoryNotice: &waE2E.MessageHistoryNotice{}}, 0},
		{"history bundle", &waE2E.Message{MessageHistoryBundle: &waE2E.MessageHistoryBundle{}}, 0},
		{"member label", &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{Type: waE2E.ProtocolMessage_GROUP_MEMBER_LABEL_CHANGE.Enum()}}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, 7)
			h.live(t, msgEvent("x1", ana, ana, now, tc.msg))
			if got := h.store.chat(ana).UnreadCount; got != tc.unread {
				t.Errorf("unread %d, want %d", got, tc.unread)
			}
		})
	}
}

// The receipt sent to WhatsApp is for the last real message, or the phone would keep the
// chat unread.
func TestMarkReadSkipsReactionsAndNotices(t *testing.T) {
	h := newHarness(t, 7)
	now := time.Now()
	read := func() string {
		t.Helper()
		h.client.reset()
		if err := h.c.MarkRead(context.Background(), ana); err != nil {
			t.Fatal(err)
		}
		if h.store.chat(ana).UnreadCount != 0 {
			t.Error("the chat stayed unread here")
		}
		return strings.Join(h.client.Calls(), "|")
	}
	silent := func(id string, at time.Duration) {
		h.live(t, msgEvent(id+"r", ana, ana, now.Add(at), &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{Text: proto.String("👍")}}))
		h.live(t, msgEvent(id+"v", ana, ana, now.Add(at), &waE2E.Message{PollUpdateMessage: &waE2E.PollUpdateMessage{}}))
	}
	silent("s1", 0)
	if got := read(); got != "" {
		t.Errorf("nothing to read, but sent %s", got)
	}
	h.live(t, textEvent("t1", ana, ana, "oi", now.Add(time.Second)))
	silent("s2", 2*time.Second)
	if got := read(); !strings.HasPrefix(got, "read t1 ") {
		t.Errorf("sent %s", got)
	}
	h.live(t, msgEvent("t2", ana, ana, now.Add(3*time.Second), &waE2E.Message{TemplateMessage: &waE2E.TemplateMessage{}}))
	silent("s3", 4*time.Second)
	if got := read(); !strings.HasPrefix(got, "read t2 ") {
		t.Errorf("a template is a real message; sent %s", got)
	}
}
