package send

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/config"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

// Volume limits: daily cap, per-chat interval (confirm only, without burning the token),
// new conversations per day and WhatsApp's own new-conversation quota.

const (
	knownJID = "5551999990001@s.whatsapp.net"
	newJID   = "5551999990002@s.whatsapp.net"
	otherJID = "5551999990003@s.whatsapp.net"
	hourMs   = int64(3_600_000)
)

func limitsEnv(t *testing.T, adjust func(c *config.Config)) *gateEnv {
	e := newGateEnv(t, adjust)
	e.knownContact(knownJID, "Bia")
	return e
}

func nowMs() int64 { return time.Now().UnixMilli() }

func TestGateDailyCapCountsTheLast24Hours(t *testing.T) {
	e := limitsEnv(t, func(c *config.Config) { c.SendsPerDay = 2 })
	e.pastSend(otherJID, nowMs()-5*hourMs, false)
	e.pastSend(otherJID, nowMs()-20*hourMs, false)
	_, err := e.gate.Draft(context.Background(), domain.DraftInput{To: knownJID, Text: domain.Ptr("hi")}, "test")
	wantRateLimited(t, err, ScopeDay)

	e.cfg.SendsPerDay = 3
	if d := e.draft(knownJID, "hi"); d.ConfirmToken == "" {
		t.Fatal("expected a token")
	}
}

func TestGateHourlyCap(t *testing.T) {
	e := limitsEnv(t, func(c *config.Config) { c.SendsPerHour = 1 })
	e.pastSend(otherJID, nowMs()-30*60_000, false)
	_, err := e.gate.Draft(context.Background(), domain.DraftInput{To: knownJID, Text: domain.Ptr("hi")}, "test")
	wantRateLimited(t, err, ScopeHour)
}

func TestGateChatIntervalOnlyAtConfirmAndKeepsTheToken(t *testing.T) {
	e := limitsEnv(t, func(c *config.Config) { c.ChatMinInterval = 400 * time.Millisecond })
	e.pastSend(knownJID, nowMs(), false)
	d := e.draft(knownJID, "just one more thing")
	_, _, err := e.gate.Confirm(context.Background(), d.ConfirmToken, false, nil, "test")
	detail := wantRateLimited(t, err, ScopeChat)
	retry, ok := detail["retryAfterMs"].(int64)
	if !ok || retry <= 0 || retry > 400 {
		t.Fatalf("retryAfterMs = %v", detail["retryAfterMs"])
	}
	if st := e.draftStatus(d.ConfirmToken); st != "pending" {
		t.Fatalf("token burned: %s", st)
	}

	time.Sleep(450 * time.Millisecond)
	sendID, _, err := e.gate.Confirm(context.Background(), d.ConfirmToken, false, nil, "test")
	if err != nil {
		t.Fatalf("same token after the interval: %v", err)
	}
	if e.send(sendID).FirstContact {
		t.Fatal("known contact counted as first contact")
	}
	e.waitSend(sendID)
}

func TestGateOtherChatDoesNotWaitTheInterval(t *testing.T) {
	e := limitsEnv(t, func(c *config.Config) { c.ChatMinInterval = time.Minute })
	e.pastSend(otherJID, nowMs(), false)
	d := e.draft(knownJID, "hi")
	sendID, _, err := e.gate.Confirm(context.Background(), d.ConfirmToken, false, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	e.waitSend(sendID)
}

func TestGateNewContactsPerDay(t *testing.T) {
	e := limitsEnv(t, func(c *config.Config) { c.NewContactsPerDay = 1 })
	e.pastSend(otherJID, nowMs()-2*hourMs, true)
	_, err := e.gate.Draft(context.Background(), domain.DraftInput{To: newJID, Text: domain.Ptr("hi, how are you?")}, "test")
	wantRateLimited(t, err, ScopeNewContacts)
	e.draft(knownJID, "hi")

	e.cfg.NewContactsPerDay = 0
	_, err = e.gate.Draft(context.Background(), domain.DraftInput{To: otherJID, Text: domain.Ptr("hi")}, "test")
	ae := wantCode(t, err, "RATE_LIMITED")
	if ae.Message != "starting new conversations is disabled (WA_NEW_CONTACTS_PER_DAY=0)" {
		t.Fatalf("message %q", ae.Message)
	}
}

func TestGateConfirmedFirstContactCountsInTheDailyLimit(t *testing.T) {
	e := limitsEnv(t, func(c *config.Config) { c.NewContactsPerDay = 1 })
	d := e.draft(newJID, "hi, nice to meet you")
	sendID, _, err := e.gate.Confirm(context.Background(), d.ConfirmToken, false, []string{"NEVER_CONTACTED"}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if !e.send(sendID).FirstContact {
		t.Fatal("first contact not recorded")
	}
	e.waitSend(sendID)
	_, err = e.gate.Draft(context.Background(), domain.DraftInput{To: otherJID, Text: domain.Ptr("hi")}, "test")
	wantRateLimited(t, err, ScopeNewContacts)
}

func TestGateWhatsAppQuotaCappedOrInReserveBlocksNewChatsOnly(t *testing.T) {
	e := limitsEnv(t, nil)
	e.conn.set(func(f *fakeConn) {
		f.quota = &domain.NewChatQuota{Status: domain.Ptr("CAPPED"), ReceivedAt: nowMs()}
	})
	_, err := e.gate.Draft(context.Background(), domain.DraftInput{To: newJID, Text: domain.Ptr("hi")}, "test")
	wantRateLimited(t, err, ScopeWhatsAppQuota)
	if got := e.gate.QuotaState(); got != QuotaCapped {
		t.Fatalf("quota state %s", got)
	}
	e.draft(knownJID, "hi")

	e.conn.set(func(f *fakeConn) {
		f.quota = &domain.NewChatQuota{Total: domain.Ptr(20), Used: domain.Ptr(18), Status: domain.Ptr("SECOND_WARNING")}
	})
	_, err = e.gate.Draft(context.Background(), domain.DraftInput{To: newJID, Text: domain.Ptr("hi")}, "test")
	ae := wantCode(t, err, "RATE_LIMITED")
	if ae.Message != "WhatsApp is limiting new conversations for this account (18 of 20)" {
		t.Fatalf("message %q", ae.Message)
	}
}

func TestGateWhatsAppQuotaCheckedAgainAtConfirm(t *testing.T) {
	e := limitsEnv(t, nil)
	d := e.draft(newJID, "hi")
	if got := e.gate.QuotaState(); got != QuotaOK {
		t.Fatalf("quota state %s", got)
	}
	e.conn.set(func(f *fakeConn) { f.quota = &domain.NewChatQuota{Status: domain.Ptr("CAPPED")} })
	_, _, err := e.gate.Confirm(context.Background(), d.ConfirmToken, false, []string{"NEVER_CONTACTED"}, "test")
	wantRateLimited(t, err, ScopeWhatsAppQuota)
	if st := e.draftStatus(d.ConfirmToken); st != "pending" {
		t.Fatalf("token burned: %s", st)
	}
}

func TestGateReachoutTimelockIsAHardBlock(t *testing.T) {
	e := limitsEnv(t, nil)
	e.conn.set(func(f *fakeConn) { f.reachout = true })
	_, err := e.gate.Draft(context.Background(), domain.DraftInput{To: newJID, Text: domain.Ptr("hi")}, "test")
	wantRateLimited(t, err, ScopeWhatsAppQuota)
	if got := e.gate.QuotaState(); got != QuotaBlocked {
		t.Fatalf("quota state %s", got)
	}
	e.draft(knownJID, "known chats are not affected")
}

func TestGateQuotaQueryFailureFallsBackToLocalLimits(t *testing.T) {
	e := limitsEnv(t, nil)
	if got := e.gate.QuotaState(); got != QuotaUnknown {
		t.Fatalf("initial quota state %s", got)
	}
	e.conn.set(func(f *fakeConn) { f.quotaErr = errors.New("mex failed") })
	d := e.draft(newJID, "hi")
	if got := e.gate.QuotaState(); got != QuotaUnknown {
		t.Fatalf("quota state %s", got)
	}
	sendID, _, err := e.gate.Confirm(context.Background(), d.ConfirmToken, false, []string{"NEVER_CONTACTED"}, "test")
	if err != nil {
		t.Fatal(err)
	}
	e.waitSend(sendID)
}

func TestNewChatQuotaReserveIsTenPercentAtLeastOne(t *testing.T) {
	q := func(total, used *int, status string) domain.NewChatQuota {
		return domain.NewChatQuota{Total: total, Used: used, Status: &status}
	}
	n := domain.Ptr[int]
	cases := []struct {
		quota domain.NewChatQuota
		want  bool
		why   string
	}{
		{q(n(10), n(8), "NONE"), false, "2 left, reserve 1"},
		{q(n(10), n(9), "NONE"), true, "1 left"},
		{q(n(50), n(44), "NONE"), false, "6 left, reserve 5"},
		{q(n(50), n(45), "NONE"), true, "5 left"},
		{q(nil, nil, "FIRST_WARNING"), false, "a warning without numbers does not block"},
		{q(nil, nil, "CAPPED"), true, "capped"},
	}
	for _, c := range cases {
		if got := NewChatQuotaExhausted(c.quota); got != c.want {
			t.Errorf("%s: got %v", c.why, got)
		}
	}
}
