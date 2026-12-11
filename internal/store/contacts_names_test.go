package store

import (
	"reflect"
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

// The owner calls a contact by the name saved in the address book, which is often not the
// name the contact chose for their own profile.
func TestResolveContactBySavedName(t *testing.T) {
	s := openTest(t)
	const gonzalo = "5551912340001@s.whatsapp.net"
	const marta = "5551912340002@s.whatsapp.net"
	ok(t, s.UpsertContact(domain.ContactRecord{JID: gonzalo, PushName: domain.Ptr("G."), SavedName: domain.Ptr("Gonzalo Trabalho")}))
	ok(t, s.UpsertContact(domain.ContactRecord{JID: marta, SavedName: domain.Ptr("Dona Marta")}))
	ok(t, s.UpsertContact(domain.ContactRecord{JID: "5551912340003@s.whatsapp.net", PushName: domain.Ptr("Outra Pessoa"), SavedName: domain.Ptr("")}))

	ms := must(s.ResolveContact("gonzalo"))
	if len(ms) != 1 || ms[0].JID != gonzalo || ms[0].Reason != domain.ReasonPartialName || str(ms[0].Name) != "Gonzalo Trabalho" {
		t.Fatalf("by saved name: %+v", ms)
	}
	ms = must(s.ResolveContact("Dona Marta"))
	if len(ms) != 1 || ms[0].JID != marta || ms[0].Reason != domain.ReasonExactName || ms[0].Score != 0.9 {
		t.Fatalf("exact saved name: %+v", ms)
	}
	// The push name still finds the contact.
	ms = must(s.ResolveContact("G."))
	if len(ms) != 1 || ms[0].JID != gonzalo || ms[0].Reason != domain.ReasonExactName {
		t.Fatalf("by push name: %+v", ms)
	}
	// An exact push name beats a partial saved one: the best of the two names counts.
	const paula = "5551912340005@s.whatsapp.net"
	ok(t, s.UpsertContact(domain.ContactRecord{JID: paula, PushName: domain.Ptr("Paula"), SavedName: domain.Ptr("Paula Academia")}))
	ms = must(s.ResolveContact("paula"))
	if len(ms) != 1 || ms[0].Reason != domain.ReasonExactName || ms[0].Score != 0.9 || str(ms[0].Name) != "Paula Academia" {
		t.Fatalf("exact push over partial saved: %+v", ms)
	}
	// An upsert with only a saved name keeps the push name already stored.
	ok(t, s.UpsertContact(domain.ContactRecord{JID: paula, SavedName: domain.Ptr("Paula Pilates")}))
	if ms = must(s.ResolveContact("paula")); len(ms) != 1 || ms[0].Reason != domain.ReasonExactName || str(ms[0].Name) != "Paula Pilates" {
		t.Fatalf("push name lost on upsert: %+v", ms)
	}
	// An empty saved name is not a name: the push name is shown.
	ms = must(s.ResolveContact("outra"))
	if len(ms) != 1 || str(ms[0].Name) != "Outra Pessoa" {
		t.Fatalf("blank saved name: %+v", ms)
	}

	// An upsert without a saved name (a message arriving) keeps the one already stored.
	ok(t, s.UpsertContact(domain.ContactRecord{JID: gonzalo, PushName: domain.Ptr("Gon")}))
	if ms = must(s.ResolveContact("gonzalo trabalho")); len(ms) != 1 || ms[0].JID != gonzalo {
		t.Fatalf("saved name lost on upsert: %+v", ms)
	}
}

// The same person saved once shows up by phone and by LID: still one match.
func TestResolveContactBySavedNameCollapsesLIDAndPhone(t *testing.T) {
	s := openTest(t)
	const phoneJID = "5551912340004@s.whatsapp.net"
	const lid = "987654321098765@lid"
	ok(t, s.UpsertContact(domain.ContactRecord{JID: phoneJID, SavedName: domain.Ptr("Gonzalo")}))
	ok(t, s.UpsertContact(domain.ContactRecord{JID: lid, SavedName: domain.Ptr("Gonzalo"), PhoneJID: domain.Ptr(phoneJID)}))
	ms := must(s.ResolveContact("Gonzalo"))
	if len(ms) != 1 || ms[0].JID != phoneJID {
		t.Fatalf("got %+v", ms)
	}
}

// A contact removed from the address book stops resolving by the saved name, and keeps
// the rest: push name, alias and dates.
func TestSavedNamesAreClearedAndReconciled(t *testing.T) {
	s := openTest(t)
	const a = "5551912340006@s.whatsapp.net"
	const b = "5551912340007@s.whatsapp.net"
	const c = "5551912340008@s.whatsapp.net"
	ok(t, s.UpsertContact(domain.ContactRecord{JID: a, PushName: domain.Ptr("Beto"), SavedName: domain.Ptr("Gonzalo Antigo")}))
	ok(t, s.UpsertContact(domain.ContactRecord{JID: b, SavedName: domain.Ptr("Gonzalo Novo")}))
	ok(t, s.UpsertContact(domain.ContactRecord{JID: c, SavedName: domain.Ptr("Gonzalo Vizinho")}))

	ok(t, s.ClearSavedName(a, "5551900000000@s.whatsapp.net"))
	if got := sorted(jids(must(s.ResolveContact("gonzalo")))); !reflect.DeepEqual(got, sorted([]string{b, c})) {
		t.Fatalf("after clear: %v", got)
	}
	if ms := must(s.ResolveContact("beto")); len(ms) != 1 || str(ms[0].Name) != "Beto" {
		t.Fatalf("push name must stay: %+v", ms)
	}

	// The LID row of a kept phone stays, even when the LID itself is not listed.
	const lid = "787654321098765@lid"
	ok(t, s.UpsertContact(domain.ContactRecord{JID: lid, SavedName: domain.Ptr("Gonzalo Novo"), PhoneJID: domain.Ptr(b)}))
	if n := must(s.KeepSavedNames([]string{b})); n != 1 {
		t.Fatalf("cleared %d", n)
	}
	if name := must(s.GetChatName(lid)); str(name) != "Gonzalo Novo" {
		t.Fatalf("LID of a kept phone lost the name: %q", str(name))
	}
	if got := jids(must(s.ResolveContact("gonzalo"))); !reflect.DeepEqual(got, []string{b}) {
		t.Fatalf("after reconcile: %v", got)
	}
}

// Chat lists, search hits and group members show the saved name when a contact has no
// push name, like the resolver does; a group name still wins for a group chat.
func TestSavedNameShowsWhereThePushNameDid(t *testing.T) {
	s := openTest(t)
	const marta = "5551912340009@s.whatsapp.net"
	const group = "120363000000000009@g.us"
	ok(t, s.UpsertContacts([]domain.ContactRecord{
		{JID: marta, SavedName: domain.Ptr("Dona Marta")},
		{JID: "5551912340010@s.whatsapp.net", PushName: domain.Ptr("Caio"), SavedName: domain.Ptr("")},
	}))
	ok(t, s.UpsertChat(domain.ChatSummary{JID: marta, LastMessageAt: domain.Ptr[int64](10)}))
	if name := must(s.GetChatName(marta)); str(name) != "Dona Marta" {
		t.Fatalf("chat name %q", str(name))
	}
	if name := must(s.GetChatName("5551912340010@s.whatsapp.net")); str(name) != "Caio" {
		t.Fatalf("a blank saved name must fall back to the push name, got %q", str(name))
	}
	chats := must(s.ListChats(10, false))
	if len(chats) != 1 || str(chats[0].Name) != "Dona Marta" {
		t.Fatalf("chats %+v", chats)
	}

	ok(t, s.ReplaceGroupParticipants(group, []domain.GroupParticipant{{JID: marta}}, 1))
	members := must(s.ListGroupMembers(group))
	if len(members) != 1 || str(members[0].Name) != "Dona Marta" {
		t.Fatalf("members %+v", members)
	}
	found := must(s.ResolveGroupParticipant(group, "marta"))
	if len(found) != 1 || found[0].JID != marta {
		t.Fatalf("participant by saved name: %+v", found)
	}
}

// The LID row and the phone row of one person may carry different names: the phone stays,
// with the better of the two matches.
func TestResolveKeepsTheBetterMatchOfPhoneAndLID(t *testing.T) {
	s := openTest(t)
	const phoneJID = "5551912340011@s.whatsapp.net"
	const lid = "887654321098765@lid"
	ok(t, s.UpsertContact(domain.ContactRecord{JID: phoneJID, SavedName: domain.Ptr("Gonzalo Trabalho")}))
	ok(t, s.UpsertContact(domain.ContactRecord{JID: lid, PushName: domain.Ptr("Gonzalo"), PhoneJID: domain.Ptr(phoneJID)}))
	ms := must(s.ResolveContact("gonzalo"))
	if len(ms) != 1 || ms[0].JID != phoneJID || ms[0].Score != 0.9 || ms[0].Reason != domain.ReasonExactName {
		t.Fatalf("got %+v", ms)
	}
}
