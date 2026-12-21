package send

import (
	"context"
	"testing"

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
