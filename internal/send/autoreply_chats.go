package send

import (
	"context"
	"slices"
	"sort"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

const (
	// autoChatsMax caps the chats GET /auto/chats returns, newest first.
	autoChatsMax = 100
	// autoChatMessages is how many of the latest messages each chat carries.
	autoChatMessages = 3
)

// Chats is GET /auto/chats: the person chats the mode is looking after in the last day (or
// in the takeover pause, when longer), with their state, latest messages and the owner's
// open consultation about them. The owner's own chat is left out.
func (a *AutoReply) Chats(ctx context.Context) (domain.AutoReplyChats, error) {
	now := a.g.nowMs()
	window := max(oneDayMs, a.cfg.TakeoverPause.Milliseconds())
	since := now - window
	out := domain.AutoReplyChats{WindowMs: window, Chats: []domain.AutoReplyChatItem{}}

	owner := a.ownerAddresses(ctx)
	var err error
	if out.ConversationsLastDay, err = a.g.store.CountAutoReplyChatsSince(now-oneDayMs, owner); err != nil {
		return out, err
	}
	consults, err := a.g.store.DeliveredConsultsSince(now - max(oneDayMs, a.cfg.ApprovalConversation.Milliseconds()))
	if err != nil {
		return out, err
	}
	// A consultation still counts as open while its approval could still be used.
	openSince := now - a.cfg.ApprovalConversation.Milliseconds()
	open := map[string]int64{}
	for _, c := range consults {
		if c.AskedAt >= now-oneDayMs {
			out.Consults.LastDay++
		}
		if c.Open && c.AskedAt >= openSince {
			out.Consults.Open++
			open[c.ClientJID] = c.AskedAt
		}
	}

	candidates, err := a.g.store.AutoReplyChatCandidates(since, now-a.cfg.InboundWindow.Milliseconds(), now)
	if err != nil {
		return out, err
	}
	for _, jid := range candidates {
		if !isDirectChat(jid) || slices.Contains(owner, jid) {
			continue
		}
		item, err := a.chatItem(jid, now, open)
		if err != nil {
			return out, err
		}
		out.Chats = append(out.Chats, item)
	}
	sort.SliceStable(out.Chats, func(i, j int) bool { return lastTS(out.Chats[i]) > lastTS(out.Chats[j]) })
	for _, c := range out.Chats {
		out.Counts.All++
		switch c.State {
		case domain.AutoChatOn:
			out.Counts.On++
		case domain.AutoChatWaiting:
			out.Counts.Waiting++
		case domain.AutoChatTakeover:
			out.Counts.Takeover++
		case domain.AutoChatPaused:
			out.Counts.Paused++
		}
	}
	if len(out.Chats) > autoChatsMax {
		out.Chats, out.Truncated = out.Chats[:autoChatsMax], true
	}
	return out, nil
}

func lastTS(c domain.AutoReplyChatItem) int64 {
	if c.Last == nil {
		return 0
	}
	return c.Last.TS
}

// chatItem builds one chat of GET /auto/chats. A manual pause wins over a takeover, which
// wins over an open consultation.
func (a *AutoReply) chatItem(jid string, now int64, open map[string]int64) (domain.AutoReplyChatItem, error) {
	item := domain.AutoReplyChatItem{ChatJID: jid, State: domain.AutoChatOn, Messages: []domain.AutoReplyChatMessage{}}
	var err error
	if item.Name, err = a.g.store.GetChatName(jid); err != nil {
		return item, err
	}
	if phoneJID, err := a.g.store.PhoneFor(jid); err != nil {
		return item, err
	} else if phoneJID != jid {
		item.PhoneJID = &phoneJID
	}
	view, err := a.chatView(jid, now)
	if err != nil {
		return item, err
	}
	if asked, ok := open[jid]; ok {
		item.Consult = &domain.AutoReplyConsultView{AskedAt: asked}
		item.State = domain.AutoChatWaiting
	}
	if view.Paused {
		item.PausedUntil = view.PausedUntil
		item.State = domain.AutoChatPaused
		if view.Reason != nil && *view.Reason == PauseTakeover {
			item.State = domain.AutoChatTakeover
		}
	}
	msgs, err := a.g.store.LatestChatMessages(jid, autoChatMessages)
	if err != nil {
		return item, err
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		from := domain.AutoChatFromPerson
		switch {
		case m.Auto:
			from = domain.AutoChatFromBot
		case m.FromMe:
			from = domain.AutoChatFromYou
		}
		out := domain.AutoReplyChatMessage{ID: m.ID, TS: m.TS, From: from, Type: m.Type, Deleted: m.DeletedAt != nil}
		if !out.Deleted {
			out.Text = m.Text
			if out.Text == nil || *out.Text == "" {
				out.Text = m.Caption
			}
		}
		item.Messages = append(item.Messages, out)
	}
	if n := len(item.Messages); n > 0 {
		last := item.Messages[n-1]
		item.Last = &domain.AutoReplyChatLast{From: last.From, TS: last.TS}
	}
	return item, nil
}
