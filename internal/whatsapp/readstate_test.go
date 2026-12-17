package whatsapp

import (
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waSyncAction"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func ownReceipt(chat types.JID, fromMe bool, kind types.ReceiptType) *events.Receipt {
	return &events.Receipt{
		MessageSource: types.MessageSource{Chat: chat, IsFromMe: fromMe},
		MessageIDs:    []types.MessageID{"r1"},
		Type:          kind,
	}
}

// Reading a chat on the phone or on WhatsApp Web zeroes the local counter, with read
// receipts on or off. Someone else reading our messages, or a delivery receipt, does not.
func TestReadOnAnotherDeviceClearsUnread(t *testing.T) {
	chat := types.NewJID("5551999998888", types.DefaultUserServer)
	cases := []struct {
		name   string
		evt    *events.Receipt
		unread int
	}{
		{"read", ownReceipt(chat, true, types.ReceiptTypeRead), 0},
		{"read with receipts off", ownReceipt(chat, true, types.ReceiptTypeReadSelf), 0},
		{"someone else read", ownReceipt(chat, false, types.ReceiptTypeRead), 2},
		{"delivered", ownReceipt(chat, true, types.ReceiptTypeDelivered), 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, 7)
			now := time.Now()
			h.live(t, textEvent("m1", ana, ana, "oi", now))
			h.live(t, textEvent("m2", ana, ana, "tudo bem?", now.Add(time.Second)))
			h.client.emit(tc.evt)
			if got := h.store.chat(ana).UnreadCount; got != tc.unread {
				t.Errorf("unread %d, want %d", got, tc.unread)
			}
		})
	}
}

// A receipt addresses the chat by LID while the chat may be stored by the phone, or the
// other way round: the canonical key is the one cleared.
func TestReadReceiptByPhoneClearsTheLIDChat(t *testing.T) {
	h := newHarness(t, 7)
	lid := types.NewJID("777777777777777", types.HiddenUserServer)
	pn := types.NewJID("5551999990012", types.DefaultUserServer)
	h.client.lids[lid] = pn
	h.live(t, textEvent("l1", lid.String(), lid.String(), "oi", time.Now()))
	h.client.emit(ownReceipt(pn, true, types.ReceiptTypeRead))
	if got := h.store.chat(lid.String()).UnreadCount; got != 0 {
		t.Errorf("unread %d, want 0", got)
	}
}

// Marking a chat as read or unread from the chat list of another device.
func TestMarkChatAsReadFromAnotherDevice(t *testing.T) {
	h := newHarness(t, 7)
	chat := types.NewJID("5551999998888", types.DefaultUserServer)
	h.live(t, textEvent("k1", ana, ana, "oi", time.Now()))
	mark := func(read bool) {
		h.client.emit(&events.MarkChatAsRead{JID: chat, Action: &waSyncAction.MarkChatAsReadAction{Read: proto.Bool(read)}})
	}
	mark(true)
	if got := h.store.chat(ana).UnreadCount; got != 0 {
		t.Fatalf("after read: %d", got)
	}
	mark(false)
	if got := h.store.chat(ana).UnreadCount; got != 1 {
		t.Fatalf("after unread: %d", got)
	}
}
