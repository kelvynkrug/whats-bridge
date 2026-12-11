package store

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

func TestDraftLifecycle(t *testing.T) {
	s := openTest(t)
	now := int64(1_000_000)
	s.now = func() time.Time { return time.UnixMilli(now) }
	d := DraftRecord{ConfirmToken: "tok", ChatJID: ana, PayloadJSON: `{"text":"oi"}`, Agent: domain.Ptr("a"), CreatedAt: now, ExpiresAt: now + 300_000, Status: DraftPending}
	ok(t, s.InsertDraft(d))
	ok(t, s.InsertDraft(DraftRecord{ConfirmToken: "old", ChatJID: ana, PayloadJSON: "{}", CreatedAt: now - 10, ExpiresAt: now - 1, Status: DraftPending}))

	if got := must(s.ActiveDraftForChat(ana)); got == nil || got.ConfirmToken != "tok" {
		t.Fatalf("active draft ignores the expired one: %+v", got)
	}
	if got := must(s.ListPendingDrafts(now)); len(got) != 1 || got[0].ConfirmToken != "tok" {
		t.Fatalf("pending = %+v", got)
	}
	if n := must(s.ExpireDrafts(now)); n != 1 {
		t.Fatalf("expired %d", n)
	}
	if got := must(s.GetDraft("old")); got.Status != DraftExpired {
		t.Fatalf("old = %+v", got)
	}

	consumed := must(s.ConsumeDraft("tok", now))
	if consumed == nil || consumed.Status != DraftConsumed || !reflect.DeepEqual(consumed.Agent, d.Agent) || consumed.TraceID != nil {
		t.Fatalf("consumed = %+v", consumed)
	}
	if again := must(s.ConsumeDraft("tok", now)); again != nil {
		t.Fatalf("a token is consumed once")
	}
	if must(s.CancelDraft("tok")) {
		t.Fatalf("a consumed draft cannot be cancelled")
	}
	ok(t, s.InsertDraft(DraftRecord{ConfirmToken: "c", ChatJID: ana, PayloadJSON: "{}", CreatedAt: now, ExpiresAt: now + 10}))
	if !must(s.CancelDraft("c")) {
		t.Fatalf("cancel pending")
	}
	if got := must(s.ConsumeDraft("c", now)); got != nil {
		t.Fatalf("cancelled draft consumed")
	}
	if got := must(s.GetDraft("nope")); got != nil {
		t.Fatalf("unknown draft")
	}
	if got := must(s.ListPendingDrafts(now)); got == nil {
		t.Fatalf("never nil")
	}
}

func TestSendLifecycle(t *testing.T) {
	s := openTest(t)
	ok(t, s.InsertSend(SendRecord{SendID: "s1", ChatJID: ana, StartedAt: 1000, Stage: "queued", BubblesTotal: domain.Ptr(2), BubblesSent: domain.Ptr(0), FirstContact: true}))
	ok(t, s.InsertSend(SendRecord{SendID: "s2", ChatJID: ana, StartedAt: 2000, Stage: "queued"}))
	ok(t, s.InsertSend(SendRecord{SendID: "s3", ChatJID: bia, StartedAt: 3000, Stage: "done", FinishedAt: domain.Ptr[int64](3100)}))

	ok(t, s.UpdateSend("s1", UpdateSendOptions{Stage: domain.Ptr("sending"), BubblesSent: domain.Ptr(1)}))
	ok(t, s.UpdateSend("unknown", UpdateSendOptions{Stage: domain.Ptr("x")}))
	got := must(s.GetSend("s1"))
	if got.Stage != "sending" || *got.BubblesSent != 1 || *got.BubblesTotal != 2 || got.FinishedAt != nil || !got.FirstContact {
		t.Fatalf("s1 = %+v", got)
	}
	ok(t, s.UpdateSend("s1", UpdateSendOptions{Stage: domain.Ptr("cancelled"), Cancelled: domain.Ptr(true), FinishedAt: domain.Ptr[int64](1500), MessageIDsJSON: domain.Ptr(`["x"]`)}))
	got = must(s.GetSend("s1"))
	if !got.Cancelled || *got.FinishedAt != 1500 || str(got.MessageIDsJSON) != `["x"]` || *got.BubblesSent != 1 {
		t.Fatalf("s1 = %+v", got)
	}

	if n := must(s.CountSendsSince(2000)); n != 2 {
		t.Fatalf("count %d", n)
	}
	if n := must(s.CountFirstContactSendsSince(0)); n != 1 {
		t.Fatalf("first contact %d", n)
	}
	if ts := must(s.LastSendToChatAt(ana)); ts == nil || *ts != 2000 {
		t.Fatalf("last send %v", ts)
	}
	if ts := must(s.LastSendToChatAt("x@s.whatsapp.net")); ts != nil {
		t.Fatalf("never sent: %v", *ts)
	}
	if n := must(s.FailOrphanSends(9000)); n != 1 {
		t.Fatalf("orphans %d", n)
	}
	if got := must(s.GetSend("s2")); got.Stage != "failed" || *got.FinishedAt != 9000 {
		t.Fatalf("s2 = %+v", got)
	}
	if got := must(s.GetSend("nope")); got != nil {
		t.Fatalf("unknown send")
	}
}

func TestAuditAndCalls(t *testing.T) {
	s := openTest(t)
	ok(t, s.InsertAudit(domain.AuditEvent{TS: 1, TraceID: "t1", Agent: "a", Action: domain.AuditSendConfirmed, ChatJID: domain.Ptr(ana), Outcome: domain.CallOK, Detail: map[string]any{"bubbles": 2, "note": "<b>"}}))
	ok(t, s.InsertAudit(domain.AuditEvent{TS: 2, Action: domain.AuditSessionLost, Outcome: domain.CallError}))
	rawExec(t, s.dbPathForTest(t), `INSERT INTO audit (ts, action, outcome, detail_json) VALUES (3, 'alias.set', 'ok', 'not json')`)

	events := must(s.RecentAudit(10))
	if len(events) != 3 || events[0].TS != 3 {
		t.Fatalf("events = %+v", events)
	}
	if events[0].Agent != "unknown" || events[0].TraceID != "" || events[0].Detail == nil || len(events[0].Detail) != 0 {
		t.Fatalf("null agent and corrupt detail: %+v", events[0])
	}
	if events[1].Detail == nil || len(events[1].Detail) != 0 {
		t.Fatalf("nil detail stored as {}: %+v", events[1].Detail)
	}
	last := events[2]
	if last.ID == nil || last.Agent != "a" || str(last.ChatJID) != ana || last.Detail["bubbles"] != float64(2) || last.Detail["note"] != "<b>" {
		t.Fatalf("event = %+v", last)
	}
	if got := must(s.AuditSince(2)); len(got) != 2 {
		t.Fatalf("since: %d", len(got))
	}
	var raw string
	ok(t, s.r.QueryRow(`SELECT detail_json FROM audit WHERE ts = 1`).Scan(&raw))
	var back map[string]any
	ok(t, json.Unmarshal([]byte(raw), &back))
	if raw != `{"bubbles":2,"note":"<b>"}` {
		t.Fatalf("detail json like JSON.stringify: %s", raw)
	}

	ok(t, s.InsertCall(domain.CallRecord{TS: 10, TraceID: "t", Agent: "a", Tool: "/chats", DurationMs: 5, Status: domain.CallOK}))
	ok(t, s.InsertCall(domain.CallRecord{TS: 20, Agent: "b", Tool: "wa_send_text", DurationMs: 7, Status: domain.CallError, Error: domain.Ptr("RATE_LIMITED")}))
	calls := must(s.RecentCalls(1))
	if len(calls) != 1 || calls[0].TS != 20 || calls[0].ID == nil || str(calls[0].Error) != "RATE_LIMITED" {
		t.Fatalf("calls = %+v", calls)
	}
	if got := must(s.CallsSince(0)); len(got) != 2 || got[1].TraceID != "t" {
		t.Fatalf("since = %+v", got)
	}
}

// dbPathForTest returns the main database file of a test store.
func (s *Store) dbPathForTest(t *testing.T) string {
	t.Helper()
	var seq int
	var name, file string
	ok(t, s.r.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &file))
	return file
}
