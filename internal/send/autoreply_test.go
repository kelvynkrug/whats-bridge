package send

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/config"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/store"
)

const (
	customer    = "5551988887777@s.whatsapp.net"
	customerLID = "333333333333333@lid"
)

func autoConfig() config.AutoReply {
	return config.AutoReply{
		Enabled:         true,
		PerHour:         60,
		PerDay:          300,
		ChatMinInterval: 20 * time.Second,
		InboundWindow:   10 * time.Minute,
		MaxChars:        1500,
		TakeoverPause:   12 * time.Hour,

		ApprovalWindow:       30 * time.Minute,
		ApprovalConversation: 24 * time.Hour,
	}
}

type autoEnv struct {
	*gateEnv
	auto *AutoReply
}

// newAutoEnv is a gate env with the mode on, a known customer who wrote a minute ago, and a
// connection that stores what it sends, like the real one.
func newAutoEnv(t *testing.T, adjust func(c *config.AutoReply)) *autoEnv {
	t.Helper()
	e := newGateEnv(t, nil)
	cfg := autoConfig()
	if adjust != nil {
		adjust(&cfg)
	}
	e.conn.set(func(f *fakeConn) {
		f.record = func(chat, id, text string) {
			m := domain.StoredMessage{ID: id, ChatJID: chat, FromMe: true, TS: time.Now().UnixMilli(),
				Type: domain.TypeText, Text: domain.Ptr(text), MediaState: domain.MediaNone}
			if err := e.store.UpsertMessage(m, "{}"); err != nil {
				t.Error(err)
			}
		}
	})
	e.knownContact(customer, "Cliente")
	ae := &autoEnv{gateEnv: e, auto: NewAutoReply(e.gate, cfg)}
	ae.inbound("in-1", customer, 1)
	return ae
}

func (e *autoEnv) inbound(id, chat string, minutesAgo float64) {
	e.t.Helper()
	e.message(id, chat, minutesAgo, func(m *domain.StoredMessage) {
		m.FromMe = false
		m.SenderJID = domain.Ptr(chat)
	})
}

func (e *autoEnv) reply(chat, text string) (string, error) {
	sendID, _, err := e.auto.Reply(context.Background(), domain.AutoReplyInput{ChatJID: chat, Text: text})
	return sendID, err
}

// pastAutoSend records a finished send of the mode.
func (e *autoEnv) pastAutoSend(chat string, startedAt int64, stage string) {
	e.t.Helper()
	err := e.store.InsertSend(store.SendRecord{
		SendID: fmt.Sprintf("auto-%d", time.Now().UnixNano()), ChatJID: chat, Agent: domain.Ptr(AutoReplyAgent),
		StartedAt: startedAt, FinishedAt: domain.Ptr(startedAt + 1000), Stage: stage,
		BubblesTotal: domain.Ptr(1), BubblesSent: domain.Ptr(1), MessageIDsJSON: domain.Ptr("[]"), AutoReply: true,
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

// audits lists the audit events of an action, newest first.
func (e *autoEnv) audits(action domain.AuditAction) []domain.AuditEvent {
	e.t.Helper()
	all, err := e.store.RecentAudit(500)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []domain.AuditEvent
	for _, a := range all {
		if a.Action == action {
			out = append(out, a)
		}
	}
	// Events of the same millisecond come in any order from the store: the id breaks the tie,
	// as a number, with an event without id after the others.
	id := func(a domain.AuditEvent) int64 {
		if a.ID == nil {
			return -1
		}
		return *a.ID
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].TS != out[j].TS {
			return out[i].TS > out[j].TS
		}
		return id(out[i]) > id(out[j])
	})
	return out
}

func (e *autoEnv) wantRefused(err error, code string) {
	e.t.Helper()
	wantCode(e.t, err, code)
	refused := e.audits(domain.AuditAutoReplyRefused)
	if len(refused) == 0 || refused[0].Detail["code"] != code {
		e.t.Fatalf("no autoreply.refused with %s in the audit: %+v", code, refused)
	}
}

func TestAutoReplySendsThroughTheGate(t *testing.T) {
	e := newAutoEnv(t, nil)
	sendID, etaMs, err := e.auto.Reply(context.Background(), domain.AutoReplyInput{
		ChatJID: customer, Text: "Oi, já te ajudo", ReplyToMessageID: domain.Ptr("in-1"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if sendID == "" || etaMs < 0 {
		t.Fatalf("sendId %q etaMs %d", sendID, etaMs)
	}
	if st := e.waitSend(sendID); st != "done" {
		t.Fatalf("stage %s", st)
	}
	row := e.send(sendID)
	if !row.AutoReply || row.Agent == nil || *row.Agent != AutoReplyAgent {
		t.Fatalf("send row %+v", row)
	}
	if got := e.conn.sentTexts(); len(got) != 1 || got[0] != "Oi, já te ajudo" {
		t.Fatalf("sent %v", got)
	}
	if ok, err := e.store.IsAutoReplyMessage("id-1"); err != nil || !ok {
		t.Fatalf("the sent message is not recorded as the mode's: %v %v", ok, err)
	}
	sent := e.audits(domain.AuditAutoReplySent)
	if len(sent) != 1 || sent[0].Detail["sendId"] != sendID || sent[0].Detail["replyToMessageId"] != "in-1" {
		t.Fatalf("autoreply.sent %+v", sent)
	}
	confirmed := e.audits(domain.AuditSendConfirmed)
	if len(confirmed) != 1 || confirmed[0].Agent != AutoReplyAgent {
		t.Fatalf("send.confirmed %+v", confirmed)
	}
	if n, _ := e.store.CountSendsSince(0); n != 0 {
		t.Fatalf("the gate's hourly counter took the reply: %d", n)
	}
	if len(e.audits(domain.AuditAutoReplyTakeover)) != 0 {
		t.Fatal("the mode's own reply counted as a takeover")
	}
	for _, s := range e.audits(domain.AuditSendCancelled) {
		t.Fatalf("unexpected send.cancelled %+v", s)
	}
}

func TestAutoReplyOwnRepliesNeverPauseTheChat(t *testing.T) {
	e := newAutoEnv(t, func(c *config.AutoReply) { c.ChatMinInterval = 0 })
	first, err := e.reply(customer, "primeira")
	if err != nil {
		t.Fatal(err)
	}
	e.waitSend(first)
	e.inbound("in-2", customer, 0)
	second, err := e.reply(customer, "segunda")
	if err != nil {
		t.Fatalf("second reply after the customer answered: %v", err)
	}
	e.waitSend(second)
}

func TestAutoReplyRefusals(t *testing.T) {
	cases := []struct {
		name  string
		setup func(e *autoEnv)
		in    domain.AutoReplyInput
		code  string
	}{
		{"group", nil, domain.AutoReplyInput{ChatJID: "120363000000000001@g.us", Text: "oi"}, "AUTOREPLY_NOT_DIRECT_CHAT"},
		{"status", nil, domain.AutoReplyInput{ChatJID: "status@broadcast", Text: "oi"}, "AUTOREPLY_NOT_DIRECT_CHAT"},
		{"broadcast", nil, domain.AutoReplyInput{ChatJID: "1234@broadcast", Text: "oi"}, "AUTOREPLY_NOT_DIRECT_CHAT"},
		{"newsletter", nil, domain.AutoReplyInput{ChatJID: "120363000000000002@newsletter", Text: "oi"}, "AUTOREPLY_NOT_DIRECT_CHAT"},
		{"empty text", nil, domain.AutoReplyInput{ChatJID: customer, Text: "  \n "}, "AUTOREPLY_TEXT_EMPTY"},
		{"long text", nil, domain.AutoReplyInput{ChatJID: customer, Text: strings.Repeat("á", 1501)}, "AUTOREPLY_TEXT_TOO_LONG"},
		{"latest is the mode's own reply", func(e *autoEnv) {
			e.message("auto-out", customer, 0.5, nil)
			if err := e.store.InsertAutoReplyMessage("auto-out", customer, "s", time.Now().UnixMilli()); err != nil {
				e.t.Fatal(err)
			}
		}, domain.AutoReplyInput{ChatJID: customer, Text: "oi"}, "AUTOREPLY_NOT_INBOUND"},
		{"no messages", nil, domain.AutoReplyInput{ChatJID: "5551911112222@s.whatsapp.net", Text: "oi"}, "AUTOREPLY_NOT_INBOUND"},
		{"stale inbound", func(e *autoEnv) { e.inbound("in-1", customer, 11) },
			domain.AutoReplyInput{ChatJID: customer, Text: "oi"}, "AUTOREPLY_INBOUND_STALE"},
		{"human answered", func(e *autoEnv) { e.message("out-1", customer, 0.5, nil) },
			domain.AutoReplyInput{ChatJID: customer, Text: "oi"}, "AUTOREPLY_TAKEOVER"},
		{"reply in another chat", func(e *autoEnv) {
			e.inbound("elsewhere", "5551933334444@s.whatsapp.net", 1)
		}, domain.AutoReplyInput{ChatJID: customer, Text: "oi", ReplyToMessageID: domain.Ptr("elsewhere")}, "AUTOREPLY_REPLY_WRONG_CHAT"},
		{"reply not found", nil, domain.AutoReplyInput{ChatJID: customer, Text: "oi", ReplyToMessageID: domain.Ptr("nope")}, "AUTOREPLY_REPLY_NOT_FOUND"},
		{"blocked", func(e *autoEnv) { e.block(`"` + customer + `"`) },
			domain.AutoReplyInput{ChatJID: customer, Text: "oi"}, "AUTOREPLY_BLOCKED"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newAutoEnv(t, nil)
			if tc.setup != nil {
				tc.setup(e)
			}
			_, _, err := e.auto.Reply(context.Background(), tc.in)
			e.wantRefused(err, tc.code)
			if got := e.conn.sentTexts(); len(got) != 0 {
				t.Fatalf("sent %v", got)
			}
		})
	}
}

func TestAutoReplyDisabledAndPaused(t *testing.T) {
	e := newAutoEnv(t, func(c *config.AutoReply) { c.Enabled = false })
	_, err := e.reply(customer, "oi")
	e.wantRefused(err, "AUTOREPLY_DISABLED")
	wantCode(t, e.auto.Resume(context.Background(), "cli"), "AUTOREPLY_DISABLED")

	e = newAutoEnv(t, nil)
	if err := e.auto.Pause(context.Background(), "cli"); err != nil {
		t.Fatal(err)
	}
	_, err = e.reply(customer, "oi")
	e.wantRefused(err, "AUTOREPLY_PAUSED")
}

func TestAutoReplyGlobalPauseSurvivesARestart(t *testing.T) {
	e := newAutoEnv(t, nil)
	if err := e.auto.Pause(context.Background(), "cli"); err != nil {
		t.Fatal(err)
	}
	if p := e.audits(domain.AuditAutoReplyPaused); len(p) != 1 || p[0].Agent != "cli" || p[0].Detail["reason"] != PauseManual {
		t.Fatalf("autoreply.paused %+v", p)
	}
	restarted := NewAutoReply(e.gate, autoConfig())
	_, _, err := restarted.Reply(context.Background(), domain.AutoReplyInput{ChatJID: customer, Text: "oi"})
	wantCode(t, err, "AUTOREPLY_PAUSED")
	st, _, err := restarted.Status(context.Background(), "")
	if err != nil || !st.Paused || st.Active || st.PausedReason == nil || *st.PausedReason != PauseManual {
		t.Fatalf("status %+v %v", st, err)
	}

	if err := restarted.Resume(context.Background(), "cli"); err != nil {
		t.Fatal(err)
	}
	if len(e.audits(domain.AuditAutoReplyResumed)) != 1 {
		t.Fatal("no autoreply.resumed")
	}
	sendID, _, err := restarted.Reply(context.Background(), domain.AutoReplyInput{ChatJID: customer, Text: "oi"})
	if err != nil {
		t.Fatal(err)
	}
	e.waitSend(sendID)
}

func TestAutoReplyDiscardsQuietHoursAndNewContactDrafts(t *testing.T) {
	e := newAutoEnv(t, nil)
	qh, err := config.ParseQuietHours("00:00-23:59")
	if err != nil {
		t.Fatal(err)
	}
	e.cfg.QuietHours = qh
	_, err = e.reply(customer, "oi")
	e.wantRefused(err, "AUTOREPLY_QUIET_HOURS")
	if pending, _ := e.store.ListPendingDrafts(time.Now().UnixMilli()); len(pending) != 0 {
		t.Fatalf("the draft stayed pending: %d", len(pending))
	}

	e = newAutoEnv(t, nil)
	stranger := "5551955556666@s.whatsapp.net"
	e.inbound("in-stranger", stranger, 1)
	_, err = e.reply(stranger, "oi")
	e.wantRefused(err, "AUTOREPLY_NEW_CONTACT")
	if pending, _ := e.store.ListPendingDrafts(time.Now().UnixMilli()); len(pending) != 0 {
		t.Fatalf("the draft stayed pending: %d", len(pending))
	}
	if got := e.conn.sentTexts(); len(got) != 0 {
		t.Fatalf("sent %v", got)
	}
}

func TestAutoReplyOwnLimits(t *testing.T) {
	e := newAutoEnv(t, func(c *config.AutoReply) { c.PerHour = 2 })
	e.pastAutoSend(otherJID, nowMs()-50*60_000, "done")
	e.pastAutoSend(otherJID, nowMs()-10*60_000, "done")
	_, err := e.reply(customer, "oi")
	e.wantRefused(err, "RATE_LIMITED")
	detail := wantRateLimited(t, err, ScopeAutoHour)
	if retry, ok := detail["retryAfterMs"].(int64); !ok || retry <= 0 || retry > 10*60_000+1000 {
		t.Fatalf("retryAfterMs %v", detail["retryAfterMs"])
	}
	if refused := e.audits(domain.AuditAutoReplyRefused); refused[0].Detail["scope"] != ScopeAutoHour {
		t.Fatalf("audit scope %+v", refused[0].Detail)
	}

	e = newAutoEnv(t, func(c *config.AutoReply) { c.PerHour, c.PerDay = 10, 2 })
	e.pastAutoSend(otherJID, nowMs()-5*hourMs, "done")
	e.pastAutoSend(otherJID, nowMs()-20*hourMs, "done")
	_, err = e.reply(customer, "oi")
	wantRateLimited(t, err, ScopeAutoDay)

	e = newAutoEnv(t, nil)
	e.pastAutoSend(customer, nowMs()-5000, "done")
	_, err = e.reply(customer, "oi")
	detail = wantRateLimited(t, err, ScopeAutoChat)
	if retry, ok := detail["retryAfterMs"].(int64); !ok || retry < 14_000 || retry > 15_000 {
		t.Fatalf("retryAfterMs %v", detail["retryAfterMs"])
	}
}

func TestAutoReplySkipsTheGateHourlyLimitButNotTheChatInterval(t *testing.T) {
	e := newAutoEnv(t, nil)
	e.cfg.SendsPerHour, e.cfg.SendsPerDay = 1, 1
	e.pastSend(otherJID, nowMs()-60_000, false)
	sendID, err := e.reply(customer, "oi")
	if err != nil {
		t.Fatalf("the gate's hourly limit stopped the mode: %v", err)
	}
	e.waitSend(sendID)

	e = newAutoEnv(t, nil)
	e.cfg.ChatMinInterval = time.Minute
	e.pastSend(customer, nowMs()-1000, false)
	_, err = e.reply(customer, "oi")
	e.wantRefused(err, "RATE_LIMITED")
	wantRateLimited(t, err, ScopeChat)
	if pending, _ := e.store.ListPendingDrafts(time.Now().UnixMilli()); len(pending) != 0 {
		t.Fatalf("the draft stayed pending: %d", len(pending))
	}
}

func TestAutoReplySendsDoNotCountInTheGateLimits(t *testing.T) {
	e := newAutoEnv(t, nil)
	e.cfg.SendsPerHour = 1
	sendID, err := e.reply(customer, "oi")
	if err != nil {
		t.Fatal(err)
	}
	e.waitSend(sendID)
	e.knownContact(knownJID, "Bia")
	if d := e.draft(knownJID, "oi"); d.ConfirmToken == "" {
		t.Fatal("no token")
	}
}

func TestAutoReplyDraftOnlyConfirmsThroughTheMode(t *testing.T) {
	e := newAutoEnv(t, nil)
	d, err := e.gate.DraftAutoReply(context.Background(), customer, "oi", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = e.gate.Confirm(context.Background(), d.ConfirmToken, true, []string{"NEVER_CONTACTED"}, "agent")
	wantCode(t, err, "DRAFT_NOT_FOUND")
	_, _, err = e.gate.ConfirmByID(context.Background(), DraftIDFor(d.ConfirmToken), true, nil, "dashboard")
	wantCode(t, err, "DRAFT_NOT_FOUND")
	if st := e.draftStatus(d.ConfirmToken); st != store.DraftPending {
		t.Fatalf("status %s", st)
	}
}

func TestAutoReplyTakeoverFromThePhone(t *testing.T) {
	e := newAutoEnv(t, nil)
	e.message("phone-1", customer, 2, nil)
	m, err := e.store.GetMessage("phone-1")
	if err != nil || m == nil {
		t.Fatal(err)
	}
	e.auto.ObserveMessage(*m)
	e.message("phone-2", customer, 1.5, nil)
	m2, _ := e.store.GetMessage("phone-2")
	e.auto.ObserveMessage(*m2)
	takeovers := e.audits(domain.AuditAutoReplyTakeover)
	if len(takeovers) != 1 || takeovers[0].Detail["source"] != "whatsapp" || takeovers[0].Detail["messageId"] != "phone-1" {
		t.Fatalf("autoreply.takeover %+v", takeovers)
	}

	e.inbound("in-2", customer, 1)
	_, err = e.reply(customer, "oi")
	e.wantRefused(err, "AUTOREPLY_TAKEOVER")
	until := wantCode(t, err, "AUTOREPLY_TAKEOVER").Detail.(map[string]any)["pausedUntil"].(*int64)
	if want := m2.TS + 12*hourMs; *until != want {
		t.Fatalf("pausedUntil %d, want %d (12h after the last human message)", *until, want)
	}
}

func TestAutoReplyTakeoverFromTheDashboard(t *testing.T) {
	e := newAutoEnv(t, nil)
	d := e.draft(customer, "eu respondo")
	sendID, _, err := e.gate.ConfirmByID(context.Background(), DraftIDFor(d.ConfirmToken), false, nil, "dashboard")
	if err != nil {
		t.Fatal(err)
	}
	e.waitSend(sendID)
	deadline := time.Now().Add(5 * time.Second)
	for len(e.audits(domain.AuditAutoReplyTakeover)) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	takeovers := e.audits(domain.AuditAutoReplyTakeover)
	if len(takeovers) != 1 || takeovers[0].Detail["source"] != "gate" || takeovers[0].Detail["agent"] != "dashboard" {
		t.Fatalf("autoreply.takeover %+v", takeovers)
	}
	e.inbound("in-2", customer, 0)
	_, err = e.reply(customer, "oi")
	e.wantRefused(err, "AUTOREPLY_TAKEOVER")
}

func TestAutoReplyTakeoverEndsAfterThePause(t *testing.T) {
	e := newAutoEnv(t, func(c *config.AutoReply) { c.TakeoverPause = time.Hour })
	e.message("phone-old", customer, 61, nil)
	sendID, err := e.reply(customer, "oi")
	if err != nil {
		t.Fatalf("an old takeover still pauses: %v", err)
	}
	e.waitSend(sendID)
}

func TestAutoReplyManualChatPause(t *testing.T) {
	e := newAutoEnv(t, nil)
	ctx := context.Background()
	view, err := e.auto.PauseChat(ctx, customer, nil, "cli")
	if err != nil || !view.Paused || *view.Reason != PauseManual || view.PausedUntil != nil {
		t.Fatalf("pause %+v %v", view, err)
	}
	_, err = e.reply(customer, "oi")
	e.wantRefused(err, "AUTOREPLY_CHAT_PAUSED")
	st, chat, err := e.auto.Status(ctx, customer)
	if err != nil || len(st.PausedChats) != 1 || chat == nil || !chat.Paused {
		t.Fatalf("status %+v chat %+v %v", st, chat, err)
	}

	if view, err = e.auto.ResumeChat(ctx, customer, "cli"); err != nil || view.Paused {
		t.Fatalf("resume %+v %v", view, err)
	}
	sendID, err := e.reply(customer, "oi")
	if err != nil {
		t.Fatal(err)
	}
	e.waitSend(sendID)

	e = newAutoEnv(t, nil)
	if _, err := e.auto.PauseChat(ctx, customer, domain.Ptr[int64](1), "cli"); err != nil {
		t.Fatal(err)
	}
	_, err = e.reply(customer, "oi")
	until := wantCode(t, err, "AUTOREPLY_CHAT_PAUSED").Detail.(map[string]any)["pausedUntil"].(*int64)
	if left := *until - nowMs(); left <= 0 || left > 60_000 {
		t.Fatalf("paused for %dms", left)
	}
	if _, err := e.auto.PauseChat(ctx, "120363000000000001@g.us", nil, "cli"); err == nil {
		t.Fatal("paused a group")
	}
}

func TestAutoReplyResumeChatClearsATakeover(t *testing.T) {
	e := newAutoEnv(t, nil)
	e.message("phone-1", customer, 2, nil)
	e.inbound("in-2", customer, 1)
	_, err := e.reply(customer, "oi")
	wantCode(t, err, "AUTOREPLY_TAKEOVER")
	if _, err := e.auto.ResumeChat(context.Background(), customer, "cli"); err != nil {
		t.Fatal(err)
	}
	sendID, err := e.reply(customer, "oi")
	if err != nil {
		t.Fatalf("still paused after resume: %v", err)
	}
	e.waitSend(sendID)
}

func TestAutoReplyFollowsTheCanonicalChat(t *testing.T) {
	e := newAutoEnv(t, nil)
	e.conn.set(func(f *fakeConn) { f.lids = map[string]string{customer: customerLID} })
	e.knownContact(customerLID, "Cliente")
	e.inbound("in-lid", customerLID, 0.5)
	sendID, err := e.reply(customer, "oi")
	if err != nil {
		t.Fatal(err)
	}
	if e.send(sendID).ChatJID != customerLID {
		t.Fatalf("chat %s", e.send(sendID).ChatJID)
	}
	e.waitSend(sendID)
}

func TestAutoReplyPausesItselfAfterSendFailures(t *testing.T) {
	e := newAutoEnv(t, func(c *config.AutoReply) { c.ChatMinInterval = 0 })
	for range 4 {
		e.pastAutoSend(otherJID, nowMs()-60_000, "done")
	}
	e.conn.set(func(f *fakeConn) { f.sendErr = errors.New("socket closed") })

	first, err := e.reply(customer, "oi")
	if err != nil {
		t.Fatal(err)
	}
	if st := e.waitSend(first); st != "failed" {
		t.Fatalf("stage %s", st)
	}
	time.Sleep(50 * time.Millisecond)
	if st, _ := e.store.GetAutoReplyState(); st.Paused {
		t.Fatal("paused at 1 failure in 5 (20%)")
	}

	second, err := e.reply(customer, "oi")
	if err != nil {
		t.Fatal(err)
	}
	e.waitSend(second)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if st, _ := e.store.GetAutoReplyState(); st.Paused {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	st, _ := e.store.GetAutoReplyState()
	if !st.Paused || st.Reason == nil || *st.Reason != PauseSendFailures {
		t.Fatalf("state %+v", st)
	}
	paused := e.audits(domain.AuditAutoReplyPaused)
	if len(paused) != 1 || paused[0].Detail["reason"] != PauseSendFailures {
		t.Fatalf("autoreply.paused %+v", paused)
	}
	_, err = e.reply(customer, "oi")
	wantCode(t, err, "AUTOREPLY_PAUSED")
}

func TestAutoReplyRefusalsDoNotPauseTheMode(t *testing.T) {
	e := newAutoEnv(t, nil)
	for range 10 {
		_, err := e.reply("120363000000000001@g.us", "oi")
		wantCode(t, err, "AUTOREPLY_NOT_DIRECT_CHAT")
	}
	st, _, err := e.auto.Status(context.Background(), "")
	if err != nil || !st.Active || st.Counters.RefusedLastHour != 10 {
		t.Fatalf("status %+v %v", st, err)
	}
}

// holdTurn keeps the gate's turn, so every confirmed send waits in the queue until the
// returned release runs.
func (e *autoEnv) holdTurn() (release func()) {
	e.gate.turn <- struct{}{}
	var once bool
	return func() {
		if !once {
			once = true
			<-e.gate.turn
		}
	}
}

func (e *autoEnv) wantHeld(sendID string) {
	e.t.Helper()
	if st := e.waitSend(sendID); st != "cancelled" {
		e.t.Fatalf("stage %s, want cancelled", st)
	}
	if got := e.conn.sentTexts(); len(got) != 0 {
		e.t.Fatalf("sent %v", got)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		for _, c := range e.audits(domain.AuditSendCancelled) {
			if c.Detail["sendId"] == sendID && c.Detail["reason"] == "autoreply_held" {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.t.Fatalf("no send.cancelled with reason autoreply_held: %+v", e.audits(domain.AuditSendCancelled))
}

func TestAutoReplyPauseCancelsQueuedReplies(t *testing.T) {
	e := newAutoEnv(t, nil)
	release := e.holdTurn()
	defer release()
	sendID, err := e.reply(customer, "oi")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.auto.Pause(context.Background(), "cli"); err != nil {
		t.Fatal(err)
	}
	release()
	e.wantHeld(sendID)
	if p := e.audits(domain.AuditAutoReplyPaused); len(p) != 1 || p[0].Detail["cancelled"] != float64(1) {
		t.Fatalf("autoreply.paused %+v", p)
	}
}

func TestAutoReplyQueuedReplyRechecksBeforeSending(t *testing.T) {
	e := newAutoEnv(t, nil)
	release := e.holdTurn()
	defer release()
	sendID, err := e.reply(customer, "oi")
	if err != nil {
		t.Fatal(err)
	}
	// Paused behind the gate's back: only the check before the first bubble sees it.
	if err := e.store.SetAutoReplyState(true, domain.Ptr(PauseManual), nowMs()); err != nil {
		t.Fatal(err)
	}
	release()
	e.wantHeld(sendID)
}

func TestAutoReplyTakeoverCancelsQueuedReplies(t *testing.T) {
	e := newAutoEnv(t, nil)
	release := e.holdTurn()
	defer release()
	sendID, err := e.reply(customer, "oi")
	if err != nil {
		t.Fatal(err)
	}
	e.message("phone-1", customer, 0, nil)
	m, _ := e.store.GetMessage("phone-1")
	e.auto.ObserveMessage(*m)
	release()
	e.wantHeld(sendID)
	if len(e.audits(domain.AuditAutoReplyTakeover)) != 1 {
		t.Fatal("no autoreply.takeover")
	}
}

func TestAutoReplyManualChatPauseCancelsQueuedReplies(t *testing.T) {
	e := newAutoEnv(t, nil)
	release := e.holdTurn()
	defer release()
	sendID, err := e.reply(customer, "oi")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.auto.PauseChat(context.Background(), customer, nil, "cli"); err != nil {
		t.Fatal(err)
	}
	release()
	e.wantHeld(sendID)
}

func TestAutoReplyAnswersAMessageOnce(t *testing.T) {
	e := newAutoEnv(t, func(c *config.AutoReply) { c.ChatMinInterval = 0 })
	release := e.holdTurn()
	defer release()
	first, err := e.reply(customer, "oi")
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.reply(customer, "oi de novo")
	e.wantRefused(err, "AUTOREPLY_ALREADY_ANSWERED")
	release()
	if st := e.waitSend(first); st != "done" {
		t.Fatalf("stage %s", st)
	}
	if got := e.conn.sentTexts(); len(got) != 1 {
		t.Fatalf("sent %v", got)
	}

	// A late inbound older than the reply already answered, even stored after it.
	e.inbound("in-late", customer, 0.9)
	if err := e.store.UpsertMessage(domain.StoredMessage{ID: "id-1", ChatJID: customer, FromMe: true, TS: nowMs() - 120_000,
		Type: domain.TypeText, Text: domain.Ptr("oi"), MediaState: domain.MediaNone}, "{}"); err != nil {
		t.Fatal(err)
	}
	_, err = e.reply(customer, "oi")
	e.wantRefused(err, "AUTOREPLY_ALREADY_ANSWERED")

	e.inbound("in-2", customer, 0)
	second, err := e.reply(customer, "e agora")
	if err != nil {
		t.Fatalf("a new message from the person must be answerable: %v", err)
	}
	e.waitSend(second)
}

func TestAutoReplyFailedReplyCanBeRetried(t *testing.T) {
	e := newAutoEnv(t, func(c *config.AutoReply) { c.ChatMinInterval = 0 })
	e.conn.set(func(f *fakeConn) { f.sendErr = errors.New("socket closed") })
	first, err := e.reply(customer, "oi")
	if err != nil {
		t.Fatal(err)
	}
	if st := e.waitSend(first); st != "failed" {
		t.Fatalf("stage %s", st)
	}
	e.conn.set(func(f *fakeConn) { f.sendErr = nil })
	second, err := e.reply(customer, "oi")
	if err != nil {
		t.Fatalf("a failed reply delivered nothing; the retry must pass: %v", err)
	}
	e.waitSend(second)
}

func TestAutoReplyConcurrentRepliesKeepTheHourlyLimit(t *testing.T) {
	e := newAutoEnv(t, func(c *config.AutoReply) { c.PerHour = 3 })
	release := e.holdTurn()
	defer release()
	const chats = 8
	jids := make([]string, chats)
	for i := range jids {
		jids[i] = fmt.Sprintf("55519000000%02d@s.whatsapp.net", i)
		e.knownContact(jids[i], "Cliente")
		e.inbound(fmt.Sprintf("in-c%d", i), jids[i], 0.5)
	}
	type result struct {
		id  string
		err error
	}
	results := make(chan result, chats)
	for _, jid := range jids {
		go func() {
			id, err := e.reply(jid, "oi")
			results <- result{id, err}
		}()
	}
	var ok []string
	limited := 0
	for range chats {
		r := <-results
		switch {
		case r.err == nil:
			ok = append(ok, r.id)
		case strings.Contains(r.err.Error(), "automatic replies per hour"):
			limited++
		default:
			t.Errorf("unexpected error: %v", r.err)
		}
	}
	if len(ok) != 3 || limited != chats-3 {
		t.Fatalf("%d replies passed and %d were limited, want 3 and %d", len(ok), limited, chats-3)
	}
	release()
	for _, id := range ok {
		e.waitSend(id)
	}
}

// The kind of a reply is the empty one: its autoreply.sent and autoreply.refused have no
// detail.kind, which is what tells them apart from a follow-up's.
func TestAutoReplyAuditsHaveNoKind(t *testing.T) {
	e := newAutoEnv(t, nil)
	sendID, err := e.reply(customer, "Oi, já te ajudo")
	if err != nil {
		t.Fatal(err)
	}
	e.waitSend(sendID)
	_, err = e.reply(customer, "  ")
	e.wantRefused(err, "AUTOREPLY_TEXT_EMPTY")

	sent, refused := e.audits(domain.AuditAutoReplySent), e.audits(domain.AuditAutoReplyRefused)
	if len(sent) != 1 || len(refused) != 1 {
		t.Fatalf("sent %+v refused %+v", sent, refused)
	}
	for _, ev := range []domain.AuditEvent{sent[0], refused[0]} {
		if kind, ok := ev.Detail["kind"]; ok {
			t.Fatalf("%s of a reply with kind %v", ev.Action, kind)
		}
	}
	st, _, err := e.auto.Status(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if st.Counters.RefusedLastHour != 1 || st.FollowUp.RefusedLastHour != 0 {
		t.Fatalf("a refused reply counts once, in counters: %+v %+v", st.Counters, st.FollowUp)
	}
}
