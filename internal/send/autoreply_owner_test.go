package send

import (
	"context"
	"strings"
	"testing"

	"github.com/kelvynkrug/whats-bridge/internal/config"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

const (
	owner    = "5551999990000@s.whatsapp.net"
	ownerLID = "444444444444444@lid"
)

// newOwnerEnv is an autoreply env whose owner is a known contact with no message to answer.
func newOwnerEnv(t *testing.T, adjust func(c *config.AutoReply)) *autoEnv {
	t.Helper()
	e := newAutoEnv(t, func(c *config.AutoReply) {
		c.OwnerJID, c.OwnerPerHour, c.ChatMinInterval = owner, 20, 0
		if adjust != nil {
			adjust(c)
		}
	})
	e.knownContact(owner, "Dono")
	return e
}

func TestAutoReplyWritesToTheOwnerWithoutAMessageToAnswer(t *testing.T) {
	e := newOwnerEnv(t, nil)
	first, err := e.reply(owner, "Uma pessoa pediu algo que eu não consigo fazer. Como sigo?")
	if err != nil {
		t.Fatal(err)
	}
	e.waitSend(first)
	second, err := e.reply(owner, "Mais uma dúvida")
	if err != nil {
		t.Fatalf("the owner's chat skips NOT_INBOUND and ALREADY_ANSWERED: %v", err)
	}
	e.waitSend(second)
	sent := e.audits(domain.AuditAutoReplySent)
	if len(sent) != 2 || sent[0].Detail["owner"] != true {
		t.Fatalf("autoreply.sent %+v", sent)
	}

	sendID, err := e.reply(customer, "oi")
	if err != nil {
		t.Fatal(err)
	}
	e.waitSend(sendID)
	if sent := e.audits(domain.AuditAutoReplySent); sent[0].Detail["owner"] != nil {
		t.Fatalf("a customer reply is not the owner's: %+v", sent[0].Detail)
	}
}

func TestAutoReplyOwnerExceptionIsOnlyForTheOwner(t *testing.T) {
	e := newOwnerEnv(t, nil)
	other := "5551955556666@s.whatsapp.net"
	e.knownContact(other, "Outro")
	_, err := e.reply(other, "oi")
	e.wantRefused(err, "AUTOREPLY_NOT_INBOUND")

	e.inbound("in-old", other, 11)
	_, err = e.reply(other, "oi")
	e.wantRefused(err, "AUTOREPLY_INBOUND_STALE")

	e = newAutoEnv(t, func(c *config.AutoReply) { c.OwnerPerHour = 20 })
	e.knownContact(owner, "Dono")
	_, err = e.reply(owner, "oi")
	e.wantRefused(err, "AUTOREPLY_NOT_INBOUND")
	st, _, err := e.auto.Status(context.Background(), "")
	if err != nil || st.Owner != nil {
		t.Fatalf("no owner configured, status %+v %v", st.Owner, err)
	}
}

func TestAutoReplyOwnerLimits(t *testing.T) {
	e := newOwnerEnv(t, func(c *config.AutoReply) { c.OwnerPerHour = 2 })
	for range 2 {
		id, err := e.reply(owner, "oi")
		if err != nil {
			t.Fatal(err)
		}
		e.waitSend(id)
	}
	_, err := e.reply(owner, "oi")
	e.wantRefused(err, "RATE_LIMITED")
	if retry, ok := wantRateLimited(t, err, ScopeAutoOwner)["retryAfterMs"].(int64); !ok || retry <= 0 {
		t.Fatalf("retryAfterMs %v", retry)
	}
	sendID, err := e.reply(customer, "oi")
	if err != nil {
		t.Fatalf("the owner's limit is the owner's only: %v", err)
	}
	e.waitSend(sendID)
	st, _, err := e.auto.Status(context.Background(), "")
	if err != nil || st.Owner == nil || *st.Owner != "+55 51 ****-0000" || st.Counters.OwnerSentLastHour != 2 ||
		st.Limits.OwnerPerHour != 2 {
		t.Fatalf("status owner %v counters %+v limits %+v %v", st.Owner, st.Counters, st.Limits, err)
	}

	e = newOwnerEnv(t, func(c *config.AutoReply) { c.PerHour = 1 })
	e.pastAutoSend(customer, nowMs()-60_000, "done")
	_, err = e.reply(owner, "oi")
	wantRateLimited(t, err, ScopeAutoHour)

	e = newOwnerEnv(t, func(c *config.AutoReply) { c.ChatMinInterval = autoConfig().ChatMinInterval })
	e.pastAutoSend(owner, nowMs()-5000, "done")
	_, err = e.reply(owner, "oi")
	wantRateLimited(t, err, ScopeAutoChat)
}

func TestAutoReplyOwnerKeepsEveryOtherRule(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name  string
		setup func(e *autoEnv)
		code  string
		text  string
	}{
		{"empty text", nil, "AUTOREPLY_TEXT_EMPTY", "  "},
		{"text too long", nil, "AUTOREPLY_TEXT_TOO_LONG", strings.Repeat("a", 1501)},
		{"paused mode", func(e *autoEnv) {
			if err := e.auto.Pause(ctx, "cli"); err != nil {
				e.t.Fatal(err)
			}
		}, "AUTOREPLY_PAUSED", ""},
		{"blocked", func(e *autoEnv) { e.block(`"` + owner + `"`) }, "AUTOREPLY_BLOCKED", ""},
		{"chat paused", func(e *autoEnv) {
			if _, err := e.auto.PauseChat(ctx, owner, nil, "cli"); err != nil {
				e.t.Fatal(err)
			}
		}, "AUTOREPLY_CHAT_PAUSED", ""},
		{"human answered from the phone", func(e *autoEnv) { e.message("phone-1", owner, 1, nil) }, "AUTOREPLY_TAKEOVER", ""},
		{"quiet hours", func(e *autoEnv) {
			qh, err := config.ParseQuietHours("00:00-23:59")
			if err != nil {
				e.t.Fatal(err)
			}
			e.cfg.QuietHours = qh
		}, "AUTOREPLY_QUIET_HOURS", ""},
		{"not a contact", func(e *autoEnv) {
			e.cfgAuto(func(c *config.AutoReply) { c.OwnerJID = "5551911110000@s.whatsapp.net" })
		}, "AUTOREPLY_NEW_CONTACT", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newOwnerEnv(t, nil)
			if tc.setup != nil {
				tc.setup(e)
			}
			text := tc.text
			if text == "" {
				text = "oi"
			}
			_, err := e.reply(e.auto.cfg.OwnerJID, text)
			e.wantRefused(err, tc.code)
			if got := e.conn.sentTexts(); len(got) != 0 {
				t.Fatalf("sent %v", got)
			}
		})
	}

	e := newOwnerEnv(t, nil)
	e.inbound("from-owner", owner, 0.5)
	sendID, err := e.reply(owner, "oi")
	if err != nil {
		t.Fatalf("the owner's own messages are inbound, never a takeover: %v", err)
	}
	e.waitSend(sendID)
}

func TestAutoReplyOwnerByEitherAddress(t *testing.T) {
	e := newOwnerEnv(t, nil)
	e.conn.set(func(f *fakeConn) { f.lids = map[string]string{owner: ownerLID} })
	e.knownContact(ownerLID, "Dono")
	sendID, err := e.reply(ownerLID, "oi")
	if err != nil {
		t.Fatalf("the owner's LID is the owner: %v", err)
	}
	e.waitSend(sendID)

	e = newOwnerEnv(t, func(c *config.AutoReply) { c.OwnerJID = ownerLID })
	e.conn.set(func(f *fakeConn) { f.lids = map[string]string{owner: ownerLID} })
	e.knownContact(ownerLID, "Dono")
	sendID, err = e.reply(owner, "oi")
	if err != nil {
		t.Fatalf("the owner configured by LID, addressed by phone: %v", err)
	}
	e.waitSend(sendID)
}

// cfgAuto changes the mode's config of the env.
func (e *autoEnv) cfgAuto(fn func(c *config.AutoReply)) {
	fn(&e.auto.cfg)
}

func TestAutoReplyOwnerIsDecidedByTheRealDestination(t *testing.T) {
	const phoneOfB, lidA, lidB = "5551922220000@s.whatsapp.net", "555555555555555@lid", "666666666666666@lid"
	e := newOwnerEnv(t, func(c *config.AutoReply) { c.OwnerJID = lidB })
	e.conn.set(func(f *fakeConn) {
		f.lids = map[string]string{phoneOfB: lidA}
		f.pnForLID = map[string]string{lidB: phoneOfB}
	})
	e.knownContact(lidA, "Outra pessoa")
	_, err := e.reply(phoneOfB, "oi")
	e.wantRefused(err, "AUTOREPLY_NOT_INBOUND")
	if got := e.conn.sentTexts(); len(got) != 0 {
		t.Fatalf("sent %v", got)
	}

	e = newOwnerEnv(t, func(c *config.AutoReply) { c.OwnerJID = ownerLID })
	_, err = e.reply(owner, "oi")
	e.wantRefused(err, "AUTOREPLY_NOT_INBOUND")
}

func TestAutoReplyOwnerLimitSumsBothAddresses(t *testing.T) {
	e := newOwnerEnv(t, func(c *config.AutoReply) { c.OwnerJID, c.OwnerPerHour = ownerLID, 2 })
	e.conn.set(func(f *fakeConn) { f.lids = map[string]string{owner: ownerLID} })
	e.knownContact(ownerLID, "Dono")
	e.pastAutoSend(owner, nowMs()-30*60_000, "done")
	e.pastAutoSend(ownerLID, nowMs()-20*60_000, "done")
	_, err := e.reply(owner, "oi")
	e.wantRefused(err, "RATE_LIMITED")
	wantRateLimited(t, err, ScopeAutoOwner)

	st, _, err := e.auto.Status(context.Background(), "")
	if err != nil || st.Owner == nil || *st.Owner != "no number (id ****4444)" || st.Counters.OwnerSentLastHour != 2 {
		t.Fatalf("status owner %v counters %+v %v", st.Owner, st.Counters, err)
	}
}

func TestAutoReplyGeneralLimitComesBeforeTheOwnerLimit(t *testing.T) {
	e := newOwnerEnv(t, func(c *config.AutoReply) { c.PerHour, c.PerDay, c.OwnerPerHour = 2, 10, 2 })
	e.pastAutoSend(owner, nowMs()-30*60_000, "done")
	e.pastAutoSend(owner, nowMs()-20*60_000, "done")
	_, err := e.reply(owner, "oi")
	wantRateLimited(t, err, ScopeAutoHour)
}
