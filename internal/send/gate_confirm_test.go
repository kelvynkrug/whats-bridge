package send

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/config"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/whatsapp"
)

const destJID = "5551999998888@s.whatsapp.net"

func TestGateConfirmWithoutAcknowledgeKeepsTheTokenThenSendsOnce(t *testing.T) {
	e := newGateEnv(t, nil)
	d := e.draft(destJID, "hi, how are you?")
	if !hasItem(d.Warnings, domain.WarnNeverContacted) || !d.NeverContacted {
		t.Fatalf("warnings %v", d.Warnings)
	}

	_, _, err := e.gate.Confirm(context.Background(), d.ConfirmToken, false, nil, "test")
	ae := wantCode(t, err, "CONFIRMATION_REQUIRED")
	if ae.Status != 428 || !reflect.DeepEqual(ae.Detail, map[string]any{"missing": []string{"acknowledge:NEVER_CONTACTED"}}) {
		t.Fatalf("status %d detail %v", ae.Status, ae.Detail)
	}
	if st := e.draftStatus(d.ConfirmToken); st != "pending" {
		t.Fatalf("the token must survive the refusal, got %s", st)
	}

	sendID, eta, err := e.gate.Confirm(context.Background(), d.ConfirmToken, false, []string{"NEVER_CONTACTED"}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if eta != d.EstimatedDelayMs {
		t.Fatalf("eta %d, draft %d", eta, d.EstimatedDelayMs)
	}
	_, _, err = e.gate.Confirm(context.Background(), d.ConfirmToken, false, []string{"NEVER_CONTACTED"}, "test")
	wantCode(t, err, "DRAFT_NOT_FOUND")

	if st := e.waitSend(sendID); st != "done" {
		t.Fatalf("stage %s", st)
	}
	if got := e.conn.sentTexts(); !reflect.DeepEqual(got, []string{"hi, how are you?"}) {
		t.Fatalf("sent %v", got)
	}
}

func TestGateSameTokenConfirmedConcurrentlyOnlyOnce(t *testing.T) {
	e := newGateEnv(t, nil)
	d := e.draft(destJID, "second message")
	var wg sync.WaitGroup
	results := make([]error, 2)
	ids := make([]string, 2)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ids[i], _, results[i] = e.gate.Confirm(context.Background(), d.ConfirmToken, false, []string{"NEVER_CONTACTED"}, "test")
		}()
	}
	wg.Wait()
	ok := 0
	for i, err := range results {
		if err == nil {
			ok++
			if st := e.waitSend(ids[i]); st != "done" {
				t.Fatalf("stage %s", st)
			}
		} else {
			wantCode(t, err, "DRAFT_NOT_FOUND")
		}
	}
	if ok != 1 {
		t.Fatalf("%d confirms passed", ok)
	}
}

func TestGateQuietHoursRequireUrgent(t *testing.T) {
	now := time.Now()
	minute := now.Hour()*60 + now.Minute()
	e := newGateEnv(t, func(c *config.Config) {
		c.QuietHours = config.QuietHours{StartMinute: minute, EndMinute: (minute + 2) % 1440, Raw: "now"}
	})
	e.knownContact(destJID, "Ana")
	d := e.draft(destJID, "late message")
	if !hasItem(d.Warnings, domain.WarnQuietHours) {
		t.Fatalf("warnings %v", d.Warnings)
	}
	_, _, err := e.gate.Confirm(context.Background(), d.ConfirmToken, false, nil, "test")
	ae := wantCode(t, err, "CONFIRMATION_REQUIRED")
	if !reflect.DeepEqual(ae.Detail, map[string]any{"missing": []string{"urgent"}}) {
		t.Fatalf("detail %v", ae.Detail)
	}
	sendID, _, err := e.gate.Confirm(context.Background(), d.ConfirmToken, true, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	e.waitSend(sendID)
}

func TestGateTokenIsOpaqueAndRandom(t *testing.T) {
	e := newGateEnv(t, nil)
	e.knownContact(destJID, "Ana")
	e.knownContact(otherJID, "Caio")
	a := e.draft(destJID, "same text")
	b := e.draft(otherJID, "same text")
	if a.ConfirmToken == b.ConfirmToken || len(a.ConfirmToken) != 32 || strings.ContainsAny(a.ConfirmToken, "+/=") {
		t.Fatalf("tokens %q %q", a.ConfirmToken, b.ConfirmToken)
	}
	if len(DraftIDFor(a.ConfirmToken)) != 16 {
		t.Fatal("draft id is 16 hex")
	}
}

func TestGateDraftAlreadyPendingReturnsDraftIDNotToken(t *testing.T) {
	e := newGateEnv(t, nil)
	e.knownContact(destJID, "Ana")
	d := e.draft(destJID, "first")
	_, err := e.gate.Draft(context.Background(), domain.DraftInput{To: destJID, Text: domain.Ptr("second")}, "other-agent")
	ae := wantCode(t, err, "DRAFT_ALREADY_PENDING")
	if ae.Status != 409 {
		t.Fatalf("status %d", ae.Status)
	}
	if !reflect.DeepEqual(ae.Detail, map[string]any{"draftId": DraftIDFor(d.ConfirmToken)}) {
		t.Fatalf("detail %v", ae.Detail)
	}
	raw, _ := json.Marshal(ae.Detail)
	if strings.Contains(string(raw), d.ConfirmToken) || strings.Contains(ae.Message, d.ConfirmToken) {
		t.Fatal("the confirm token leaked in DRAFT_ALREADY_PENDING")
	}

	// The audit trail never stores the token either (the dashboard reads it).
	events, err := e.store.RecentAudit(50)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(events)
	if strings.Contains(string(raw), d.ConfirmToken) {
		t.Fatal("the confirm token leaked in the audit trail")
	}

	// Discarding frees the chat.
	if ok, err := e.gate.Discard(context.Background(), d.ConfirmToken, "test"); err != nil || !ok {
		t.Fatalf("discard %v %v", ok, err)
	}
	e.draft(destJID, "second")
}

func TestGateBlocklistAtDraftAndAtConfirm(t *testing.T) {
	e := newGateEnv(t, nil)
	_, err := e.gate.Draft(context.Background(), domain.DraftInput{To: "status@broadcast", Text: domain.Ptr("hi")}, "test")
	wantCode(t, err, "BLOCKED")
	_, err = e.gate.Draft(context.Background(), domain.DraftInput{To: "123@newsletter", Text: domain.Ptr("hi")}, "test")
	wantCode(t, err, "BLOCKED")

	// A gate whose blocklist clock can be moved past the cache TTL.
	clock := time.Now()
	var clockMu sync.Mutex
	bl := NewBlocklist(e.cfg.BlocklistPath)
	bl.now = func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return clock }
	g := NewGate(Deps{Conn: e.conn, Store: e.store, Audit: e.gate.audit, Config: e.cfg, Blocklist: bl})
	e.knownContact(destJID, "Ana")
	d, err := g.Draft(context.Background(), domain.DraftInput{To: destJID, Text: domain.Ptr("hi")}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.cfg.BlocklistPath, []byte(`{"jids":["`+destJID+`"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	clockMu.Lock()
	clock = clock.Add(time.Minute)
	clockMu.Unlock()
	_, _, err = g.Confirm(context.Background(), d.ConfirmToken, false, nil, "test")
	wantCode(t, err, "BLOCKED")
	if st := e.draftStatus(d.ConfirmToken); st != "pending" {
		t.Fatalf("a refusal never burns the token, got %s", st)
	}
	if res, err := g.IsBlocked(context.Background(), destJID); err != nil || !res.Blocked || res.Reason != BlockReasonFile {
		t.Fatalf("IsBlocked %+v", res)
	}
}

func TestGateDraftValidation(t *testing.T) {
	e := newGateEnv(t, nil)
	_, err := e.gate.Draft(context.Background(), domain.DraftInput{To: " ", Text: domain.Ptr("hi")}, "test")
	wantCode(t, err, "VALIDATION")
	_, err = e.gate.Draft(context.Background(), domain.DraftInput{To: destJID, Text: domain.Ptr("  ")}, "test")
	wantCode(t, err, "VALIDATION")
	_, err = e.gate.Draft(context.Background(), domain.DraftInput{To: destJID, MediaPath: domain.Ptr(filepath.Join(e.dir, "missing.jpg"))}, "test")
	wantCode(t, err, "MEDIA_NOT_FOUND")
	_, err = e.gate.Draft(context.Background(), domain.DraftInput{To: "Nobody", Text: domain.Ptr("hi")}, "test")
	wantCode(t, err, "NOT_FOUND")
	_, _, err = e.gate.Confirm(context.Background(), "nope", false, nil, "test")
	wantCode(t, err, "DRAFT_NOT_FOUND")
}

func TestGatePreviewResolvesContactAndMasksNumber(t *testing.T) {
	e := newGateEnv(t, nil)
	e.knownContact(destJID, "Ana Souza")
	d := e.draft("Ana Souza", "Chego às 21h.")
	if d.ChatJID != destJID || d.ResolvedName == nil || *d.ResolvedName != "Ana Souza" {
		t.Fatalf("draft %+v", d)
	}
	if d.MaskedNumber != "+55 51 ****-8888" {
		t.Fatalf("masked %q", d.MaskedNumber)
	}
	if d.LastContactAt == nil || d.NeverContacted || len(d.Warnings) != 0 {
		t.Fatalf("contact %+v", d)
	}
	if !reflect.DeepEqual(d.Bubbles, []string{"Chego às 21h."}) || d.MentionsPreview == nil || d.Action != domain.ActionSend {
		t.Fatalf("preview %+v", d)
	}
}

func TestGateAmbiguousContactNeverPicks(t *testing.T) {
	e := newGateEnv(t, nil)
	e.knownContact(destJID, "Bia Souza")
	e.knownContact(otherJID, "Bia Lima")
	_, err := e.gate.Draft(context.Background(), domain.DraftInput{To: "Bia", Text: domain.Ptr("hi")}, "test")
	ae := wantCode(t, err, "AMBIGUOUS_CONTACT")
	if c := ae.Detail.(map[string]any)["candidates"].([]domain.ContactMatch); len(c) != 2 {
		t.Fatalf("candidates %v", c)
	}
}

func TestGateQuoteMustExistAndBelongToTheChat(t *testing.T) {
	e := newGateEnv(t, nil)
	e.knownContact(destJID, "Ana")
	e.message("mine", destJID, 1, nil)
	e.message("elsewhere", otherJID, 1, func(m *domain.StoredMessage) { m.FromMe = false })

	_, err := e.gate.Draft(context.Background(), domain.DraftInput{To: destJID, Text: domain.Ptr("hi"), QuoteMessageID: domain.Ptr("nope")}, "test")
	wantCode(t, err, "QUOTE_NOT_FOUND")
	_, err = e.gate.Draft(context.Background(), domain.DraftInput{To: destJID, Text: domain.Ptr("hi"), QuoteMessageID: domain.Ptr("elsewhere")}, "test")
	wantCode(t, err, "QUOTE_WRONG_CHAT")

	d, err := e.gate.Draft(context.Background(), domain.DraftInput{
		To: destJID, Text: domain.Ptr("First sentence here. And a second one that keeps going for a while, long enough to split in two bubbles for sure, really."),
		QuoteMessageID: domain.Ptr("mine"),
	}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if d.QuotedPreview == nil || d.QuotedPreview.SenderName == nil || *d.QuotedPreview.SenderName != "you" {
		t.Fatalf("quoted %+v", d.QuotedPreview)
	}

	e.conn.set(func(f *fakeConn) { f.quotes["mine"] = &whatsapp.QuoteRef{ID: "mine", ChatJID: destJID, FromMe: true} })
	sendID, _, err := e.gate.Confirm(context.Background(), d.ConfirmToken, false, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	e.waitSend(sendID)
	e.conn.mu.Lock()
	quoted := append([]bool(nil), e.conn.textQuoted...)
	e.conn.mu.Unlock()
	if len(quoted) < 2 || !quoted[0] || quoted[1] {
		t.Fatalf("only the first bubble quotes: %v", quoted)
	}
}

func TestGateMentionsOnlyGroupMembers(t *testing.T) {
	const group = "120363000000000001@g.us"
	const allan = "5551999998888@s.whatsapp.net"
	const ana1 = "5551977776666@s.whatsapp.net"
	const ana2 = "5551966665555@s.whatsapp.net"
	e := newGateEnv(t, nil)
	e.knownContact(group, "Family")
	e.knownContact(destJID, "Ana")
	members := []domain.GroupParticipant{
		{GroupJID: group, JID: allan, Name: domain.Ptr("Allan")},
		{GroupJID: group, JID: ana1, Name: domain.Ptr("Ana Paula")},
		{GroupJID: group, JID: ana2, Name: domain.Ptr("Ana Clara")},
	}
	if err := e.store.ReplaceGroupParticipants(group, members, nowMs()); err != nil {
		t.Fatal(err)
	}
	draft := func(to string, mentions ...string) (domain.SendDraft, error) {
		return e.gate.Draft(context.Background(), domain.DraftInput{To: to, Text: domain.Ptr("@Allan bom dia"), Mentions: mentions}, "test")
	}

	_, err := draft(destJID, "Allan")
	wantCode(t, err, "MENTION_NOT_GROUP_CHAT")
	_, err = draft(group, "Allan")
	wantCode(t, err, "GROUP_NOT_SYNCED")

	e.conn.set(func(f *fakeConn) { f.participants = members })
	_, err = draft(group, "Zé")
	ae := wantCode(t, err, "MENTION_NOT_IN_GROUP")
	if ae.Detail.(map[string]any)["groupMembers"] != 3 {
		t.Fatalf("detail %v", ae.Detail)
	}
	_, err = draft(group, "Ana")
	wantCode(t, err, "MENTION_AMBIGUOUS")

	d, err := draft(group, "Allan")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(d.Bubbles, []string{"@5551999998888 bom dia"}) {
		t.Fatalf("bubbles %v", d.Bubbles)
	}
	if len(d.MentionsPreview) != 1 || d.MentionsPreview[0].JID != allan || d.MentionsPreview[0].Placeholder != "@5551999998888" {
		t.Fatalf("mentions %+v", d.MentionsPreview)
	}
	if !hasItem(d.Warnings, domain.WarnGroupChat) {
		t.Fatalf("warnings %v", d.Warnings)
	}
	sendID, _, err := e.gate.Confirm(context.Background(), d.ConfirmToken, false, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	e.waitSend(sendID)
	e.conn.mu.Lock()
	got := e.conn.textMentions
	e.conn.mu.Unlock()
	if !reflect.DeepEqual(got, [][]string{{allan}}) {
		t.Fatalf("mentioned %v", got)
	}
}

func TestGateMediaSend(t *testing.T) {
	e := newGateEnv(t, nil)
	e.knownContact(destJID, "Ana")
	path := filepath.Join(t.TempDir(), "photo.jpg")
	if err := os.WriteFile(path, []byte("jpeg"), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := e.gate.Draft(context.Background(), domain.DraftInput{To: destJID, MediaPath: &path, Caption: domain.Ptr("beach")}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Bubbles) != 0 || d.MediaPath == nil {
		t.Fatalf("draft %+v", d)
	}
	sendID, _, err := e.gate.Confirm(context.Background(), d.ConfirmToken, false, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	if st := e.waitSend(sendID); st != "done" {
		t.Fatalf("stage %s", st)
	}
	if got := e.conn.snapshotCalls(); !reflect.DeepEqual(got, []string{"media", "offline"}) {
		t.Fatalf("calls %v", got)
	}
}

func TestGateSendShowsNoTypingAndEndsOffline(t *testing.T) {
	e := newGateEnv(t, nil)
	e.knownContact(destJID, "Ana")
	d := e.draft(destJID, "hi, how are you?")
	sendID, _, err := e.gate.Confirm(context.Background(), d.ConfirmToken, false, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	if st := e.waitSend(sendID); st != "done" {
		t.Fatalf("stage %s", st)
	}
	waitFor(t, func() bool { return len(e.conn.snapshotCalls()) == 2 })
	if got := e.conn.snapshotCalls(); !reflect.DeepEqual(got, []string{"text hi, how are you?", "offline"}) {
		t.Fatalf("calls %v", got)
	}
}

func TestGateFailedSendIsRecordedAndEndsOffline(t *testing.T) {
	e := newGateEnv(t, nil)
	e.knownContact(destJID, "Ana")
	e.conn.set(func(f *fakeConn) { f.sendErr = errTest })
	d := e.draft(destJID, "hi")
	sendID, _, err := e.gate.Confirm(context.Background(), d.ConfirmToken, false, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	if st := e.waitSend(sendID); st != "failed" {
		t.Fatalf("stage %s", st)
	}
	waitFor(t, func() bool { return len(e.conn.snapshotCalls()) == 1 })
	if got := e.conn.snapshotCalls(); !reflect.DeepEqual(got, []string{"offline"}) {
		t.Fatalf("calls %v", got)
	}
}

func hasItem[T comparable](s []T, v T) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// With WA_SEND_TYPING the recipient sees "typing" before the bubble, then a pause, and the
// send still ends offline so the phone notifies again.
func TestGateSendTypingWhenEnabled(t *testing.T) {
	e := newGateEnv(t, func(c *config.Config) { c.SendTyping = true })
	e.knownContact(destJID, "Ana")
	d := e.draft(destJID, "hi, how are you?")
	sendID, _, err := e.gate.Confirm(context.Background(), d.ConfirmToken, false, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	if st := e.waitSend(sendID); st != "done" {
		t.Fatalf("stage %s", st)
	}
	waitFor(t, func() bool { return hasItem(e.conn.snapshotCalls(), "offline") })
	calls := e.conn.snapshotCalls()
	typing, text, paused, offline := -1, -1, -1, -1
	for i, c := range calls {
		switch {
		case c == "typing:"+destJID+":true" && typing < 0:
			typing = i
		case c == "text hi, how are you?":
			text = i
		case c == "typing:"+destJID+":false":
			paused = i
		case c == "offline":
			offline = i
		}
	}
	if typing < 0 || text < typing || paused < text || offline < paused {
		t.Fatalf("want typing, text, pause, offline in order; got %v", calls)
	}
}
