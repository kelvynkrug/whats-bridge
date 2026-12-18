package whatsapp

import (
	"testing"
	"time"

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
