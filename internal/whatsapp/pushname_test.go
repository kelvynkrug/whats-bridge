package whatsapp

import (
	"testing"
	"time"

	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waSyncAction"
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

// The name the owner saved in the address book comes from the session store on connect,
// for the phone and for its LID, next to the push name and without replacing it.
func TestConnectSyncsSavedNamesFromSessionStore(t *testing.T) {
	h := newHarness(t, 7)
	lid := types.NewJID("555555555555555", types.HiddenUserServer)
	pn := types.NewJID("5551999990006", types.DefaultUserServer)
	onlySaved := types.NewJID("5551999990007", types.DefaultUserServer)
	h.client.lids[lid] = pn
	h.client.names = map[types.JID]string{pn: "G."}
	h.client.savedNames = map[types.JID]string{pn: "Gonzalo Trabalho", onlySaved: "Dona Marta"}

	h.client.emit(&connectedEvent)
	waitFor(t, "saved names from the session store", func() bool {
		h.store.mu.Lock()
		defer h.store.mu.Unlock()
		c := h.store.contacts[onlySaved.String()]
		l := h.store.contacts[lid.String()]
		return c != nil && l != nil && str(l.SavedName) != ""
	})
	h.store.mu.Lock()
	defer h.store.mu.Unlock()
	if c := h.store.contacts[pn.String()]; str(c.SavedName) != "Gonzalo Trabalho" || str(c.PushName) != "G." {
		t.Errorf("phone contact: %+v", c)
	}
	if c := h.store.contacts[lid.String()]; str(c.SavedName) != "Gonzalo Trabalho" || str(c.PhoneJID) != pn.String() {
		t.Errorf("LID contact: %+v", c)
	}
	if c := h.store.contacts[onlySaved.String()]; str(c.SavedName) != "Dona Marta" || c.PushName != nil {
		t.Errorf("contact with only a saved name: %+v", c)
	}
}

// Saving or renaming a contact on the phone reaches the store live. A removal keeps the
// last name.
func TestAddressBookChangeUpdatesSavedName(t *testing.T) {
	h := newHarness(t, 7)
	pn := types.NewJID("5551999990008", types.DefaultUserServer)
	h.client.emit(&events.Contact{JID: pn, Action: &waSyncAction.ContactAction{FullName: proto.String("  Gonzalo Padel ")}})
	if c := h.store.contacts[pn.String()]; c == nil || str(c.SavedName) != "Gonzalo Padel" {
		t.Fatalf("saved name: %+v", c)
	}
	h.client.emit(&events.Contact{JID: pn, Action: &waSyncAction.ContactAction{FirstName: proto.String("Gonza")}})
	if c := h.store.contacts[pn.String()]; str(c.SavedName) != "Gonza" {
		t.Errorf("first name alone: %+v", c)
	}
	h.client.emit(&events.Contact{JID: pn})
	if c := h.store.contacts[pn.String()]; c.SavedName != nil {
		t.Errorf("a removed contact must lose the saved name: %+v", c)
	}
}

// An address book entry carries both addresses: the name goes to the phone and to the LID
// even when the session store does not know the pair yet, and a removal clears both.
func TestAddressBookChangeReachesBothAddresses(t *testing.T) {
	h := newHarness(t, 7)
	lid := types.NewJID("666666666666666", types.HiddenUserServer)
	pn := types.NewJID("5551999990009", types.DefaultUserServer)
	h.client.emit(&events.Contact{JID: lid, Action: &waSyncAction.ContactAction{
		FullName: proto.String("Gonzalo"), PnJID: proto.String(pn.String())}})
	if c := h.store.contacts[pn.String()]; c == nil || str(c.SavedName) != "Gonzalo" {
		t.Fatalf("phone contact: %+v", c)
	}
	if c := h.store.contacts[lid.String()]; c == nil || str(c.SavedName) != "Gonzalo" || str(c.PhoneJID) != pn.String() {
		t.Fatalf("LID contact: %+v", c)
	}
	h.client.lids[lid] = pn
	h.client.emit(&events.Contact{JID: pn})
	if p, l := h.store.contacts[pn.String()], h.store.contacts[lid.String()]; p.SavedName != nil || l.SavedName != nil {
		t.Errorf("removal must clear both: %+v %+v", p, l)
	}
}

// On a fresh pairing the address book reaches the session store after the connection is
// open and without Contact events: the end of that sync copies the names. A contact that
// is no longer there was removed while the daemon was away, and loses the saved name.
func TestAddressBookFullSyncCopiesAndReconcilesSavedNames(t *testing.T) {
	h := newHarness(t, 7)
	pn := types.NewJID("5551999990010", types.DefaultUserServer)
	gone := types.NewJID("5551999990011", types.DefaultUserServer)
	h.client.emit(&events.Contact{JID: gone, Action: &waSyncAction.ContactAction{FullName: proto.String("Numero Antigo")}})
	h.client.names = map[types.JID]string{gone: "Fulano"}
	h.client.savedNames = map[types.JID]string{pn: "Gonzalo"}

	h.client.emit(&events.AppStateSyncComplete{Name: appstate.WAPatchRegular})
	h.client.emit(&events.AppStateSyncComplete{Name: appstate.WAPatchCriticalUnblockLow})
	waitFor(t, "saved names after the full sync", func() bool {
		h.store.mu.Lock()
		defer h.store.mu.Unlock()
		c, g := h.store.contacts[pn.String()], h.store.contacts[gone.String()]
		return c != nil && str(c.SavedName) == "Gonzalo" && g.SavedName == nil
	})
	h.store.mu.Lock()
	defer h.store.mu.Unlock()
	if g := h.store.contacts[gone.String()]; str(g.PushName) != "Fulano" {
		t.Errorf("the push name of a removed contact stays: %+v", g)
	}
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

// A device paired again connects before the address book arrives: a session without any
// saved name says nothing about removals, and the names already stored stay.
func TestConnectWithoutAddressBookKeepsSavedNames(t *testing.T) {
	h := newHarness(t, 7)
	pn := types.NewJID("5551999990012", types.DefaultUserServer)
	other := types.NewJID("5551999990013", types.DefaultUserServer)
	h.client.emit(&events.Contact{JID: pn, Action: &waSyncAction.ContactAction{FullName: proto.String("Gonzalo")}})
	h.client.names = map[types.JID]string{other: "Fulano"}

	h.client.emit(&connectedEvent)
	waitFor(t, "push names from the session store", func() bool {
		h.store.mu.Lock()
		defer h.store.mu.Unlock()
		c := h.store.contacts[other.String()]
		return c != nil && str(c.PushName) == "Fulano"
	})
	h.store.mu.Lock()
	defer h.store.mu.Unlock()
	if c := h.store.contacts[pn.String()]; str(c.SavedName) != "Gonzalo" {
		t.Errorf("saved name lost: %+v", c)
	}
}
