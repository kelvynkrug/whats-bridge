package store

import (
	"strings"
	"testing"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

func labelNames(l domain.Labels) string {
	var out []string
	for _, x := range l.Labels {
		out = append(out, x.ID+":"+x.Name)
	}
	return strings.Join(out, " ")
}

func TestLabels(t *testing.T) {
	s := openTest(t)
	if l := must(s.Labels()); l.Synced || l.Labels == nil || len(l.Labels) != 0 {
		t.Fatalf("empty database: %+v", l)
	}
	ok(t, s.SaveLabel(domain.Label{ID: "2", Name: "proposta"}, false))
	ok(t, s.SaveLabel(domain.Label{ID: "1", Name: "Novo"}, false))
	ok(t, s.SaveLabel(domain.Label{ID: "3", Name: "Velho"}, false))
	ok(t, s.SaveLabel(domain.Label{ID: "3", Name: "Velho"}, true))
	ok(t, s.SaveLabel(domain.Label{ID: "2", Name: "Proposta"}, false))
	l := must(s.Labels())
	if got := labelNames(l); got != "1:Novo 2:Proposta" {
		t.Fatalf("labels %q", got)
	}
	if f := l.Find("  nOVO "); f == nil || f.ID != "1" {
		t.Errorf("found %v", f)
	}
	if f := l.Find("Velho"); f != nil {
		t.Errorf("found a deleted label: %v", f)
	}
}

func TestReplaceAppState(t *testing.T) {
	s := openTest(t)
	now := time.UnixMilli(1000)
	s.now = func() time.Time { return now }
	const old, fresh = "1@lid", "2@lid"
	mark := func(jid string, kind domain.MarkKind, label string, value int64) domain.ChatMark {
		return domain.ChatMark{ChatJID: jid, Kind: kind, LabelID: label, Value: value, SetAt: 10}
	}
	ok(t, s.SaveLabel(domain.Label{ID: "1", Name: "Sumiu"}, false))
	ok(t, s.SaveChatMarks(mark(old, domain.MarkLabel, "1", 1), mark(old, domain.MarkPinned, "", 1)))

	// The read starts at 2000, and the phone changes something before it ends.
	now = time.UnixMilli(3000)
	ok(t, s.SaveLabel(domain.Label{ID: "3", Name: "Agora"}, false))
	ok(t, s.SaveChatMarks(mark(fresh, domain.MarkLabel, "2", 0)))
	now = time.UnixMilli(4000)
	ok(t, s.ReplaceAppState(AppStateSnapshot{
		Name: LabelsCollection, Kinds: []domain.MarkKind{domain.MarkLabel}, StartedAt: 2000,
		Labels: []domain.Label{{ID: "2", Name: "Novo"}, {ID: "3", Name: "Antes"}},
		Marks:  []domain.ChatMark{mark(fresh, domain.MarkLabel, "2", 1), mark(fresh, domain.MarkLabel, "3", 1)},
	}))

	l := must(s.Labels())
	if got := labelNames(l); !l.Synced || got != "3:Agora 2:Novo" {
		t.Errorf("synced %v labels %q", l.Synced, got)
	}
	values := map[string]int64{}
	for _, m := range must(s.ChatMarks(old, fresh)) {
		values[m.ChatJID+string(m.Kind)+m.LabelID] = m.Value
	}
	if len(values) != 3 || values[old+"pinned"] != 1 || values[fresh+"label2"] != 0 || values[fresh+"label3"] != 1 {
		t.Errorf("marks %v", values)
	}
	ok(t, s.ForgetAppState(LabelsCollection))
	if must(s.AppStateSynced(LabelsCollection)) {
		t.Error("still counts as read")
	}
}

func TestSentMarkDoesNotUndoANewerOne(t *testing.T) {
	s := openTest(t)
	now := time.UnixMilli(1000)
	s.now = func() time.Time { return now }
	pin := func(value int64) domain.ChatMark {
		return domain.ChatMark{ChatJID: "1@lid", Kind: domain.MarkPinned, Value: value, SetAt: now.UnixMilli()}
	}
	ok(t, s.SaveChatMarks(pin(0)))
	now = time.UnixMilli(3000)
	ok(t, s.SaveSentMarks(2000, pin(1)))
	if m := must(s.ChatMarks("1@lid")); len(m) != 1 || m[0].Value != 1 {
		t.Fatalf("marks %+v", m)
	}
	ok(t, s.SaveSentMarks(2000, pin(0)))
	if m := must(s.ChatMarks("1@lid")); m[0].Value != 1 {
		t.Fatalf("a newer mark was undone: %+v", m)
	}
}

func TestListChatsHasNoLimitOfChats(t *testing.T) {
	s := openTest(t)
	if _, err := s.w.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 40000)
		INSERT INTO chats (jid) SELECT i || '@lid' FROM n`); err != nil {
		t.Fatal(err)
	}
	ok(t, s.SaveChatMarks(domain.ChatMark{ChatJID: "39999@lid", Kind: domain.MarkPinned, Value: 1, SetAt: 1}))
	pinned := 0
	for _, c := range must(s.ListChats(100_000, false)) {
		if c.Pinned {
			pinned++
		}
	}
	if pinned != 1 {
		t.Fatalf("%d pinned chats", pinned)
	}
}

func TestListChatsShowsHowTheChatIsOrganized(t *testing.T) {
	s := openTest(t)
	const lid, phone, group = "9@lid", "5511@s.whatsapp.net", "1@g.us"
	at := int64(10)
	ok(t, s.UpsertChat(domain.ChatSummary{JID: lid, LastMessageAt: &at}))
	ok(t, s.UpsertChat(domain.ChatSummary{JID: group, IsGroup: true}))
	ok(t, s.UpsertContact(domain.ContactRecord{JID: lid, PhoneJID: domain.Ptr(phone)}))
	ok(t, s.SaveLabel(domain.Label{ID: "1", Name: "Novo"}, false))
	ok(t, s.SaveLabel(domain.Label{ID: "2", Name: "Proposta"}, false))
	ends := time.Now().Add(time.Hour).UnixMilli()
	ok(t, s.SaveChatMarks(
		domain.ChatMark{ChatJID: lid, Kind: domain.MarkLabel, LabelID: "1", Value: 1, SetAt: 1},
		domain.ChatMark{ChatJID: phone, Kind: domain.MarkLabel, LabelID: "1", Value: 0, SetAt: 2},
		domain.ChatMark{ChatJID: phone, Kind: domain.MarkLabel, LabelID: "2", Value: 1, SetAt: 2},
		domain.ChatMark{ChatJID: lid, Kind: domain.MarkLabel, LabelID: "gone", Value: 1, SetAt: 2},
		domain.ChatMark{ChatJID: lid, Kind: domain.MarkMuted, Value: ends, SetAt: 2},
		domain.ChatMark{ChatJID: group, Kind: domain.MarkMuted, Value: 1000, SetAt: 2},
		domain.ChatMark{ChatJID: group, Kind: domain.MarkArchived, Value: 1, SetAt: 2},
	))
	chats := must(s.ListChats(10, false))
	c, g := chats[0], chats[1]
	if strings.Join(c.Labels, ",") != "Proposta" || !c.Muted || c.MutedUntil == nil || *c.MutedUntil != ends || c.Archived || c.Pinned {
		t.Errorf("person %+v", c)
	}
	if g.Muted || g.MutedUntil != nil || !g.Archived || g.Labels != nil {
		t.Errorf("group %+v: a mute that ended does not count", g)
	}
	ok(t, s.SaveChatMarks(domain.ChatMark{ChatJID: lid, Kind: domain.MarkMuted, Value: domain.MutedForever, SetAt: 3}))
	if c := must(s.ListChats(1, false))[0]; !c.Muted || c.MutedUntil != nil {
		t.Errorf("muted for good: %+v", c)
	}
	// A chat still stored under the phone, whose LID is known.
	const oldPhone, itsLID = "5522@s.whatsapp.net", "8@lid"
	newest := int64(99)
	ok(t, s.UpsertChat(domain.ChatSummary{JID: oldPhone, LastMessageAt: &newest}))
	ok(t, s.UpsertContact(domain.ContactRecord{JID: itsLID, PhoneJID: domain.Ptr(oldPhone)}))
	ok(t, s.SaveChatMarks(domain.ChatMark{ChatJID: itsLID, Kind: domain.MarkPinned, Value: 1, SetAt: 1}))
	if c := must(s.ListChats(1, false))[0]; c.JID != oldPhone || !c.Pinned {
		t.Errorf("pinned under the other address: %+v", c)
	}
	if !must(s.HasChat("nope", lid)) || must(s.HasChat("nope")) {
		t.Error("HasChat")
	}
	if !must(s.KnowsContact("nope", itsLID)) || !must(s.KnowsContact(oldPhone)) || must(s.KnowsContact("nope", "")) {
		t.Error("KnowsContact")
	}
	ok(t, s.SetAlias("someone", "5533@s.whatsapp.net"))
	if must(s.KnowsContact("5533@s.whatsapp.net")) {
		t.Error("an alias alone made a number known")
	}
	ok(t, s.UpsertContact(domain.ContactRecord{JID: "5533@s.whatsapp.net", PushName: domain.Ptr("Bia")}))
	if !must(s.KnowsContact("nope", "5533@s.whatsapp.net")) {
		t.Error("a contact without a chat is not known")
	}
}
