package store

import (
	"reflect"
	"sort"
	"testing"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

const (
	allan        = "5551911111111@s.whatsapp.net"
	allanPereira = "5551922222222@s.whatsapp.net"
	allanSilva   = "5551933333333@s.whatsapp.net"
	roberto      = "5551944444444@s.whatsapp.net"
	chefeDeNome  = "5551955555555@s.whatsapp.net"
	jose         = "5551966666666@s.whatsapp.net"
	ana1         = "5551977777777@s.whatsapp.net"
	ana2         = "5521977777777@s.whatsapp.net"
	maria        = "5551999990000@s.whatsapp.net"
	lidContact   = "123456789012345@lid"
	lidPhone     = "5551988888888@s.whatsapp.net"
	condoGroup   = "120363000000000001@g.us"
)

// contact is a minimal contact record.
func contact(jid, pushName string) domain.ContactRecord {
	return domain.ContactRecord{JID: jid, PushName: domain.Ptr(pushName)}
}

// resolveFixture mirrors the fixture of the original implementation's store-resolve-contact test.
func resolveFixture(t *testing.T) *Store {
	t.Helper()
	s := openTest(t)
	c := contact(allan, "Allan")
	c.LastInboundAt, c.LastOutboundAt = domain.Ptr[int64](1000), domain.Ptr[int64](3000)
	ok(t, s.UpsertContact(c))
	c = contact(allanPereira, "Allan Pereira")
	c.LastInboundAt = domain.Ptr[int64](2000)
	ok(t, s.UpsertContact(c))
	ok(t, s.UpsertContact(contact(allanSilva, "Allan Silva")))
	ok(t, s.UpsertContact(contact(roberto, "Roberto")))
	ok(t, s.SetAlias("Chefe", roberto))
	ok(t, s.UpsertContact(contact(chefeDeNome, "Chefe")))
	ok(t, s.UpsertContact(contact(jose, "José Araújo")))
	ok(t, s.UpsertContact(contact(ana1, "Ana")))
	ok(t, s.UpsertContact(contact(ana2, "ana")))
	c = contact(maria, "Maria")
	c.Alias = domain.Ptr("maria")
	ok(t, s.UpsertContact(c))
	c = contact(lidContact, "Lia")
	c.PhoneJID, c.LastInboundAt = domain.Ptr(lidPhone), domain.Ptr[int64](500)
	ok(t, s.UpsertContact(c))
	ok(t, s.UpsertChat(domain.ChatSummary{JID: condoGroup, Name: domain.Ptr("Condomínio Flores"), IsGroup: true, LastMessageAt: domain.Ptr[int64](1000)}))
	return s
}

// jids returns the match jids.
func jids(ms []domain.ContactMatch) []string {
	out := []string{}
	for _, m := range ms {
		out = append(out, m.JID)
	}
	return out
}

// sorted returns a sorted copy.
func sorted(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

// assertOrdered checks the descending score order the contract promises.
func assertOrdered(t *testing.T, ms []domain.ContactMatch) {
	t.Helper()
	for i := 1; i < len(ms); i++ {
		if ms[i-1].Score < ms[i].Score {
			t.Fatalf("out of order: %v before %v", ms[i-1].Score, ms[i].Score)
		}
	}
}

func TestResolveAliasBeatsExactName(t *testing.T) {
	s := resolveFixture(t)
	ms := must(s.ResolveContact("chefe"))
	type row struct {
		jid    string
		reason domain.MatchReason
		score  float64
	}
	var got []row
	for _, m := range ms {
		got = append(got, row{m.JID, m.Reason, m.Score})
	}
	want := []row{{roberto, domain.ReasonAlias, 1.0}, {chefeDeNome, domain.ReasonExactName, 0.9}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
	if str(ms[0].Alias) != "Chefe" || str(ms[0].Name) != "Roberto" {
		t.Fatalf("first = %+v", ms[0])
	}
}

func TestResolveExactBeforePartial(t *testing.T) {
	s := resolveFixture(t)
	ms := must(s.ResolveContact("Allan"))
	assertOrdered(t, ms)
	if ms[0].JID != allan || ms[0].Reason != domain.ReasonExactName || ms[0].Score != 0.9 {
		t.Fatalf("first = %+v", ms[0])
	}
	partial := ms[1:]
	if !reflect.DeepEqual(sorted(jids(partial)), sorted([]string{allanPereira, allanSilva})) {
		t.Fatalf("partials = %v", jids(partial))
	}
	for _, m := range partial {
		if m.Reason != domain.ReasonPartialName || m.Score <= 0.5 || m.Score > 0.75 {
			t.Fatalf("partial = %+v", m)
		}
	}
}

func TestResolvePartialScoreGrowsWithCoverage(t *testing.T) {
	s := resolveFixture(t)
	if got := jids(must(s.ResolveContact("allan p"))); !reflect.DeepEqual(got, []string{allanPereira}) {
		t.Fatalf("got %v", got)
	}
	short := must(s.ResolveContact("Pereira"))[0]
	long := must(s.ResolveContact("lan Pereira"))[0]
	if long.Score <= short.Score {
		t.Fatalf("long %v <= short %v", long.Score, short.Score)
	}
}

func TestResolveKeepsAmbiguity(t *testing.T) {
	s := resolveFixture(t)
	var allans []string
	for _, m := range must(s.ResolveContact("allan")) {
		if m.Reason == domain.ReasonPartialName {
			allans = append(allans, m.JID)
		}
	}
	if !reflect.DeepEqual(sorted(allans), sorted([]string{allanPereira, allanSilva})) {
		t.Fatalf("allans = %v", allans)
	}
	anas := must(s.ResolveContact("ANA"))
	if !reflect.DeepEqual(sorted(jids(anas)), sorted([]string{ana1, ana2})) {
		t.Fatalf("anas = %v", jids(anas))
	}
	for _, m := range anas {
		if m.Reason != domain.ReasonExactName || m.Score != 0.9 {
			t.Fatalf("ana = %+v", m)
		}
	}
}

func TestResolveIgnoresCaseAccentsAndEdges(t *testing.T) {
	s := resolveFixture(t)
	for _, q := range []string{"josé araújo", "  JOSE ARAUJO ", "José Araujo"} {
		ms := must(s.ResolveContact(q))
		if len(ms) == 0 || ms[0].JID != jose || ms[0].Reason != domain.ReasonExactName {
			t.Errorf("%q: %+v", q, ms)
		}
	}
}

func TestResolveByNumber(t *testing.T) {
	s := resolveFixture(t)
	for _, q := range []string{"5551922222222", "+55 (51) 92222-2222", "51 92222-2222", "922222222", allanPereira} {
		ms := must(s.ResolveContact(q))
		if len(ms) != 1 || ms[0].JID != allanPereira || ms[0].Reason != domain.ReasonNumber || ms[0].Score != 0.95 {
			t.Errorf("%q: %+v", q, ms)
		}
	}
	both := must(s.ResolveContact("977777777"))
	if !reflect.DeepEqual(sorted(jids(both)), sorted([]string{ana1, ana2})) {
		t.Fatalf("suffix in two contacts: %v", jids(both))
	}
	if got := must(s.ResolveContact("5551900000000")); got == nil || len(got) != 0 {
		t.Fatalf("unknown number: %#v", got)
	}
	if got := must(s.ResolveContact("2222222")); len(got) != 0 {
		t.Fatalf("7 digits is not a number: %v", jids(got))
	}
}

func TestResolveLIDContactByRealPhone(t *testing.T) {
	s := resolveFixture(t)
	for _, q := range []string{"5551988888888", lidPhone, lidContact} {
		ms := must(s.ResolveContact(q))
		if !reflect.DeepEqual(jids(ms), []string{lidContact}) || ms[0].Reason != domain.ReasonNumber {
			t.Errorf("%q: %+v", q, ms)
		}
	}
	lia := must(s.ResolveContact("Lia"))
	if lia[0].JID != lidContact || lia[0].MaskedNumber != "+55 51 ****-8888" {
		t.Fatalf("LID contact masks the real phone: %+v", lia[0])
	}
}

func TestResolveOneEntryPerContact(t *testing.T) {
	s := resolveFixture(t)
	ms := must(s.ResolveContact("Maria"))
	if len(ms) != 1 || ms[0].JID != maria || ms[0].Reason != domain.ReasonAlias {
		t.Fatalf("got %+v", ms)
	}
}

func TestResolveLastContactAt(t *testing.T) {
	s := resolveFixture(t)
	cases := []struct {
		q    string
		want *int64
	}{
		{"Allan", domain.Ptr[int64](3000)},
		{"Allan Pereira", domain.Ptr[int64](2000)},
		{"Allan Silva", nil},
	}
	for _, c := range cases {
		got := must(s.ResolveContact(c.q))[0].LastContactAt
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: got %v", c.q, got)
		}
	}
}

func TestResolveGroupByName(t *testing.T) {
	s := resolveFixture(t)
	partial := must(s.ResolveContact("condominio"))[0]
	if partial.JID != condoGroup || partial.Reason != domain.ReasonPartialName || partial.MaskedNumber != "group" {
		t.Fatalf("partial = %+v", partial)
	}
	exact := must(s.ResolveContact("Condomínio Flores"))[0]
	if exact.Reason != domain.ReasonExactName || exact.Score != 0.9 {
		t.Fatalf("exact = %+v", exact)
	}
}

func TestResolveEmptyQueryAndOrdering(t *testing.T) {
	s := resolveFixture(t)
	for _, q := range []string{"", "   "} {
		if got := must(s.ResolveContact(q)); len(got) != 0 {
			t.Errorf("%q: %v", q, jids(got))
		}
	}
	valid := map[domain.MatchReason]bool{domain.ReasonAlias: true, domain.ReasonExactName: true, domain.ReasonPartialName: true, domain.ReasonNumber: true}
	for _, q := range []string{"allan", "a", "chefe", "ana", "lia", "o", "977777777"} {
		ms := must(s.ResolveContact(q))
		assertOrdered(t, ms)
		for _, m := range ms {
			if !valid[m.Reason] {
				t.Errorf("%q: reason %q", q, m.Reason)
			}
		}
	}
}

func TestResolveSamePersonByPhoneAndLID(t *testing.T) {
	s := resolveFixture(t)
	tel := "5548911112222@s.whatsapp.net"
	lid := "987654321098765@lid"
	c := contact(tel, "Gêmeo")
	c.LastOutboundAt = domain.Ptr[int64](100)
	ok(t, s.UpsertContact(c))
	c = contact(lid, "Gêmeo")
	c.PhoneJID, c.LastInboundAt = domain.Ptr(tel), domain.Ptr[int64](200)
	ok(t, s.UpsertContact(c))
	for q, want := range map[string]string{"5548911112222": tel, tel: tel, lid: lid} {
		if got := jids(must(s.ResolveContact(q))); !reflect.DeepEqual(got, []string{want}) {
			t.Errorf("%q: got %v", q, got)
		}
	}
}

func TestContactDatesOnlyMoveForward(t *testing.T) {
	s := openTest(t)
	ok(t, s.UpsertContact(domain.ContactRecord{JID: ana1, PushName: domain.Ptr("Ana"), LastInboundAt: domain.Ptr[int64](5000)}))
	ok(t, s.UpsertContact(domain.ContactRecord{JID: ana1, LastInboundAt: domain.Ptr[int64](1000), LastOutboundAt: domain.Ptr[int64](2000)}))
	if got := must(s.LastContactAt(ana1)); got == nil || *got != 5000 {
		t.Fatalf("got %v", got)
	}
	if got := must(s.LastContactAt("nobody@s.whatsapp.net")); got != nil {
		t.Fatalf("unknown contact: %v", *got)
	}
	if got := must(s.PhoneFor(ana1)); got != ana1 {
		t.Fatalf("PhoneFor falls back to the jid, got %q", got)
	}
}

// ------------------------------------------------------------------ LID phone (store-lid-phone)

const (
	lidSender      = "123456789012345@lid"
	lidNoPhone     = "999999999999999@lid"
	lidSenderPhone = "5551999998888@s.whatsapp.net"
	otherPhone     = "5551988887777@s.whatsapp.net"
)

// lidFixture mirrors the fixture of the original implementation's store-lid-phone test.
func lidFixture(t *testing.T) *Store {
	t.Helper()
	s := openTest(t)
	for _, jid := range []string{lidSender, lidNoPhone, otherPhone} {
		ok(t, s.UpsertChat(domain.ChatSummary{JID: jid, LastMessageAt: domain.Ptr[int64](1000), UnreadCount: 1}))
	}
	ok(t, s.UpsertContact(domain.ContactRecord{JID: lidSender, PushName: domain.Ptr("Fulano"), PhoneJID: domain.Ptr(lidSenderPhone), LastInboundAt: domain.Ptr[int64](1000)}))
	ok(t, s.UpsertContact(domain.ContactRecord{JID: lidNoPhone, PushName: domain.Ptr("Ciclano"), LastInboundAt: domain.Ptr[int64](1000)}))
	// Phone contact with phone_jid set: not a LID, so it must not show up.
	ok(t, s.UpsertContact(domain.ContactRecord{JID: otherPhone, PushName: domain.Ptr("Beltrano"), PhoneJID: domain.Ptr(otherPhone), LastInboundAt: domain.Ptr[int64](1000)}))
	ok(t, s.UpsertMessage(textMsg("m1", lidSender, domain.Ptr(lidSender), "oi", 1000), "{}"))
	ok(t, s.UpsertMessage(textMsg("m2", lidSender, nil, "oi", 2000), "{}"))
	ok(t, s.UpsertMessage(textMsg("m3", lidNoPhone, domain.Ptr(lidNoPhone), "oi", 1000), "{}"))
	ok(t, s.UpsertMessage(textMsg("m4", otherPhone, domain.Ptr(otherPhone), "oi", 1000), "{}"))
	return s
}

// byID finds a message by id.
func byID(ms []domain.StoredMessage, id string) *domain.StoredMessage {
	for i := range ms {
		if ms[i].ID == id {
			return &ms[i]
		}
	}
	return nil
}

func TestListMessagesSenderPhoneJID(t *testing.T) {
	s := lidFixture(t)
	msgs := must(s.ListMessages(lidSender, 10, nil))
	m1 := byID(msgs, "m1")
	if str(m1.SenderPhoneJID) != lidSenderPhone || str(m1.SenderJID) != lidSender {
		t.Fatalf("m1 = %+v", m1)
	}
	cases := []struct {
		chat, id string
	}{{lidSender, "m2"}, {lidNoPhone, "m3"}, {otherPhone, "m4"}}
	for _, c := range cases {
		m := byID(must(s.ListMessages(c.chat, 10, nil)), c.id)
		if m == nil || m.SenderPhoneJID != nil {
			t.Errorf("%s: %+v", c.id, m)
		}
	}
	recent := must(s.ListMessages(lidSender, 10, domain.Ptr[int64](1500)))
	if len(recent) != 1 || recent[0].ID != "m2" {
		t.Fatalf("since: %+v", recent)
	}
	if got := must(s.GetMessage("m1")); got.SenderPhoneJID != nil {
		t.Fatalf("GetMessage must not fill SenderPhoneJID")
	}
}

func TestListChatsPhoneJID(t *testing.T) {
	s := lidFixture(t)
	chats := must(s.ListChats(10, false))
	by := map[string]domain.ChatSummary{}
	for _, c := range chats {
		by[c.JID] = c
	}
	if str(by[lidSender].PhoneJID) != lidSenderPhone || str(by[lidSender].Name) != "Fulano" {
		t.Fatalf("lid chat = %+v", by[lidSender])
	}
	if by[lidNoPhone].PhoneJID != nil || by[otherPhone].PhoneJID != nil {
		t.Fatalf("non-LID or unknown phone must be nil")
	}
	for _, c := range must(s.ListChats(10, true)) {
		if c.JID == lidSender && str(c.PhoneJID) != lidSenderPhone {
			t.Fatalf("only unread: %+v", c)
		}
	}
}

// ------------------------------------------------------------------ groups

func TestGroupMembersAndResolve(t *testing.T) {
	s := openTest(t)
	group := "120363000000000009@g.us"
	allanLID := "111111111111111@lid"
	ok(t, s.UpsertContact(domain.ContactRecord{JID: allanLID, PushName: domain.Ptr("Allan Pereira da Silva")}))
	ok(t, s.UpsertContact(domain.ContactRecord{JID: roberto, PushName: domain.Ptr("Roberto"), Alias: domain.Ptr("Chefe")}))
	parts := []domain.GroupParticipant{
		{JID: allanLID, PhoneJID: domain.Ptr(allan)},
		{JID: roberto, PhoneJID: domain.Ptr(roberto), IsAdmin: true},
		{JID: "222222222222222@lid"},
	}
	ok(t, s.ReplaceGroupParticipants(group, parts, 42))

	members := must(s.ListGroupMembers(group))
	if len(members) != 3 || members[0].JID != roberto || !members[0].IsAdmin {
		t.Fatalf("admins first: %+v", members)
	}
	if str(members[1].Name) != "Allan Pereira da Silva" || members[1].MaskedNumber != "+55 51 ****-1111" {
		t.Fatalf("name from contacts and real phone masked: %+v", members[1])
	}
	if members[2].MaskedNumber != "no number (id ****2222)" {
		t.Fatalf("LID without phone: %q", members[2].MaskedNumber)
	}
	if got := must(s.GroupParticipantsSyncedAt(group)); got == nil || *got != 42 {
		t.Fatalf("synced at %v", got)
	}
	if got := must(s.GroupParticipantsSyncedAt("x@g.us")); got != nil {
		t.Fatalf("never synced: %v", *got)
	}

	cases := []struct {
		q      string
		want   string
		reason domain.MatchReason
		score  float64
	}{
		{"allan", allanLID, domain.ReasonExactName, 0.85},
		{"Allan Pereira da Silva", allanLID, domain.ReasonExactName, 0.9},
		{"chefe", roberto, domain.ReasonAlias, 1.0},
		{"5551911111111", allanLID, domain.ReasonNumber, 0.95},
		{allan, allanLID, domain.ReasonNumber, 0.95},
	}
	for _, c := range cases {
		ms := must(s.ResolveGroupParticipant(group, c.q))
		if len(ms) != 1 || ms[0].JID != c.want || ms[0].Reason != c.reason || ms[0].Score != c.score {
			t.Errorf("%q: %+v", c.q, ms)
		}
	}
	if ms := must(s.ResolveGroupParticipant(group, "pereira")); len(ms) != 1 || ms[0].Reason != domain.ReasonPartialName {
		t.Errorf("partial: %+v", ms)
	}

	// Replace-all: whoever left is gone.
	ok(t, s.ReplaceGroupParticipants(group, parts[:1], 43))
	if got := must(s.ListGroupParticipants(group)); len(got) != 1 || got[0].JID != allanLID {
		t.Fatalf("after replace: %+v", got)
	}
}
