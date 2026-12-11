package whatsapp

import (
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// Real history sync messages carry no pushName: WhatsApp sends the names in a separate
// push name list, keyed by phone JID, usually after the messages. Group senders are LIDs.
func TestHistoryPushNamesFillSenderNames(t *testing.T) {
	h := newHarness(t, 7)
	lid := types.NewJID("111111111111111", types.HiddenUserServer)
	pn := types.NewJID("5551999990001", types.DefaultUserServer)
	h.client.lids[lid] = pn
	now := time.Now()

	unnamed := &waHistorySync.HistorySyncMsg{Message: &waWeb.WebMessageInfo{
		Key: &waCommon.MessageKey{RemoteJID: proto.String(grupo), ID: proto.String("g1"),
			FromMe: proto.Bool(false), Participant: proto.String(lid.String())},
		Message:          &waE2E.Message{Conversation: proto.String("oi")},
		MessageTimestamp: proto.Uint64(uint64(now.Add(-time.Hour).Unix())),
	}}
	h.client.emit(historyEvent(conversation(grupo, "Grupo", now, unnamed)))
	if m, _ := h.store.GetMessage("g1"); m == nil || m.SenderName != nil {
		t.Fatalf("precondition: message stored without a name, got %+v", m)
	}

	h.client.emit(&events.HistorySync{Data: &waHistorySync.HistorySync{
		SyncType: waHistorySync.HistorySync_PUSH_NAME.Enum(),
		Pushnames: []*waHistorySync.Pushname{
			{ID: proto.String(pn.String()), Pushname: proto.String("Ana")},
			{ID: proto.String("5551999990002@s.whatsapp.net"), Pushname: proto.String("-")},
		},
	}})

	m, _ := h.store.GetMessage("g1")
	if m == nil || str(m.SenderName) != "Ana" {
		t.Fatalf("sender name not filled from the push name list: %+v", m)
	}
	c := h.store.contacts[lid.String()]
	if c == nil || str(c.PushName) != "Ana" || str(c.PhoneJID) != pn.String() {
		t.Errorf("LID contact must get the name and its phone: %+v", c)
	}
	if _, ok := h.store.contacts["5551999990002@s.whatsapp.net"]; ok {
		t.Error(`the "-" placeholder is not a name`)
	}
}

func TestLivePushNameUpdatesContact(t *testing.T) {
	h := newHarness(t, 7)
	lid := types.NewJID("222222222222222", types.HiddenUserServer)
	pn := types.NewJID("5551999990003", types.DefaultUserServer)
	h.client.emit(&events.PushName{JID: lid, JIDAlt: pn, NewPushName: "Bruno"})
	if c := h.store.contacts[pn.String()]; c == nil || str(c.PushName) != "Bruno" {
		t.Errorf("phone contact: %+v", c)
	}
	if c := h.store.contacts[lid.String()]; c == nil || str(c.PushName) != "Bruno" || str(c.PhoneJID) != pn.String() {
		t.Errorf("LID contact: %+v", c)
	}
}

// Names whatsmeow stored before this version handled the push name list are copied on
// connect, and the messages already stored without a name get one.
func TestConnectSyncsContactNamesFromSessionStore(t *testing.T) {
	h := newHarness(t, 7)
	lid := types.NewJID("333333333333333", types.HiddenUserServer)
	pn := types.NewJID("5551999990004", types.DefaultUserServer)
	h.client.lids[lid] = pn
	h.client.names = map[types.JID]string{pn: "Carla", types.NewJID("5551999990005", types.DefaultUserServer): "-"}
	now := time.Now()
	h.client.emit(historyEvent(conversation(grupo, "Grupo", now, &waHistorySync.HistorySyncMsg{Message: &waWeb.WebMessageInfo{
		Key: &waCommon.MessageKey{RemoteJID: proto.String(grupo), ID: proto.String("g2"),
			FromMe: proto.Bool(false), Participant: proto.String(lid.String())},
		Message:          &waE2E.Message{Conversation: proto.String("oi")},
		MessageTimestamp: proto.Uint64(uint64(now.Add(-time.Hour).Unix())),
	}})))

	h.client.emit(&connectedEvent)
	waitFor(t, "sender name from the session store", func() bool {
		m, _ := h.store.GetMessage("g2")
		return m != nil && str(m.SenderName) == "Carla"
	})
}

// A direct chat is stored under the LID whenever the phone's LID is known, and chats split
// before that are merged on connect.
func TestDirectChatsKeyedByLID(t *testing.T) {
	h := newHarness(t, 7)
	lid := types.NewJID("444444444444444", types.HiddenUserServer)
	pn, _ := types.ParseJID(ana)
	now := time.Now()

	// Before the LID is known, the history lands under the phone.
	h.client.emit(historyEvent(conversation(ana, "Ana", now, historyMsg("p1", ana, "antes", now.Add(-time.Hour), false))))
	if m, _ := h.store.GetMessage("p1"); m == nil || m.ChatJID != ana {
		t.Fatalf("precondition: %+v", m)
	}

	h.client.lids[lid] = pn
	h.live(t, textEvent("p2", ana, ana, "depois", now))
	if m, _ := h.store.GetMessage("p2"); m == nil || m.ChatJID != lid.String() {
		t.Fatalf("live message by phone must be stored under the LID: %+v", m)
	}

	h.client.emit(&connectedEvent)
	waitFor(t, "split chat merged", func() bool {
		m, _ := h.store.GetMessage("p1")
		return m != nil && m.ChatJID == lid.String()
	})
	if _, ok := h.store.chats[ana]; ok {
		t.Error("the phone chat must be gone after the merge")
	}
	if c := h.store.contacts[lid.String()]; c == nil || str(c.PhoneJID) != ana {
		t.Errorf("LID contact must keep the phone: %+v", c)
	}
}
