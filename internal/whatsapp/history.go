package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.mau.fi/whatsmeow/types"

	"github.com/kelvynkrug/whats-bridge/internal/apperr"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

const (
	// MaxHistoryFetch is the most messages asked from the phone at a time, the number
	// whatsmeow recommends.
	MaxHistoryFetch = 50
	// historyTimeout is how long FetchHistory waits for the phone's answer.
	historyTimeout = 45 * time.Second
)

// historyWait is a history request waiting for the phone's answer.
type historyWait struct {
	// id is the id of the request, which the answer should repeat.
	id   types.MessageID
	chat string
	// done receives how many messages were imported.
	done chan int
}

// FetchHistory asks the phone for up to count messages older than the oldest one stored in
// a chat, and waits for them. One request runs at a time. When the phone takes too long the
// result is not complete, and its answer is stored whenever it arrives.
func (c *Conn) FetchHistory(ctx context.Context, chatJID string, count int) (domain.HistoryFetch, error) {
	cl, err := c.requireClient()
	if err != nil {
		return domain.HistoryFetch{}, err
	}
	chat := c.CanonicalChat(ctx, chatJID)
	out := domain.HistoryFetch{ChatJID: chat}
	oldest, err := c.store.OldestMessage(chat)
	if err != nil {
		return out, err
	}
	if oldest == nil {
		return out, apperr.NotFound("HISTORY_NO_MESSAGES",
			"there is no message of this chat to start from: older messages are asked from the oldest one stored")
	}
	info, err := c.messageInfo(cl, oldest)
	if err != nil {
		return out, err
	}

	wait := &historyWait{id: cl.GenerateMessageID(), chat: chat, done: make(chan int, 1)}
	c.mu.Lock()
	if c.historyWait != nil {
		c.mu.Unlock()
		return out, apperr.Conflict("HISTORY_BUSY", "another history request is still waiting for the phone")
	}
	c.historyWait = wait
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.historyWait = nil
		c.mu.Unlock()
	}()

	waitCtx, cancel := context.WithTimeout(ctx, c.historyTimeout)
	defer cancel()
	if err := cl.RequestHistory(waitCtx, wait.id, info, count); err != nil {
		return out, fmt.Errorf("ask the phone for history: %w", err)
	}
	select {
	case out.Imported = <-wait.done:
		out.Complete = true
	case <-waitCtx.Done():
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
	}
	if oldest, err = c.store.OldestMessage(chat); err != nil {
		return out, err
	}
	if oldest != nil {
		out.OldestAt = &oldest.TS
	}
	return out, nil
}

// messageInfo rebuilds the info of a stored message, with the addresses WhatsApp used.
func (c *Conn) messageInfo(cl waClient, m *domain.StoredMessage) (*types.MessageInfo, error) {
	raw, err := c.store.GetRawJSON(m.ID)
	if err != nil {
		return nil, err
	}
	if wm := c.decode(raw); wm != nil && wm.GetKey().GetID() == m.ID {
		if info := webMessageToEvent(wm, types.EmptyJID, cl.OwnJID()).Info; !info.Chat.IsEmpty() {
			info.Timestamp = time.UnixMilli(m.TS)
			return &info, nil
		}
	}
	chat, err := parseChat(m.ChatJID)
	if err != nil {
		return nil, err
	}
	return &types.MessageInfo{
		MessageSource: types.MessageSource{Chat: chat, IsFromMe: m.FromMe, IsGroup: chat.Server == types.GroupServer},
		ID:            m.ID,
		Timestamp:     time.UnixMilli(m.TS),
	}, nil
}

// historyArrived tells the waiting request how many messages were imported. request is the
// id of the request the phone says it is answering. When it is another one or missing, the
// answer may be a late one to a request that timed out: it only counts if it is about the
// same chat, and an empty one never does, or it would read as "nothing older".
func (c *Conn) historyArrived(request string, imported map[string]int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.historyWait == nil {
		return
	}
	n, ok := imported[c.historyWait.chat]
	if request == c.historyWait.id {
		n, ok = 0, true
		for _, added := range imported {
			n += added
		}
	}
	if !ok {
		return
	}
	select {
	case c.historyWait.done <- n:
	default:
	}
}

// LookupPhone asks WhatsApp whether a phone JID has an account and which JID it uses.
func (c *Conn) LookupPhone(ctx context.Context, phoneJID string) (domain.PhoneLookup, error) {
	cl, err := c.requireClient()
	if err != nil {
		return domain.PhoneLookup{}, err
	}
	jid, err := types.ParseJID(phoneJID)
	if err != nil {
		return domain.PhoneLookup{}, err
	}
	res, err := cl.IsOnWhatsApp(ctx, []string{"+" + jid.User})
	if err != nil {
		return domain.PhoneLookup{}, err
	}
	if len(res) == 0 {
		return domain.PhoneLookup{}, errors.New("WhatsApp said nothing about the number")
	}
	out := domain.PhoneLookup{Registered: res[0].IsIn}
	for _, j := range []types.JID{res[0].PhoneNumber, res[0].JID} {
		if j.Server == types.DefaultUserServer {
			out.JID = j.ToNonAD().String()
			break
		}
	}
	return out, nil
}
