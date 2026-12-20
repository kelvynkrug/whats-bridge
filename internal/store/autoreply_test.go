package store

import (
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
