package send

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/kelvynkrug/whats-bridge/internal/config"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

func (e *autoEnv) react(chat, messageID, emoji string) (domain.ReactionResult, error) {
	return e.auto.React(context.Background(), domain.ReactionInput{ChatJID: chat, MessageID: messageID, Emoji: emoji})
}

func (e *autoEnv) reactions() string {
	var out string
	e.conn.set(func(f *fakeConn) { out = strings.Join(f.reactions, "|") })
	return out
}

func TestReactOnceToTheLatestMessage(t *testing.T) {
	e := newAutoEnv(t, nil)
	got, err := e.react(customer, "in-1", " ❤ ")
	if err != nil || got != (domain.ReactionResult{ChatJID: customer, MessageID: "in-1", Emoji: "❤️"}) {
		t.Fatalf("%+v %v", got, err)
	}
	_, err = e.react(customer, "in-1", "👍")
	wantCode(t, err, "AUTOREPLY_ALREADY_ANSWERED")
	if want := customer + " in-1 ❤️"; e.reactions() != want {
		t.Fatalf("reactions %q, want %q", e.reactions(), want)
	}
	events := e.audits(domain.AuditAutoReplyReacted)
	if len(events) != 1 || events[0].Agent != AutoReplyAgent || events[0].Detail["messageId"] != "in-1" || events[0].Detail["emoji"] != "❤️" {
		t.Fatalf("audit %+v", events)
	}
	if n, _ := e.store.CountAutoReplySendsSince(0); n != 0 || len(e.conn.sentTexts()) != 0 {
		t.Fatal("a reaction counted as a send")
	}
	e.inbound("in-2", customer, 0.5)
	if _, err := e.react(customer, "in-2", "🙏"); err != nil {
		t.Fatalf("a new message can get a reaction of its own: %v", err)
	}
	if _, err := e.reply(customer, "oi"); err != nil {
		t.Fatalf("a reaction holds back a reply: %v", err)
	}
}

func TestReactIgnoresTheReactionOfThePerson(t *testing.T) {
	e := newAutoEnv(t, nil)
	e.message("in-heart", customer, 0.5, func(m *domain.StoredMessage) {
		m.FromMe, m.Type, m.Text = false, domain.TypeReaction, domain.Ptr("❤️")
	})
	if _, err := e.react(customer, "in-1", "🙏"); err != nil {
		t.Fatal(err)
	}
}

func TestReactToMessagesOfTheSameSecond(t *testing.T) {
	e := newAutoEnv(t, nil)
	first, err := e.store.GetMessage("in-1")
	if err != nil || first == nil {
		t.Fatal(err)
	}
	e.message("in-twin", customer, 1, func(m *domain.StoredMessage) { m.FromMe, m.TS = false, first.TS })
	for _, id := range []string{"in-1", "in-twin"} {
		if _, err := e.react(customer, id, "🙏"); err != nil {
			t.Errorf("%s: %v", id, err)
		}
	}
}

func TestReactCanBeTriedAgainAfterAFailure(t *testing.T) {
	e := newAutoEnv(t, nil)
	e.conn.set(func(f *fakeConn) { f.reactErr = errors.New("offline") })
	if _, err := e.react(customer, "in-1", "🙏"); err == nil {
		t.Fatal("no error")
	}
	if len(e.audits(domain.AuditAutoReplyReacted)) != 0 {
		t.Fatal("a failed reaction is in the audit")
	}
	e.conn.set(func(f *fakeConn) { f.reactErr = nil })
	if _, err := e.react(customer, "in-1", "🙏"); err != nil {
		t.Fatal(err)
	}
}

func TestReactOutlivesTheCaller(t *testing.T) {
	e := newAutoEnv(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := e.auto.React(ctx, domain.ReactionInput{ChatJID: customer, MessageID: "in-1", Emoji: "🙏"}); err != nil {
		t.Fatal(err)
	}
}

func TestReactRefusals(t *testing.T) {
	cases := []struct {
		name    string
		adjust  func(c *config.AutoReply)
		setup   func(e *autoEnv)
		chat    string
		message string
		emoji   string
		code    string
	}{
		{name: "mode off", adjust: func(c *config.AutoReply) { c.Enabled = false }, code: "AUTOREPLY_DISABLED"},
		{name: "paused", setup: func(e *autoEnv) { _ = e.auto.Pause(context.Background(), "t") }, code: "AUTOREPLY_PAUSED"},
		{name: "emoji out of the list", emoji: "💩", code: "AUTOREPLY_REACTION_EMOJI"},
		{name: "text as the emoji", emoji: "obrigado", code: "AUTOREPLY_REACTION_EMOJI"},
		{name: "group", chat: "1203@g.us", code: "AUTOREPLY_NOT_DIRECT_CHAT"},
		{name: "blocked", setup: func(e *autoEnv) { e.block(`"` + customer + `"`) }, code: "AUTOREPLY_BLOCKED"},
		{name: "human answered", setup: func(e *autoEnv) { e.message("human", customer, 0.5, nil) }, code: "AUTOREPLY_TAKEOVER"},
		{name: "human reacted", setup: func(e *autoEnv) {
			e.message("heart", customer, 0.5, func(m *domain.StoredMessage) { m.Type, m.Text = domain.TypeReaction, domain.Ptr("❤️") })
		}, code: "AUTOREPLY_ALREADY_ANSWERED"},
		{name: "older message", setup: func(e *autoEnv) { e.inbound("in-2", customer, 0.5) }, code: "AUTOREPLY_REACTION_NOT_LATEST"},
		{name: "unknown message", message: "nope", code: "AUTOREPLY_REACTION_NOT_LATEST"},
		{name: "old message", adjust: func(c *config.AutoReply) { c.InboundWindow = 1 }, code: "AUTOREPLY_INBOUND_STALE"},
		{name: "empty chat", chat: "5551955556666@s.whatsapp.net", code: "AUTOREPLY_NOT_INBOUND"},
		{name: "quiet hours", setup: func(e *autoEnv) {
			qh, err := config.ParseQuietHours("00:00-23:59")
			if err != nil {
				e.t.Fatal(err)
			}
			e.cfg.QuietHours = qh
		}, code: "AUTOREPLY_QUIET_HOURS"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newAutoEnv(t, c.adjust)
			if c.setup != nil {
				c.setup(e)
			}
			chat, message, emoji := customer, "in-1", "🙏"
			if c.chat != "" {
				chat = c.chat
			}
			if c.message != "" {
				message = c.message
			}
			if c.emoji != "" {
				emoji = c.emoji
			}
			_, err := e.react(chat, message, emoji)
			wantCode(t, err, c.code)
			if refused := e.audits(domain.AuditAutoReplyRefused); len(refused) != 1 || refused[0].Detail["kind"] != kindReaction || refused[0].Detail["code"] != c.code {
				t.Errorf("audit %+v", refused)
			}
			if got := e.reactions(); got != "" {
				t.Errorf("a refused reaction reached WhatsApp: %s", got)
			}
		})
	}
}

func TestReactionFromThePhoneIsNoTakeover(t *testing.T) {
	e := newAutoEnv(t, nil)
	e.message("phone-heart", customer, 0.5, func(m *domain.StoredMessage) {
		m.Type, m.Text = domain.TypeReaction, domain.Ptr("🙏")
	})
	m, err := e.store.GetMessage("phone-heart")
	if err != nil || m == nil {
		t.Fatal(err)
	}
	e.auto.ObserveMessage(*m)
	if got := e.audits(domain.AuditAutoReplyTakeover); len(got) != 0 {
		t.Fatalf("takeover %+v", got)
	}
	if _, view, err := e.auto.Status(context.Background(), customer); err != nil || view.Paused {
		t.Fatalf("the reaction paused the chat: %+v %v", view, err)
	}
	if _, err := e.reply(customer, "oi"); err != nil {
		t.Fatalf("the reaction holds back the reply: %v", err)
	}
}
