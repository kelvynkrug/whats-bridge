package whatsapp

import (
	"time"

	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/waproto"
)

// missingTimeout is how long a message that arrived without content may take to come from
// the phone before it is reported as missing. The phone may take several minutes, and a late
// answer still arrives as a normal message.
const missingTimeout = time.Minute

// OnMissing registers a callback for a message that arrived without content and did not
// come from the phone in time. It may still arrive later, as a normal message.
func (c *Conn) OnMissing(cb func(domain.MissingMessage)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onMissing = cb
}

// expectMessage waits for the content of a message this device could not read. WhatsApp
// delivers some messages only to the phone, such as the first one of a person who came from
// an ad; whatsmeow asks the phone for them (AutomaticMessageRerequestFromPhone) and the
// answer is a normal Message event with the same id.
func (c *Conn) expectMessage(cl waClient, e *events.UndecryptableMessage) {
	info := e.Info
	// An edit arrives with the id of the original message, so its own never would.
	if info.IsFromMe || info.Edit != types.EditAttributeEmpty || info.Chat.IsEmpty() || waproto.IsStatus(&info, nil) || e.DecryptFailMode == events.DecryptFailHide {
		return
	}
	// A reaction is not worth a report.
	if info.Type == "reaction" {
		return
	}
	// These are hidden from linked devices on purpose, and the phone does not send them.
	if e.UnavailableType == events.UnavailableTypeViewOnce || e.UnavailableType == events.UnavailableTypeSenderDrop {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, waiting := c.missing[info.ID]; waiting || c.closed {
		return
	}
	c.missing[info.ID] = time.AfterFunc(c.missingTimeout, func() { c.reportMissing(cl, info) })
}

// messageArrived stops waiting for a message.
func (c *Conn) messageArrived(id types.MessageID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if timer, ok := c.missing[id]; ok {
		timer.Stop()
		delete(c.missing, id)
	}
}

func (c *Conn) reportMissing(cl waClient, info types.MessageInfo) {
	c.mu.Lock()
	_, waiting := c.missing[info.ID]
	delete(c.missing, info.ID)
	cb := c.onMissing
	stale := c.closed || c.client != cl
	c.mu.Unlock()
	if !waiting || stale {
		return
	}
	// The history the phone sends may have brought it.
	if stored, err := c.store.GetMessage(info.ID); err == nil && stored != nil {
		return
	}
	m := domain.MissingMessage{ID: info.ID, ChatJID: c.canonicalChat(c.bg, cl, info.Chat).String(), TS: info.Timestamp.UnixMilli()}
	if info.PushName != "" {
		m.SenderName = domain.Ptr(info.PushName)
	}
	c.log.Warn("a message arrived without content and the phone did not send it", "id", m.ID)
	if cb != nil {
		cb(m)
	}
}
