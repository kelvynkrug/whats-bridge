package send

import (
	"context"
	"fmt"
	"testing"

	"github.com/kelvynkrug/whats-bridge/internal/config"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

func TestAutoReplyChats(t *testing.T) {
	const (
		paused = "5551944443333@s.whatsapp.net"
		fresh  = "5551933332222@s.whatsapp.net"
		stale  = "5551922221111@s.whatsapp.net"
	)
	e := newConsultEnv(t, nil)
	ctx := context.Background()

	e.knownContact(otherCustomer, "Outra")
	e.inbound("other-in", otherCustomer, 30)
	if err := e.store.InsertAutoReplyMessage("other-bot", otherCustomer, "s-other", nowMs()-29*60_000); err != nil {
		t.Fatal(err)
	}
	e.message("other-bot", otherCustomer, 29, nil)
	e.message("other-phone", otherCustomer, 20, nil)

	e.inbound("paused-in", paused, 300)
	if _, err := e.auto.PauseChat(ctx, paused, nil, "dashboard"); err != nil {
		t.Fatal(err)
	}
	e.inbound("fresh-in", fresh, 2)
	e.inbound("stale-in", stale, 60)
	e.message("react", customer, 0, func(m *domain.StoredMessage) {
		m.Type, m.FromMe, m.SenderJID = domain.TypeReaction, false, domain.Ptr(customer)
	})

	got, err := e.auto.Chats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byJID := map[string]domain.AutoReplyChatItem{}
	for _, c := range got.Chats {
		byJID[c.ChatJID] = c
	}
	if _, ok := byJID[owner]; ok {
		t.Fatal("the owner's chat is listed")
	}
	if _, ok := byJID[stale]; ok {
		t.Fatal("a chat the mode never touched, with an old message, is listed")
	}
	if len(got.Chats) != 4 {
		t.Fatalf("chats %+v", got.Chats)
	}

	c := byJID[customer]
	if c.State != domain.AutoChatWaiting || c.Consult == nil || c.Name == nil || *c.Name != "Cliente" {
		t.Fatalf("customer %+v", c)
	}
	if len(c.Messages) != 2 || c.Messages[0].From != domain.AutoChatFromPerson || c.Messages[1].From != domain.AutoChatFromBot ||
		c.Last == nil || c.Last.From != domain.AutoChatFromBot {
		t.Fatalf("customer messages %+v last %+v", c.Messages, c.Last)
	}

	o := byJID[otherCustomer]
	if o.State != domain.AutoChatTakeover || o.PausedUntil == nil || o.Last.From != domain.AutoChatFromYou {
		t.Fatalf("takeover %+v", o)
	}
	if len(o.Messages) != 3 || o.Messages[1].From != domain.AutoChatFromBot {
		t.Fatalf("takeover messages %+v", o.Messages)
	}
	if p := byJID[paused]; p.State != domain.AutoChatPaused || p.PausedUntil != nil {
		t.Fatalf("paused %+v", p)
	}
	if f := byJID[fresh]; f.State != domain.AutoChatOn || f.Last.From != domain.AutoChatFromPerson {
		t.Fatalf("fresh %+v", f)
	}
	for i := 1; i < len(got.Chats); i++ {
		if lastTS(got.Chats[i]) > lastTS(got.Chats[i-1]) {
			t.Fatalf("not newest first: %+v", got.Chats)
		}
	}

	want := domain.AutoReplyChatCounts{All: 4, On: 1, Waiting: 1, Takeover: 1, Paused: 1}
	if got.Counts != want || got.Consults.LastDay != 1 || got.Consults.Open != 1 || got.ConversationsLastDay != 2 {
		t.Fatalf("counts %+v consults %+v conversations %d", got.Counts, got.Consults, got.ConversationsLastDay)
	}

	e.ownerSays("admin-2", "/admin pode seguir", 0)
	sendID, err := e.approvedReply(customer, "admin-2")
	if err != nil {
		t.Fatal(err)
	}
	e.waitSend(sendID)
	got, err = e.auto.Chats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range got.Chats {
		if c.ChatJID == customer && (c.State != domain.AutoChatOn || c.Consult != nil) {
			t.Fatalf("answered consultation still open: %+v", c)
		}
	}
	if got.Consults.Open != 0 || got.Consults.LastDay != 1 {
		t.Fatalf("consults %+v", got.Consults)
	}
}

func lastTS(c domain.AutoReplyChatItem) int64 {
	if c.Last == nil {
		return 0
	}
	return c.Last.TS
}

func TestAutoReplyChatsLeaveOutTheOwnerByBothAddresses(t *testing.T) {
	for _, configured := range []string{owner, ownerLID} {
		t.Run(configured, func(t *testing.T) {
			e := newOwnerEnv(t, func(c *config.AutoReply) { c.OwnerJID = configured })
			e.conn.set(func(f *fakeConn) { f.lids = map[string]string{owner: ownerLID} })
			for _, addr := range []string{owner, ownerLID} {
				e.inbound("in-"+addr, addr, 2)
				if err := e.store.InsertAutoReplyMessage("bot-"+addr, addr, "s-"+addr, nowMs()-60_000); err != nil {
					t.Fatal(err)
				}
				e.message("bot-"+addr, addr, 1, nil)
			}
			got, err := e.auto.Chats(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range got.Chats {
				if c.ChatJID == owner || c.ChatJID == ownerLID {
					t.Fatalf("the owner's chat %s is listed", c.ChatJID)
				}
			}
			if len(got.Chats) != 1 || got.Chats[0].ChatJID != customer || got.Counts.All != 1 || got.ConversationsLastDay != 0 {
				t.Fatalf("chats %+v counts %+v conversations %d", got.Chats, got.Counts, got.ConversationsLastDay)
			}
		})
	}
}

func TestAutoReplyChatsCountEveryChatAndShowTheNewest(t *testing.T) {
	e := newAutoEnv(t, nil)
	ctx := context.Background()
	const many = 110
	jid := func(i int) string { return fmt.Sprintf("55519%08d@s.whatsapp.net", i) }
	// Chat i wrote i*0.3 seconds ago, after the customer of the env, who wrote a minute ago.
	for i := range many {
		e.inbound(fmt.Sprintf("many-in-%d", i), jid(i), float64(i)*0.005)
	}
	for i := range 3 {
		if _, err := e.auto.PauseChat(ctx, jid(many-1-i), nil, "dashboard"); err != nil {
			t.Fatal(err)
		}
	}
	for i := 50; i < 52; i++ {
		e.message(fmt.Sprintf("phone-%d", i), jid(i), float64(i)*0.005-0.001, nil)
	}

	got, err := e.auto.Chats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Truncated || len(got.Chats) != autoChatsMax {
		t.Fatalf("truncated %v with %d chats", got.Truncated, len(got.Chats))
	}
	c := got.Counts
	want := domain.AutoReplyChatCounts{All: many + 1, On: many + 1 - 5, Takeover: 2, Paused: 3}
	if c != want || c.On+c.Waiting+c.Takeover+c.Paused != c.All {
		t.Fatalf("counts %+v, want %+v", c, want)
	}
	for i := range autoChatsMax {
		if got.Chats[i].ChatJID != jid(i) {
			t.Fatalf("chat %d is %s, want %s (newest first)", i, got.Chats[i].ChatJID, jid(i))
		}
	}
	if s := got.Chats[50].State; s != domain.AutoChatTakeover {
		t.Fatalf("state of a chat taken over %s", s)
	}
}
