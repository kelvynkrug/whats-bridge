package store

import (
	"reflect"
	"slices"
	"testing"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

func TestConsumeDraftAndInsertSend(t *testing.T) {
	s := openTest(t)
	now := int64(1_000_000)
	for _, tok := range []string{"t1", "t2"} {
		ok(t, s.InsertDraft(DraftRecord{ConfirmToken: tok, ChatJID: ana, PayloadJSON: "{}", CreatedAt: now, ExpiresAt: now + 10}))
	}
	send := SendRecord{SendID: "s1", ChatJID: ana, StartedAt: now, Stage: "queued"}

	d := must(s.ConsumeDraftAndInsertSend("t1", now, send))
	if d == nil || d.Status != DraftConsumed {
		t.Fatalf("consumed = %+v", d)
	}
	if got := must(s.GetSend("s1")); got == nil {
		t.Fatal("the send row is inserted with the consumption")
	}
	if again := must(s.ConsumeDraftAndInsertSend("t1", now, SendRecord{SendID: "s2", ChatJID: ana, StartedAt: now, Stage: "queued"})); again != nil {
		t.Fatal("a token is consumed once")
	}
	if got := must(s.GetSend("s2")); got != nil {
		t.Fatal("no send row without a consumed draft")
	}

	if _, err := s.ConsumeDraftAndInsertSend("t2", now, send); err == nil {
		t.Fatal("a duplicate send id must fail")
	}
	if got := must(s.GetDraft("t2")); got.Status != DraftPending {
		t.Fatalf("a failed insert leaves the draft pending, got %s", got.Status)
	}
}

func TestEquivalentJIDs(t *testing.T) {
	s := openTest(t)
	const lid = "111@lid"
	ok(t, s.UpsertContact(domain.ContactRecord{JID: lid, PhoneJID: domain.Ptr(ana)}))
	ok(t, s.UpsertContact(domain.ContactRecord{JID: bia, PushName: domain.Ptr("Bia")}))

	if got := must(s.EquivalentJIDs(lid)); !reflect.DeepEqual(got, []string{ana}) {
		t.Fatalf("LID -> %v", got)
	}
	if got := must(s.EquivalentJIDs(ana)); !slices.Equal(got, []string{lid}) {
		t.Fatalf("phone -> %v", got)
	}
	if got := must(s.EquivalentJIDs(bia)); len(got) != 0 {
		t.Fatalf("no other address -> %v", got)
	}
}
