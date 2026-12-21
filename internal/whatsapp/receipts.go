package whatsapp

import (
	"context"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/kelvynkrug/whats-bridge/internal/waproto"
)

// saveReceipt records that the other person's phone received or read messages of the
// account. Groups are left out: there is one receipt per member, and a single date would
// read as if everyone had seen the message.
func (c *Conn) saveReceipt(e *events.Receipt) {
	if e.IsFromMe || e.IsGroup || (e.Chat.Server != types.DefaultUserServer && e.Chat.Server != types.HiddenUserServer) {
		return
	}
	read := false
	switch e.Type {
	case types.ReceiptTypeDelivered:
	case types.ReceiptTypeRead, types.ReceiptTypePlayed:
		read = true
	default:
		return
	}
	if err := c.store.SaveReceipt(e.MessageIDs, read, e.Timestamp.UnixMilli()); err != nil {
		c.log.Warn("failed to store a receipt", "messages", len(e.MessageIDs), "error", err)
	}
}

// learnTimer keeps the disappearing messages timer of a chat from what its messages say.
func (c *Conn) learnTimer(chatJID string, evt *events.Message) {
	seconds, setAt, ok := waproto.Timer(evt.Message)
	if !ok {
		return
	}
	// setAt comes from the sender: a date after the message would freeze the timer, since
	// every later change would look older.
	at := evt.Info.Timestamp
	if setAt > 0 && time.Unix(setAt, 0).Before(at) {
		at = time.Unix(setAt, 0)
	}
	c.setTimer(chatJID, seconds, at)
}

func (c *Conn) setTimer(chatJID string, seconds uint32, at time.Time) {
	if now := c.now(); at.After(now) {
		at = now
	}
	if err := c.store.SetChatTimer(chatJID, seconds, at.UnixMilli()); err != nil {
		c.log.Warn("failed to store the disappearing messages timer", "error", err)
	}
}

// historyTimers keeps the timer of every conversation of a history sync, whatever the
// import window: it is a setting of the chat, not one of its messages.
func (c *Conn) historyTimers(ctx context.Context, cl waClient, convs []*waHistorySync.Conversation) {
	for _, conv := range convs {
		at := conv.GetEphemeralSettingTimestamp()
		chat, err := types.ParseJID(conv.GetID())
		if at <= 0 || err != nil || waproto.IsBroadcastJID(chat.String()) {
			continue
		}
		c.setTimer(c.canonicalChat(ctx, cl, chat).String(), conv.GetEphemeralExpiration(), time.Unix(at, 0))
	}
}

// applyTimer makes an outgoing message follow the disappearing messages timer of its chat,
// as the phone does. A failure to read the timer does not stop the send.
func (c *Conn) applyTimer(ctx context.Context, cl waClient, to types.JID, msg *waE2E.Message) {
	chatJID := c.canonicalChat(ctx, cl, to).String()
	seconds, setAt, err := c.store.ChatTimer(chatJID, c.OtherAddress(ctx, chatJID))
	if err != nil {
		c.log.Warn("failed to read the disappearing messages timer", "error", err)
		return
	}
	if seconds > 0 {
		waproto.SetTimer(msg, seconds, setAt/1000)
	}
}
