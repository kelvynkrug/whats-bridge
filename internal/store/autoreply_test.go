package store

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

func TestMigration8AddsAutoReply(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	s := openAt(t, path)
	ok(t, s.InsertSend(SendRecord{SendID: "old", ChatJID: ana, StartedAt: 10, Stage: "done"}))
	ok(t, s.Close())
	rawExec(t, path, `DROP INDEX idx_sends_auto_started; ALTER TABLE sends DROP COLUMN auto_reply;
		DROP TABLE autoreply_messages; DROP TABLE autoreply_chats; DROP TABLE autoreply_state`)

	m := reopenAt(t, path, 7)
	if got := must(m.GetSend("old")); got == nil || got.AutoReply {
		t.Fatalf("an old send is not an autoreply: %+v", got)
	}
	if st := must(m.GetAutoReplyState()); st.Paused || st.ChangedAt != nil {
		t.Fatalf("state %+v", st)
	}
	ok(t, m.InsertSend(SendRecord{SendID: "auto", ChatJID: ana, StartedAt: 20, Stage: "done", AutoReply: true}))
	if n := must(m.CountSendsSince(0)); n != 1 {
		t.Fatalf("the gate counts %d sends, want the old one only", n)
	}
	if n := must(m.CountAutoReplySendsSince(0)); n != 1 {
		t.Fatalf("autoreply sends %d", n)
	}
}

func TestAutoReplyRecords(t *testing.T) {
	s := openTest(t)
	ok(t, s.InsertSend(SendRecord{SendID: "a1", ChatJID: ana, StartedAt: 100, Stage: "done", AutoReply: true}))
	ok(t, s.InsertSend(SendRecord{SendID: "a2", ChatJID: bia, StartedAt: 200, Stage: "failed", AutoReply: true}))
	ok(t, s.InsertSend(SendRecord{SendID: "n1", ChatJID: ana, StartedAt: 300, Stage: "done"}))

	if n := must(s.CountSendsSince(0)); n != 1 {
		t.Fatalf("the gate counts %d sends, want only the one outside the mode", n)
	}
	if n := must(s.CountAutoReplySendsSince(0)); n != 2 {
		t.Fatalf("autoreply sends %d", n)
	}
	if n := must(s.CountAutoReplyFailedSince(150)); n != 1 {
		t.Fatalf("failed %d", n)
	}
	if ts := must(s.OldestAutoReplySendSince(0)); ts == nil || *ts != 100 {
		t.Fatalf("oldest %v", ts)
	}
	ok(t, s.InsertSend(SendRecord{SendID: "a3", ChatJID: ana, StartedAt: 400, Stage: "queued", AutoReply: true}))
	if n := must(s.PendingAutoReplySendsToChat(ana)); n != 1 {
		t.Fatalf("pending %d", n)
	}
	if n := must(s.PendingAutoReplySendsToChat(bia)); n != 0 {
		t.Fatalf("pending for bia %d", n)
	}
	if ts := must(s.LastAutoReplySendToChatAt(ana)); ts == nil || *ts != 400 {
		t.Fatalf("last to ana %v", ts)
	}
	if last := must(s.LastSendToChatAt(ana)); last == nil || *last != 400 {
		t.Fatalf("the gate's chat interval still sees every send: %v", last)
	}

	for _, m := range []domain.StoredMessage{
		{ID: "auto", ChatJID: ana, FromMe: true, TS: 1000, Type: domain.TypeText, MediaState: domain.MediaNone},
		{ID: "human", ChatJID: ana, FromMe: true, TS: 900, Type: domain.TypeText, MediaState: domain.MediaNone},
		{ID: "in", ChatJID: ana, TS: 1100, Type: domain.TypeText, MediaState: domain.MediaNone},
	} {
		ok(t, s.UpsertMessage(m, "{}"))
	}
	ok(t, s.InsertAutoReplyMessage("auto", ana, "a1", 1000))
	ok(t, s.InsertAutoReplyMessage("auto", ana, "a1", 1000))
	if ts := must(s.LastAutoReplyMessageAt(ana)); ts == nil || *ts != 1000 {
		t.Fatalf("last autoreply message %v", ts)
	}
	if !must(s.IsAutoReplyMessage("auto")) || must(s.IsAutoReplyMessage("human")) {
		t.Fatal("IsAutoReplyMessage")
	}
	if ts := must(s.LastHumanMessageAt(ana, 0, "")); ts == nil || *ts != 900 {
		t.Fatalf("last human %v", ts)
	}
	if ts := must(s.LastHumanMessageAt(ana, 0, "human")); ts != nil {
		t.Fatalf("excluded message still counted: %v", *ts)
	}
	if ts := must(s.LastHumanMessageAt(ana, 950, "")); ts != nil {
		t.Fatalf("since ignored: %v", *ts)
	}

	ok(t, s.PauseAutoReplyChat(ana, nil, 10))
	ok(t, s.PauseAutoReplyChat(bia, domain.Ptr[int64](50), 10))
	if got := must(s.ListPausedAutoReplyChats(60)); len(got) != 1 || got[0].ChatJID != ana {
		t.Fatalf("paused %+v", got)
	}
	ok(t, s.ResumeAutoReplyChat(ana, 70))
	c := must(s.GetAutoReplyChat(ana))
	if c == nil || c.Paused || c.PausedUntil != nil || c.ResumedAt == nil || *c.ResumedAt != 70 {
		t.Fatalf("resumed %+v", c)
	}
	if must(s.GetAutoReplyChat("nobody@s.whatsapp.net")) != nil {
		t.Fatal("unknown chat")
	}

	ok(t, s.SetAutoReplyState(true, domain.Ptr("manual"), 5))
	if st := must(s.GetAutoReplyState()); !st.Paused || *st.Reason != "manual" || *st.ChangedAt != 5 {
		t.Fatalf("state %+v", st)
	}
	ok(t, s.SetAutoReplyState(false, nil, 6))
	if st := must(s.GetAutoReplyState()); st.Paused || st.Reason != nil {
		t.Fatalf("state %+v", st)
	}
}

func TestOwnerApprovals(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wa.db")
	s := openAt(t, path)
	now := int64(1_000_000)
	for _, tok := range []string{"consult", "reply", "again", "other"} {
		ok(t, s.InsertDraft(DraftRecord{ConfirmToken: tok, ChatJID: ana, PayloadJSON: "{}", CreatedAt: now, ExpiresAt: now + 100}))
	}
	consult := SendRecord{SendID: "c1", ChatJID: bia, StartedAt: now, Stage: "queued", AutoReply: true}
	must(s.ConsumeDraftAndInsertSend("consult", now, consult, AutoReplyGrant{ConsultFor: ana}))
	if got := must(s.OpenConsult(ana, 0, now+50)); got != "" {
		t.Fatalf("a consultation not delivered yet is open: %q", got)
	}
	ok(t, s.InsertAutoReplyMessage("m-c1", bia, "c1", now+10))
	if got := must(s.OpenConsult(ana, 0, now+50)); got != "c1" {
		t.Fatalf("open consult %q", got)
	}
	if got := must(s.OpenConsult(ana, 0, now+10)); got != "" {
		t.Fatal("an /admin from before the consultation does not answer it")
	}
	if got := must(s.OpenConsult(ana, now+11, now+50)); got != "" {
		t.Fatal("a consultation older than the window is not open")
	}
	if got := must(s.OpenConsult(bia, 0, now+50)); got != "" {
		t.Fatal("a consultation about another client")
	}

	grant := AutoReplyGrant{ApprovalMessageID: "adm", ConsultSendID: "c1"}
	reply := SendRecord{SendID: "r1", ChatJID: ana, StartedAt: now + 20, Stage: "queued", AutoReply: true}
	if d := must(s.ConsumeDraftAndInsertSend("reply", now, reply, grant)); d == nil {
		t.Fatal("the reply was not recorded")
	}
	if !must(s.OwnerApprovalUsed("adm")) || must(s.CountOwnerApprovalsSince(now+20)) != 1 || must(s.CountOwnerApprovalsSince(now+21)) != 0 {
		t.Fatal("the approval is not spent at used_at")
	}
	if got := must(s.OpenConsult(ana, 0, now+50)); got != "" {
		t.Fatal("a resolved consultation is still open")
	}

	_, err := s.ConsumeDraftAndInsertSend("again", now, SendRecord{SendID: "r2", ChatJID: ana, StartedAt: now, Stage: "queued", AutoReply: true}, grant)
	if !errors.Is(err, ErrApprovalSpent) {
		t.Fatalf("err = %v, want ErrApprovalSpent", err)
	}
	if got := must(s.GetSend("r2")); got != nil || must(s.GetDraft("again")).Status != DraftPending {
		t.Fatal("a spent approval must roll the whole confirm back")
	}
	_, err = s.ConsumeDraftAndInsertSend("other", now, SendRecord{SendID: "r3", ChatJID: ana, StartedAt: now, Stage: "queued", AutoReply: true},
		AutoReplyGrant{ApprovalMessageID: "adm-2", ConsultSendID: "c1"})
	if !errors.Is(err, ErrApprovalSpent) || must(s.OwnerApprovalUsed("adm-2")) {
		t.Fatalf("a resolved consultation must roll back the new approval too: %v", err)
	}

	ok(t, s.Close())
	r := openAt(t, path)
	if !must(r.OwnerApprovalUsed("adm")) {
		t.Fatal("a spent approval is forgotten after a restart")
	}

	ok(t, r.UpsertMessage(domain.StoredMessage{ID: "i1", ChatJID: ana, TS: 50, Type: domain.TypeText, MediaState: domain.MediaNone}, "{}"))
	ok(t, r.UpsertMessage(domain.StoredMessage{ID: "o1", ChatJID: ana, FromMe: true, TS: 60, Type: domain.TypeText, MediaState: domain.MediaNone}, "{}"))
	if ts := must(r.LastInboundMessageAt(ana)); ts == nil || *ts != 50 {
		t.Fatalf("last inbound %v", ts)
	}
	if ts := must(r.LastInboundMessageAt(bia)); ts != nil {
		t.Fatalf("last inbound of bia %v", *ts)
	}
}

func TestMigration9AddsOwnerApprovals(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v8.db")
	s := openAt(t, path)
	ok(t, s.InsertSend(SendRecord{SendID: "old", ChatJID: ana, StartedAt: 10, Stage: "done", AutoReply: true}))
	ok(t, s.Close())
	rawExec(t, path, `DROP TABLE autoreply_approvals; DROP TABLE autoreply_consults`)

	m := reopenAt(t, path, 8)
	if n := must(m.CountOwnerApprovalsSince(0)); n != 0 {
		t.Fatalf("approvals %d", n)
	}
	if got := must(m.OpenConsult(ana, 0, 100)); got != "" {
		t.Fatalf("consult %q", got)
	}
	if got := must(m.GetSend("old")); got == nil || !got.AutoReply {
		t.Fatalf("an existing autoreply send survives: %+v", got)
	}
}

func TestFollowUps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wa.db")
	s := openAt(t, path)
	now := int64(1_000_000)
	for _, tok := range []string{"f1", "f2", "held", "reply"} {
		ok(t, s.InsertDraft(DraftRecord{ConfirmToken: tok, ChatJID: ana, PayloadJSON: "{}", CreatedAt: now, ExpiresAt: now + 100}))
	}
	followUp := AutoReplyGrant{FollowUp: true}
	must(s.ConsumeDraftAndInsertSend("f1", now, SendRecord{SendID: "f1", ChatJID: ana, StartedAt: now, Stage: "done",
		BubblesSent: domain.Ptr(1), AutoReply: true}, followUp))
	must(s.ConsumeDraftAndInsertSend("f2", now, SendRecord{SendID: "f2", ChatJID: bia, StartedAt: now + 10, Stage: "queued",
		BubblesSent: domain.Ptr(0), AutoReply: true}, followUp))
	must(s.ConsumeDraftAndInsertSend("held", now, SendRecord{SendID: "held", ChatJID: ana, StartedAt: now + 20, Stage: "cancelled",
		BubblesSent: domain.Ptr(0), AutoReply: true}, followUp))
	must(s.ConsumeDraftAndInsertSend("reply", now, SendRecord{SendID: "reply", ChatJID: ana, StartedAt: now + 30, Stage: "done",
		BubblesSent: domain.Ptr(1), AutoReply: true}))

	if n, oldest, err := s.CountFollowUpsSince("", 0); err != nil || n != 2 || oldest == nil || *oldest != now {
		t.Fatalf("all follow-ups: %d %v %v (a held one or a reply must not count)", n, oldest, err)
	}
	if n, _, _ := s.CountFollowUpsSince(ana, 0); n != 1 {
		t.Fatalf("follow-ups to ana %d", n)
	}
	if n, _, _ := s.CountFollowUpsSince("", now+5); n != 1 {
		t.Fatalf("follow-ups since %d", n)
	}
	if n := must(s.CountAutoReplySendsSince(0)); n != 4 {
		t.Fatalf("a follow-up is a send of the mode: %d", n)
	}

	ok(t, s.Close())
	r := openAt(t, path)
	if n, _, _ := r.CountFollowUpsSince(ana, 0); n != 1 {
		t.Fatal("follow-ups are forgotten after a restart")
	}
	ok(t, r.UpsertMessage(domain.StoredMessage{ID: "o1", ChatJID: ana, FromMe: true, TS: 60, Type: domain.TypeText, MediaState: domain.MediaNone}, "{}"))
	ok(t, r.UpsertMessage(domain.StoredMessage{ID: "i1", ChatJID: ana, TS: 70, Type: domain.TypeText, MediaState: domain.MediaNone}, "{}"))
	if ts := must(r.LastOutboundMessageAt(ana)); ts == nil || *ts != 60 {
		t.Fatalf("last outbound %v", ts)
	}
	if ts := must(r.LastOutboundMessageAt(bia)); ts != nil {
		t.Fatalf("last outbound of bia %v", *ts)
	}
}

func TestMigration10AddsFollowUps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v9.db")
	s := openAt(t, path)
	ok(t, s.Close())
	rawExec(t, path, `DROP TABLE autoreply_followups; DROP INDEX idx_autoreply_messages_ts;
		DROP INDEX idx_autoreply_consults_created`)

	m := reopenAt(t, path, 9)
	if n, _, err := m.CountFollowUpsSince("", 0); err != nil || n != 0 {
		t.Fatalf("follow-ups %d %v", n, err)
	}
	for _, index := range []string{"idx_autoreply_followups_chat", "idx_autoreply_followups_created",
		"idx_autoreply_messages_ts", "idx_autoreply_consults_created"} {
		var n int
		ok(t, m.r.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, index).Scan(&n))
		if n != 1 {
			t.Errorf("index %s missing", index)
		}
	}
}

func TestMigration14AddsAutoReactions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v13.db")
	s := openAt(t, path)
	ok(t, s.Close())
	rawExec(t, path, `DROP TABLE autoreply_reactions`)

	m := reopenAt(t, path, 13)
	if ts := must(m.LastAutoReactedMessageAt(ana)); ts != nil {
		t.Fatalf("last reacted %d", *ts)
	}
	if !must(m.ReserveAutoReaction("m1", ana, 100, 200)) || must(m.ReserveAutoReaction("m1", ana, 100, 300)) {
		t.Fatal("a message is reserved once")
	}
	if ts := must(m.LastAutoReactedMessageAt(ana)); ts == nil || *ts != 100 {
		t.Fatalf("last reacted %v", ts)
	}
	ok(t, m.ReleaseAutoReaction("m1"))
	if !must(m.ReserveAutoReaction("m1", ana, 100, 400)) {
		t.Fatal("a released message can be reserved again")
	}
}

// A follow-up that failed counts only once it delivered a bubble.
func TestFollowUpsThatFailed(t *testing.T) {
	s := openTest(t)
	now := int64(1_000_000)
	for i, sent := range []int{0, 1} {
		tok := []string{"none", "one"}[i]
		ok(t, s.InsertDraft(DraftRecord{ConfirmToken: tok, ChatJID: ana, PayloadJSON: "{}", CreatedAt: now, ExpiresAt: now + 100}))
		must(s.ConsumeDraftAndInsertSend(tok, now, SendRecord{SendID: tok, ChatJID: ana, StartedAt: now + int64(i), Stage: "failed",
			BubblesTotal: domain.Ptr(2), BubblesSent: domain.Ptr(sent), AutoReply: true}, AutoReplyGrant{FollowUp: true}))
	}
	if n, oldest, err := s.CountFollowUpsSince(ana, 0); err != nil || n != 1 || oldest == nil || *oldest != now+1 {
		t.Fatalf("failed follow-ups: %d %v %v (only the one that delivered a bubble counts)", n, oldest, err)
	}
}

func TestLastMessagesLeaveOutReactions(t *testing.T) {
	s := openTest(t)
	msg := func(id string, fromMe bool, ts int64, typ domain.MessageType) {
		ok(t, s.UpsertMessage(domain.StoredMessage{ID: id, ChatJID: ana, FromMe: fromMe, TS: ts, Type: typ, MediaState: domain.MediaNone}, "{}"))
	}
	msg("out", true, 10, domain.TypeText)
	msg("in", false, 20, domain.TypeText)
	msg("out-react", true, 30, domain.TypeReaction)
	msg("in-react", false, 40, domain.TypeReaction)
	if ts := must(s.LastOutboundMessageAt(ana)); ts == nil || *ts != 10 {
		t.Fatalf("last outbound %v", ts)
	}
	if ts := must(s.LastInboundMessageAt(ana)); ts == nil || *ts != 20 {
		t.Fatalf("last inbound %v", ts)
	}
}
