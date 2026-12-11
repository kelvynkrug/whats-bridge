package store

import (
	"testing"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

func TestFillMissingSenderNames(t *testing.T) {
	s := openTest(t)
	const (
		group = "120363000000000001@g.us"
		lid   = "111111111111111@lid"
		pn    = "5511999990001@s.whatsapp.net"
		other = "5511999990002@s.whatsapp.net"
		bare  = "5511999990003@s.whatsapp.net"
	)
	msg := func(id, sender string, name *string) domain.StoredMessage {
		return domain.StoredMessage{ID: id, ChatJID: group, SenderJID: domain.Ptr(sender), SenderName: name,
			TS: 1000, Type: domain.TypeText, Text: domain.Ptr("x"), MediaState: domain.MediaNone}
	}
	for _, m := range []domain.StoredMessage{
		msg("by-lid", lid, nil),
		msg("by-pn", other, nil),
		msg("named", other, domain.Ptr("Kept")),
		msg("unknown", bare, nil),
	} {
		if err := s.UpsertMessage(m, ""); err != nil {
			t.Fatal(err)
		}
	}
	// The LID contact only knows its phone; the name came keyed by the phone JID.
	ok(t, s.UpsertContact(domain.ContactRecord{JID: lid, PhoneJID: domain.Ptr(pn)}))
	ok(t, s.UpsertContact(domain.ContactRecord{JID: pn, PushName: domain.Ptr("Ana")}))
	ok(t, s.UpsertContact(domain.ContactRecord{JID: other, PushName: domain.Ptr("Bruno")}))

	n, err := s.FillMissingSenderNames()
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("filled %d, want 2", n)
	}
	want := map[string]string{"by-lid": "Ana", "by-pn": "Bruno", "named": "Kept"}
	for id, name := range want {
		m, err := s.GetMessage(id)
		if err != nil || m == nil || m.SenderName == nil || *m.SenderName != name {
			t.Errorf("%s: sender name %v, want %s", id, m, name)
		}
	}
	if m, _ := s.GetMessage("unknown"); m.SenderName != nil {
		t.Errorf("unknown sender got a name: %s", *m.SenderName)
	}
}

// A name synced to both rows of a person (phone and LID) is one candidate, not two: the
// gate would refuse every send to them as ambiguous.
func TestResolveContactCollapsesLIDAndPhoneByName(t *testing.T) {
	s := openTest(t)
	const (
		lid = "111111111111111@lid"
		pn  = "5511999990001@s.whatsapp.net"
	)
	ok(t, s.UpsertContact(domain.ContactRecord{JID: pn, PushName: domain.Ptr("Tau")}))
	ok(t, s.UpsertContact(domain.ContactRecord{JID: lid, PushName: domain.Ptr("Tau"), PhoneJID: domain.Ptr(pn)}))
	for _, q := range []string{"Tau", "ta"} {
		got, err := s.ResolveContact(q)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].JID != pn {
			t.Errorf("%q: got %+v, want only the phone JID", q, got)
		}
	}
}

func TestMergeChat(t *testing.T) {
	s := openTest(t)
	const (
		pn  = "5511999990001@s.whatsapp.net"
		lid = "111111111111111@lid"
	)
	msg := func(id, chat string, ts int64) domain.StoredMessage {
		return domain.StoredMessage{ID: id, ChatJID: chat, SenderJID: domain.Ptr(chat), TS: ts,
			Type: domain.TypeText, Text: domain.Ptr("contrato " + id), MediaState: domain.MediaNone}
	}
	ok(t, s.UpsertMessage(msg("old", pn, 1000), ""))
	ok(t, s.UpsertMessage(msg("new", lid, 2000), ""))
	ok(t, s.UpsertChat(domain.ChatSummary{JID: pn, Name: domain.Ptr("Tau"), LastMessageAt: domain.Ptr(int64(1000)), UnreadCount: 2}))
	ok(t, s.UpsertChat(domain.ChatSummary{JID: lid, LastMessageAt: domain.Ptr(int64(2000)), UnreadCount: 1}))

	phones, err := s.ListDirectPhoneChats()
	if err != nil || len(phones) != 1 || phones[0] != pn {
		t.Fatalf("phone chats: %v %v", phones, err)
	}
	moved, err := s.MergeChat(pn, lid)
	if err != nil || moved != 1 {
		t.Fatalf("moved %d, %v", moved, err)
	}
	msgs, err := s.ListMessages(lid, 10, nil)
	if err != nil || len(msgs) != 2 {
		t.Fatalf("merged chat has %d messages, %v", len(msgs), err)
	}
	chats, err := s.ListChats(10, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(chats) != 1 || chats[0].JID != lid || str(chats[0].Name) != "Tau" || chats[0].UnreadCount != 3 || *chats[0].LastMessageAt != 2000 {
		t.Errorf("merged chat row: %+v", chats)
	}
	hits, err := s.SearchMessages(SearchMessagesOptions{Query: "contrato", ChatJID: domain.Ptr(lid), Limit: 10})
	if err != nil || len(hits) != 2 {
		t.Errorf("search in the merged chat: %d hits, %v", len(hits), err)
	}
	if n, err := s.MergeChat(lid, lid); err != nil || n != 0 {
		t.Errorf("self merge: %d %v", n, err)
	}
}
