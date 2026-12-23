package send

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/config"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/store"
)

const dayMinutes = 24 * 60

// newFollowUpEnv is an autoreply env with follow-ups on and a customer who wrote 4 days ago
// and got an answer of the mode 3 days ago, so a follow-up is due.
func newFollowUpEnv(t *testing.T, adjust func(c *config.AutoReply)) *autoEnv {
	t.Helper()
	e := newAutoEnv(t, func(c *config.AutoReply) {
		c.FollowUp = config.FollowUp{Enabled: true, PerDay: 20, ChatInterval: 72 * time.Hour, InboundWindow: 30 * 24 * time.Hour,
			MaxUnanswered: 2}
		if adjust != nil {
			adjust(c)
		}
	})
	e.inbound("in-1", customer, 4*dayMinutes)
	e.autoMessage("auto-1", customer, 3*dayMinutes)
	return e
}

// autoMessage stores a message the mode sent minutesAgo.
func (e *autoEnv) autoMessage(id, chat string, minutesAgo float64) {
	e.t.Helper()
	e.message(id, chat, minutesAgo, nil)
	m, err := e.store.GetMessage(id)
	if err != nil || m == nil {
		e.t.Fatal(err)
	}
	if err := e.store.InsertAutoReplyMessage(id, chat, "s-"+id, m.TS); err != nil {
		e.t.Fatal(err)
	}
}

func (e *autoEnv) followUp(chat, text string) (string, error) {
	sendID, _, err := e.auto.FollowUp(context.Background(), domain.FollowUpInput{ChatJID: chat, Text: text})
	return sendID, err
}

// pastFollowUp records a follow-up that delivered its message at startedAt.
func (e *autoEnv) pastFollowUp(chat string, startedAt int64) {
	e.t.Helper()
	token := fmt.Sprintf("fu-%d", time.Now().UnixNano())
	if err := e.store.InsertDraft(store.DraftRecord{ConfirmToken: token, ChatJID: chat, PayloadJSON: "{}",
		CreatedAt: startedAt, ExpiresAt: startedAt + 1000}); err != nil {
		e.t.Fatal(err)
	}
	_, err := e.store.ConsumeDraftAndInsertSend(token, startedAt, store.SendRecord{
		SendID: token, ChatJID: chat, Agent: domain.Ptr(AutoReplyAgent), StartedAt: startedAt,
		FinishedAt: domain.Ptr(startedAt + 1000), Stage: "done", BubblesTotal: domain.Ptr(1), BubblesSent: domain.Ptr(1),
		MessageIDsJSON: domain.Ptr("[]"), AutoReply: true,
	}, store.AutoReplyGrant{FollowUp: true})
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *autoEnv) wantFollowUpRefused(err error, code string) {
	e.t.Helper()
	e.wantRefused(err, code)
	if refused := e.audits(domain.AuditAutoReplyRefused); refused[0].Detail["kind"] != kindFollowUp {
		e.t.Fatalf("autoreply.refused without kind followup: %+v", refused[0].Detail)
	}
}

func TestFollowUpSendsThroughTheGate(t *testing.T) {
	e := newFollowUpEnv(t, nil)
	sendID, err := e.followUp(customer, "Oi, conseguiu testar?")
	if err != nil {
		t.Fatal(err)
	}
	if st := e.waitSend(sendID); st != "done" {
		t.Fatalf("stage %s", st)
	}
	if row := e.send(sendID); !row.AutoReply || row.Agent == nil || *row.Agent != AutoReplyAgent {
		t.Fatalf("send row %+v", row)
	}
	if got := e.conn.sentTexts(); len(got) != 1 || got[0] != "Oi, conseguiu testar?" {
		t.Fatalf("sent %v", got)
	}
	if n, _, _ := e.store.CountFollowUpsSince(customer, 0); n != 1 {
		t.Fatalf("follow-ups recorded %d", n)
	}
	if n, _ := e.store.CountAutoReplySendsSince(0); n != 1 {
		t.Fatalf("a follow-up counts in the mode's limits: %d", n)
	}
	sent := e.audits(domain.AuditAutoReplySent)
	if len(sent) != 1 || sent[0].Detail["kind"] != kindFollowUp || sent[0].Detail["sendId"] != sendID {
		t.Fatalf("autoreply.sent %+v", sent)
	}
	if len(e.audits(domain.AuditAutoReplyTakeover)) != 0 {
		t.Fatal("the follow-up counted as a takeover")
	}

	st, _, err := e.auto.Status(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	f := st.FollowUp
	if !f.Enabled || !f.Active || f.SentLastHour != 1 || f.SentLastDay != 1 || f.PerDay != 20 ||
		f.ChatIntervalMs != 72*hourMs || f.InboundWindowMs != 30*24*hourMs || f.MaxUnanswered != 2 {
		t.Fatalf("follow-up status %+v", f)
	}

	_, err = e.followUp(customer, "de novo")
	e.wantFollowUpRefused(err, "RATE_LIMITED")
	if st, _, _ = e.auto.Status(context.Background(), ""); st.FollowUp.RefusedLastHour != 1 || st.Counters.RefusedLastHour != 0 {
		t.Fatalf("a refused follow-up counts once, in followUp: %+v %+v", st.FollowUp, st.Counters)
	}
}

func TestFollowUpAfterAHumanAnswer(t *testing.T) {
	e := newFollowUpEnv(t, nil)
	e.message("phone-1", customer, 2*dayMinutes, nil)
	sendID, err := e.followUp(customer, "E aí, deu certo?")
	if err != nil {
		t.Fatalf("an answer from the phone days ago is an answer of the account: %v", err)
	}
	e.waitSend(sendID)
}

func TestFollowUpRefusals(t *testing.T) {
	stranger := "5551955556666@s.whatsapp.net"
	cases := []struct {
		name   string
		adjust func(c *config.AutoReply)
		setup  func(e *autoEnv)
		chat   string
		code   string
	}{
		{"follow-ups off", func(c *config.AutoReply) { c.FollowUp.Enabled = false }, nil, customer, "AUTOREPLY_FOLLOWUP_DISABLED"},
		{"mode off", func(c *config.AutoReply) { c.Enabled = false }, nil, customer, "AUTOREPLY_DISABLED"},
		{"paused", nil, func(e *autoEnv) {
			if err := e.auto.Pause(context.Background(), "cli"); err != nil {
				e.t.Fatal(err)
			}
		}, customer, "AUTOREPLY_PAUSED"},
		{"group", nil, nil, "120363000000000001@g.us", "AUTOREPLY_NOT_DIRECT_CHAT"},
		{"blocked", nil, func(e *autoEnv) { e.block(`"` + customer + `"`) }, customer, "AUTOREPLY_BLOCKED"},
		{"chat paused", nil, func(e *autoEnv) {
			if _, err := e.auto.PauseChat(context.Background(), customer, nil, "cli"); err != nil {
				e.t.Fatal(err)
			}
		}, customer, "AUTOREPLY_CHAT_PAUSED"},
		{"human took over", nil, func(e *autoEnv) { e.message("phone-1", customer, 60, nil) }, customer, "AUTOREPLY_TAKEOVER"},
		{"owner", func(c *config.AutoReply) { c.OwnerJID = owner }, func(e *autoEnv) {
			e.inbound("o-in", owner, 2*dayMinutes)
			e.autoMessage("o-out", owner, dayMinutes)
		}, owner, "AUTOREPLY_FOLLOWUP_OWNER_CHAT"},
		{"never wrote", nil, func(e *autoEnv) { e.autoMessage("s-out", stranger, dayMinutes) }, stranger, "AUTOREPLY_FOLLOWUP_NEVER_INBOUND"},
		{"no messages at all", nil, nil, stranger, "AUTOREPLY_FOLLOWUP_NEVER_INBOUND"},
		{"wrote too long ago", nil, func(e *autoEnv) {
			e.inbound("in-1", customer, 31*dayMinutes)
			e.autoMessage("auto-1", customer, 30.5*dayMinutes)
		}, customer, "AUTOREPLY_FOLLOWUP_INBOUND_STALE"},
		{"never answered", nil, func(e *autoEnv) { e.inbound("s-in", stranger, 2*dayMinutes) }, stranger, "AUTOREPLY_FOLLOWUP_NOT_ANSWERED"},
		{"the person wrote after our answer", nil, func(e *autoEnv) { e.inbound("in-2", customer, 2*dayMinutes) },
			customer, "AUTOREPLY_FOLLOWUP_UNANSWERED_INBOUND"},
		{"a send of the mode on its way", nil, func(e *autoEnv) { e.pastAutoSend(customer, nowMs()-hourMs, "queued") },
			customer, "AUTOREPLY_FOLLOWUP_IN_FLIGHT"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newFollowUpEnv(t, tc.adjust)
			if tc.setup != nil {
				tc.setup(e)
			}
			_, err := e.followUp(tc.chat, "oi, tudo certo?")
			e.wantFollowUpRefused(err, tc.code)
			if got := e.conn.sentTexts(); len(got) != 0 {
				t.Fatalf("sent %v", got)
			}
		})
	}
}

func TestFollowUpTextRules(t *testing.T) {
	e := newFollowUpEnv(t, func(c *config.AutoReply) { c.MaxChars = 10 })
	_, err := e.followUp(customer, "  ")
	e.wantFollowUpRefused(err, "AUTOREPLY_TEXT_EMPTY")
	_, err = e.followUp(customer, "texto longo demais")
	e.wantFollowUpRefused(err, "AUTOREPLY_TEXT_TOO_LONG")
}

func TestFollowUpQuietHoursSayWhenToTryAgain(t *testing.T) {
	e := newFollowUpEnv(t, nil)
	// The window goes from an hour before to an hour after now, so the test runs at any time
	// of the day, also across midnight.
	now := time.Now()
	qh, err := config.ParseQuietHours(now.Add(-time.Hour).Format("15:04") + "-" + now.Add(time.Hour).Format("15:04"))
	if err != nil {
		t.Fatal(err)
	}
	e.cfg.QuietHours = qh
	_, err = e.followUp(customer, "oi")
	e.wantFollowUpRefused(err, "AUTOREPLY_FOLLOWUP_QUIET_HOURS")
	detail := wantCode(t, err, "AUTOREPLY_FOLLOWUP_QUIET_HOURS").Detail.(map[string]any)
	retry, ok := detail["retryAfterMs"].(int64)
	if !ok || retry <= 0 || retry > hourMs {
		t.Fatalf("retryAfterMs %v", detail["retryAfterMs"])
	}
	if pending, _ := e.store.ListPendingDrafts(time.Now().UnixMilli()); len(pending) != 0 {
		t.Fatalf("a draft was left pending: %d", len(pending))
	}
}

func TestFollowUpLimits(t *testing.T) {
	e := newFollowUpEnv(t, nil)
	e.pastFollowUp(customer, nowMs()-10*hourMs)
	_, err := e.followUp(customer, "oi")
	e.wantFollowUpRefused(err, "RATE_LIMITED")
	detail := wantRateLimited(t, err, ScopeFollowUpChat)
	if retry, ok := detail["retryAfterMs"].(int64); !ok || retry < 61*hourMs || retry > 62*hourMs+1000 {
		t.Fatalf("retryAfterMs %v", detail["retryAfterMs"])
	}

	e = newFollowUpEnv(t, func(c *config.AutoReply) { c.FollowUp.PerDay = 1 })
	e.pastFollowUp(otherJID, nowMs()-2*hourMs)
	_, err = e.followUp(customer, "oi")
	detail = wantRateLimited(t, err, ScopeFollowUpDay)
	if retry, ok := detail["retryAfterMs"].(int64); !ok || retry < 21*hourMs || retry > 22*hourMs+1000 {
		t.Fatalf("retryAfterMs %v", detail["retryAfterMs"])
	}

	e = newFollowUpEnv(t, func(c *config.AutoReply) { c.PerHour = 1 })
	e.pastAutoSend(otherJID, nowMs()-10*60_000, "done")
	_, err = e.followUp(customer, "oi")
	wantRateLimited(t, err, ScopeAutoHour)

	e = newFollowUpEnv(t, nil)
	e.pastFollowUp(customer, nowMs()-73*hourMs)
	sendID, err := e.followUp(customer, "oi")
	if err != nil {
		t.Fatalf("a follow-up older than the interval still counts: %v", err)
	}
	e.waitSend(sendID)
}

func TestFollowUpHeldWhenThePersonWritesWhileQueued(t *testing.T) {
	e := newFollowUpEnv(t, nil)
	if !e.auto.AllowAutoSend(customer, true) {
		t.Fatal("a due follow-up is held back")
	}
	e.inbound("in-2", customer, 0)
	if e.auto.AllowAutoSend(customer, true) {
		t.Fatal("a follow-up still goes out after the person wrote")
	}
	if !e.auto.AllowAutoSend(customer, false) {
		t.Fatal("a reply to the new message is held back")
	}
}

func TestFollowUpStopsAfterTwoWithoutAnAnswer(t *testing.T) {
	e := newFollowUpEnv(t, func(c *config.AutoReply) { c.ChatMinInterval, c.FollowUp.ChatInterval = 0, 0 })
	for i, text := range []string{"Oi, conseguiu testar?", "Passando aqui de novo"} {
		sendID, err := e.followUp(customer, text)
		if err != nil {
			t.Fatalf("follow-up %d: %v", i+1, err)
		}
		if st := e.waitSend(sendID); st != "done" {
			t.Fatalf("follow-up %d stage %s", i+1, st)
		}
		time.Sleep(5 * time.Millisecond)
	}
	_, err := e.followUp(customer, "Mais uma vez")
	e.wantFollowUpRefused(err, "AUTOREPLY_FOLLOWUP_UNANSWERED_LIMIT")
	detail := wantCode(t, err, "AUTOREPLY_FOLLOWUP_UNANSWERED_LIMIT").Detail.(map[string]any)
	if detail["sent"] != 2 || detail["max"] != 2 {
		t.Fatalf("detail %+v", detail)
	}
	if got := e.conn.sentTexts(); len(got) != 2 {
		t.Fatalf("sent %v", got)
	}

	// The person writes and the account answers: the count starts again.
	e.inbound("in-2", customer, 0)
	time.Sleep(5 * time.Millisecond)
	e.autoMessage("auto-2", customer, 0)
	time.Sleep(5 * time.Millisecond)
	sendID, err := e.followUp(customer, "E aí, deu certo?")
	if err != nil {
		t.Fatalf("a message from the person resets the count: %v", err)
	}
	e.waitSend(sendID)
}

func TestFollowUpAfterTheModeReacted(t *testing.T) {
	e := newFollowUpEnv(t, nil)
	e.inbound("in-2", customer, 2*dayMinutes)
	m, err := e.store.GetMessage("in-2")
	if err != nil || m == nil {
		t.Fatal(err)
	}
	if ok, err := e.store.ReserveAutoReaction(m.ID, customer, m.TS, m.TS); err != nil || !ok {
		t.Fatal(ok, err)
	}
	sendID, err := e.followUp(customer, "Oi, conseguiu testar?")
	if err != nil {
		t.Fatalf("a message the mode reacted to holds back the follow-up: %v", err)
	}
	e.waitSend(sendID)

	e = newFollowUpEnv(t, nil)
	if ok, err := e.store.ReserveAutoReaction("old", customer, 1, 1); err != nil || !ok {
		t.Fatal(ok, err)
	}
	e.inbound("in-2", customer, 2*dayMinutes)
	_, err = e.followUp(customer, "Oi, conseguiu testar?")
	e.wantFollowUpRefused(err, "AUTOREPLY_FOLLOWUP_UNANSWERED_INBOUND")
}

func TestFollowUpIgnoresReactions(t *testing.T) {
	e := newFollowUpEnv(t, nil)
	e.message("react-in", customer, 2*dayMinutes, func(m *domain.StoredMessage) {
		m.Type, m.FromMe, m.SenderJID = domain.TypeReaction, false, domain.Ptr(customer)
	})
	sendID, err := e.followUp(customer, "Oi, conseguiu testar?")
	if err != nil {
		t.Fatalf("a reaction of the person holds back the follow-up: %v", err)
	}
	e.waitSend(sendID)

	e = newFollowUpEnv(t, nil)
	e.inbound("in-2", customer, 2*dayMinutes)
	e.message("thumbs-up", customer, dayMinutes, func(m *domain.StoredMessage) { m.Type = domain.TypeReaction })
	_, err = e.followUp(customer, "Oi, conseguiu testar?")
	e.wantFollowUpRefused(err, "AUTOREPLY_FOLLOWUP_UNANSWERED_INBOUND")
}
