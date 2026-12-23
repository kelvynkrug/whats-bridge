package whatsapp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/store"
	"github.com/kelvynkrug/whats-bridge/internal/waproto"
)

// ingestSource says where a message came from. whatsmeow does not mark the offline queue,
// so live and offline are the same source: only a new insert counts.
type ingestSource int

const (
	sourceLive ingestSource = iota
	sourceHistory
)

const dayMs = int64(24 * time.Hour / time.Millisecond)

// parsedChange is an edit or revoke extracted from a message, with the new content when it
// is an edit.
type parsedChange struct {
	change domain.MessageChange
	edited *waE2E.Message
}

// ingest converts and stores one message and notifies the listeners. It returns true when
// the message was inserted. Every source goes through InsertMessageIfNew: a redelivery
// never overwrites, never counts as unread again and never fires OnMessage. History is
// stored without unread and without OnMessage.
func (c *Conn) ingest(ctx context.Context, cl waClient, evt *events.Message, source ingestSource) (bool, error) {
	info := &evt.Info
	if info.Chat.IsEmpty() {
		return false, nil
	}
	raw := evt.RawMessage
	if raw == nil {
		raw = evt.Message
	}
	// Status is not conversation. A group status arrives with the group's own JID and only
	// the stanza or the wrapper tells it apart; without this it would land among the
	// group's messages.
	if waproto.IsStatus(info, raw) {
		return false, nil
	}

	// Edits and deletes change the original, from any source; they never become messages.
	chat := c.canonicalChat(ctx, cl, info.Chat).String()
	if pc := parseChange(evt); pc != nil {
		pc.change.ChatJID = chat
		return false, c.applyIncomingChange(ctx, cl, evt, pc)
	}

	stored := c.parseMessage(evt)
	if stored == nil {
		return false, nil
	}
	stored.ChatJID = chat
	rawJSON, err := c.encode(info, waproto.UnwrapDeviceSent(raw))
	if err != nil {
		return false, err
	}
	inserted, err := c.store.InsertMessageIfNew(*stored, rawJSON)
	if err != nil || !inserted {
		return false, err
	}
	// The real phone behind a LID is the only way for the gate preview to show a true
	// number instead of formatting the LID as one.
	if err := c.updateChatAndContact(*stored, c.senderPhone(ctx, cl, info), source != sourceHistory && !waproto.IsSilent(evt.Message)); err != nil {
		return true, err
	}
	if source == sourceHistory {
		return true, nil
	}
	c.learnTimer(chat, evt)
	c.log.Debug("message received", "chat", stored.ChatJID, "type", stored.Type)
	c.notify(*stored)
	return true, nil
}

// notify calls the OnMessage listeners; a panicking listener does not stop the others.
func (c *Conn) notify(m domain.StoredMessage) {
	c.mu.Lock()
	listeners := append([]func(domain.StoredMessage){}, c.listeners...)
	c.mu.Unlock()
	for _, cb := range listeners {
		func() {
			defer func() {
				if r := recover(); r != nil {
					c.log.Error("onMessage callback panicked", "panic", r)
				}
			}()
			cb(m)
		}()
	}
}

// parseMessage converts an event into a StoredMessage, or nil for messages without
// content of their own (device sync, album headers, media copies, key distribution only).
func (c *Conn) parseMessage(evt *events.Message) *domain.StoredMessage {
	msg := evt.Message
	if msg == nil || !waproto.HasContent(msg) || waproto.IsDeviceSyncMessage(msg) || waproto.IsRedundantMessage(msg) {
		return nil
	}
	if raw := evt.RawMessage; raw != nil && waproto.IsRedundantMessage(waproto.UnwrapDeviceSent(raw)) {
		return nil
	}
	info := &evt.Info
	var senderJID *string
	if !info.IsFromMe {
		senderJID = domain.Ptr(senderOf(info))
	}
	var senderName *string
	if info.PushName != "" {
		senderName = domain.Ptr(info.PushName)
	}
	ts := info.Timestamp.Unix()
	if info.Timestamp.IsZero() || ts <= 0 {
		ts = c.now().Unix()
	}
	id := info.ID
	if id == "" {
		id = randomID()
	}
	typ := waproto.MessageType(msg)
	hasMedia := waproto.HasMedia(typ)
	state := domain.MediaNone
	if hasMedia {
		state = domain.MediaPending
	}
	return &domain.StoredMessage{
		ID:         id,
		ChatJID:    info.Chat.ToNonAD().String(),
		SenderJID:  senderJID,
		SenderName: senderName,
		FromMe:     info.IsFromMe,
		TS:         ts * 1000,
		Type:       domain.MessageType(typ),
		Text:       waproto.ExtractText(msg),
		Caption:    waproto.ExtractCaption(msg),
		ViewOnce:   evt.IsViewOnce,
		QuotedText: waproto.QuotedText(msg),
		HasMedia:   hasMedia,
		MediaState: state,
	}
}

// senderOf is the sender without device, falling back to the chat.
func senderOf(info *types.MessageInfo) string {
	if info.Sender.IsEmpty() {
		return info.Chat.ToNonAD().String()
	}
	return info.Sender.ToNonAD().String()
}

func randomID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// senderPhone is the phone JID behind a LID sender: the alternate address WhatsApp sent
// with the message, or the LID mapping of the whatsmeow store. Nil for own messages and
// when unknown.
func (c *Conn) senderPhone(ctx context.Context, cl waClient, info *types.MessageInfo) *string {
	if info.IsFromMe {
		return nil
	}
	if alt := info.SenderAlt; alt.Server == types.DefaultUserServer {
		return domain.Ptr(alt.ToNonAD().String())
	}
	sender := info.Sender
	if sender.IsEmpty() {
		sender = info.Chat
	}
	if sender.Server == types.DefaultUserServer {
		return domain.Ptr(sender.ToNonAD().String())
	}
	if sender.Server != types.HiddenUserServer || cl == nil {
		return nil
	}
	pn, err := cl.PNForLID(ctx, sender.ToNonAD())
	if err != nil || pn.IsEmpty() {
		return nil
	}
	return domain.Ptr(pn.ToNonAD().String())
}

// parseChange reads an edit or delete-for-everyone protocolMessage, or nil for any other
// message. Who made the change comes from the outer message; the target is
// protocolMessage.key.id. whatsmeow already unwrapped the editedMessage wrapper newer
// clients use.
func parseChange(evt *events.Message) *parsedChange {
	p := evt.Message.GetProtocolMessage()
	if p == nil || p.Type == nil {
		return nil
	}
	kind := waproto.MessageChangeKind(p.GetType())
	target := p.GetKey().GetID()
	if kind == "" || target == "" {
		return nil
	}
	info := &evt.Info
	var edited *waE2E.Message
	if kind == waproto.ChangeEdit {
		edited = p.GetEditedMessage()
	}
	at := p.GetTimestampMS()
	if at <= 0 && !info.Timestamp.IsZero() {
		at = info.Timestamp.Unix() * 1000
	}
	if at <= 0 {
		at = time.Now().UnixMilli()
	}
	change := domain.MessageChange{
		Kind:     kind,
		ChatJID:  info.Chat.ToNonAD().String(),
		TargetID: target,
		FromMe:   info.IsFromMe,
		At:       at,
	}
	if !info.IsFromMe {
		change.SenderJID = domain.Ptr(senderOf(info))
	}
	if edited != nil {
		inner, _ := waproto.Unwrap(edited)
		change.Text = waproto.ExtractText(inner)
		change.Caption = waproto.ExtractCaption(inner)
	}
	return &parsedChange{change: change, edited: edited}
}

// applyIncomingChange applies an edit or delete that arrived (from someone else or from
// the user's own devices).
//
// An edit of a text message that is not in the database becomes the message itself,
// already edited: pairing history only carries the edited version, and this is the only
// way not to lose the content. A delete of a message not in the database is ignored: there
// is nothing to delete, and whoever deleted may not even be the author (group admin).
func (c *Conn) applyIncomingChange(ctx context.Context, cl waClient, evt *events.Message, pc *parsedChange) error {
	result, err := c.applyChange(pc.change)
	if err != nil {
		return err
	}
	if result.Outcome == store.ChangeMissing && pc.change.Kind == waproto.ChangeEdit && pc.edited != nil {
		inner, viewOnce := waproto.Unwrap(pc.edited)
		if waproto.MessageType(inner) == waproto.TypeText {
			original := *evt
			original.Info.ID = pc.change.TargetID
			original.RawMessage = pc.edited
			original.Message = inner
			original.IsViewOnce = viewOnce
			if stored := c.parseMessage(&original); stored != nil {
				rawJSON, err := c.encode(&original.Info, pc.edited)
				if err != nil {
					return err
				}
				inserted, err := c.store.InsertMessageIfNew(*stored, rawJSON)
				if err != nil {
					return err
				}
				if inserted {
					if err := c.updateChatAndContact(*stored, c.senderPhone(ctx, cl, &original.Info), false); err != nil {
						return err
					}
					if result, err = c.applyChange(pc.change); err != nil {
						return err
					}
				}
			}
		}
	}
	c.log.Debug("edit or delete received", "chat", pc.change.ChatJID, "kind", pc.change.Kind, "outcome", result.Outcome)
	return nil
}

// applyChange applies a change in the database and removes from disk the media of a
// deleted message.
func (c *Conn) applyChange(change domain.MessageChange) (store.MessageChangeResult, error) {
	result, err := c.store.ApplyMessageChange(change)
	if err != nil {
		return result, err
	}
	if change.Kind == waproto.ChangeRevoke && result.Outcome == store.ChangeApplied && result.MediaFiles != nil {
		files := *result.MediaFiles
		go func() {
			if err := c.removeMedia(files, c.mediaDir); err != nil {
				c.log.Warn("failed to remove the media of a deleted message", "id", change.TargetID, "error", err)
			}
		}()
	}
	return result, nil
}

// updateChatAndContact updates chats and contacts from a normalized message. With
// countUnread false (history, reactions and the like) the chat is recorded without adding to
// unread.
func (c *Conn) updateChatAndContact(m domain.StoredMessage, senderPhone *string, countUnread bool) error {
	isGroup := isGroupJID(m.ChatJID)
	unread := 0
	if !m.FromMe && countUnread {
		unread = 1
	}
	ts := m.TS
	if err := c.store.UpsertChat(domain.ChatSummary{JID: m.ChatJID, IsGroup: isGroup, LastMessageAt: &ts, UnreadCount: unread}); err != nil {
		return err
	}
	if m.SenderJID != nil {
		rec := domain.ContactRecord{JID: *m.SenderJID, PushName: m.SenderName, PhoneJID: senderPhone}
		if m.FromMe {
			rec.LastOutboundAt = &ts
		} else {
			rec.LastInboundAt = &ts
		}
		if err := c.store.UpsertContact(rec); err != nil {
			return err
		}
	}
	// A LID-addressed direct chat: the other party is the chat itself, so the real phone
	// also belongs to the chat JID, which is what the gate preview masks.
	if !isGroup && !m.FromMe && (m.SenderJID == nil || m.ChatJID != *m.SenderJID) {
		rec := domain.ContactRecord{JID: m.ChatJID, PushName: m.SenderName, PhoneJID: senderPhone, LastInboundAt: &ts}
		if err := c.store.UpsertContact(rec); err != nil {
			return err
		}
	}
	return nil
}

// importHistory imports the history the phone sends right after pairing, only the last
// historyDays days (the phone already limits it through RecentSyncDaysLimit), and the older
// messages FetchHistory asked for, which have no limit of days. History is
// not new mail: no unread, no overwrite, no OnMessage. It also names the chats.
//
// A store failure does not stop the import, but the result is false so the event handler
// reports failure. The pinned whatsmeow ignores that result for history (the receipt
// went out before the download), so a failure is only logged at error level.
func (c *Conn) importHistory(ctx context.Context, cl waClient, hs *events.HistorySync) bool {
	if hs.Data == nil {
		return true
	}
	c.storePushNames(ctx, cl, hs.Data.GetPushnames())
	onDemand := hs.Data.GetSyncType() == waHistorySync.HistorySync_ON_DEMAND
	c.historyTimers(ctx, cl, hs.Data.GetConversations())
	if c.historyDays <= 0 && !onDemand {
		return true
	}
	cutoff := c.nowMs() - int64(c.historyDays)*dayMs
	if onDemand {
		cutoff = 0
	}
	chats := map[string]int{}
	var own types.JID
	if cl != nil {
		own = cl.OwnJID()
	}
	received, imported, failed := 0, 0, 0
	for _, conv := range hs.Data.GetConversations() {
		chat, err := types.ParseJID(conv.GetID())
		if err != nil {
			continue
		}
		chat = chat.ToNonAD()
		if waproto.IsBroadcastJID(chat.String()) {
			continue
		}
		added := 0
		for _, hm := range conv.GetMessages() {
			wm := hm.GetMessage()
			if wm == nil {
				continue
			}
			received++
			if int64(wm.GetMessageTimestamp())*1000 < cutoff {
				continue
			}
			evt := webMessageToEvent(wm, chat, own)
			ok, err := c.ingest(ctx, cl, evt, sourceHistory)
			if err != nil {
				c.log.Warn("failed to import history message", "id", evt.Info.ID, "error", err)
				failed++
				continue
			}
			if ok {
				imported++
				added++
			}
		}
		jid := c.canonicalChat(ctx, cl, chat).String()
		chats[jid] += added
		name := strings.TrimSpace(conv.GetName())
		if name == "" || int64(conv.GetConversationTimestamp())*1000 < cutoff {
			continue
		}
		if err := c.store.UpsertChat(domain.ChatSummary{JID: jid, Name: &name, IsGroup: isGroupJID(jid)}); err != nil {
			c.log.Warn("failed to name chat from history", "error", err)
			failed++
		}
	}
	c.log.Info("WhatsApp history imported", "imported", imported, "received", received,
		"days", c.historyDays, "syncType", hs.Data.GetSyncType().String(), "progress", hs.Data.GetProgress())
	if imported > 0 {
		c.fillSenderNames()
	}
	if onDemand {
		c.historyArrived(hs.Notification.GetPeerDataRequestSessionID(), chats)
	}
	if failed > 0 {
		c.log.Error("part of the WhatsApp history was not stored", "failed", failed)
		return false
	}
	return true
}

// storePushNames saves the push names the history sync sends apart from the messages:
// history messages carry no pushName of their own. A name keyed by a phone JID also goes
// to its LID, the sender of most group messages, and vice versa.
func (c *Conn) storePushNames(ctx context.Context, cl waClient, names []*waHistorySync.Pushname) {
	stored := 0
	for _, pn := range names {
		name := strings.TrimSpace(pn.GetPushname())
		if name == "" || name == "-" {
			continue
		}
		jid, err := types.ParseJID(pn.GetID())
		if err != nil || jid.IsEmpty() {
			continue
		}
		if c.savePushName(ctx, cl, jid.ToNonAD(), types.EmptyJID, name) {
			stored++
		}
	}
	if stored > 0 {
		c.log.Info("contact names synced", "names", stored)
		c.fillSenderNames()
	}
}

// canonicalChat is the key a direct chat is stored under. WhatsApp addresses a person by
// phone JID or by LID depending on where the message comes from (history, live, our own
// sends), and the same conversation would split in two. The LID is what live messages
// use, so a phone JID whose LID is known becomes the LID. Groups and unknown phones stay.
func (c *Conn) canonicalChat(ctx context.Context, cl waClient, chat types.JID) types.JID {
	chat = chat.ToNonAD()
	if chat.Server != types.DefaultUserServer || cl == nil {
		return chat
	}
	lid, err := cl.LIDForPN(ctx, chat)
	if err != nil || lid.IsEmpty() {
		return chat
	}
	return lid.ToNonAD()
}

// CanonicalChat is canonicalChat for a JID string, for the send gate: drafts, the per chat
// interval and the quote check must all see one conversation, whatever address the agent
// used. An invalid JID comes back unchanged.
func (c *Conn) CanonicalChat(ctx context.Context, jid string) string {
	parsed, err := types.ParseJID(jid)
	if err != nil {
		return jid
	}
	return c.canonicalChat(ctx, c.current(), parsed).String()
}

// OtherAddress returns the other address WhatsApp knows for a person: the LID of a phone
// JID or the phone of a LID. Empty when unknown, for groups and for invalid JIDs.
func (c *Conn) OtherAddress(ctx context.Context, jid string) string {
	parsed, err := types.ParseJID(jid)
	cl := c.current()
	if err != nil || cl == nil {
		return ""
	}
	parsed = parsed.ToNonAD()
	var other types.JID
	switch parsed.Server {
	case types.DefaultUserServer:
		other, err = cl.LIDForPN(ctx, parsed)
	case types.HiddenUserServer:
		other, err = cl.PNForLID(ctx, parsed)
	default:
		return ""
	}
	if err != nil || other.IsEmpty() {
		return ""
	}
	return other.ToNonAD().String()
}

// mergeSplitChats folds every direct chat stored under a phone JID into its LID chat, and
// records the phone on the LID contact so previews keep showing the real number.
func (c *Conn) mergeSplitChats(cl waClient) {
	phones, err := c.store.ListDirectPhoneChats()
	if err != nil {
		c.log.Warn("failed to list direct chats to merge", "error", err)
		return
	}
	chats, messages := 0, 0
	for _, jid := range phones {
		pn, err := types.ParseJID(jid)
		if err != nil {
			continue
		}
		lid := c.canonicalChat(c.bg, cl, pn)
		if lid == pn.ToNonAD() {
			continue
		}
		if err := c.store.UpsertContact(domain.ContactRecord{JID: lid.String(), PhoneJID: domain.Ptr(pn.ToNonAD().String())}); err != nil {
			c.log.Warn("failed to link a LID to its phone", "error", err)
		}
		n, err := c.store.MergeChat(jid, lid.String())
		if err != nil {
			c.log.Warn("failed to merge a split chat", "error", err)
			continue
		}
		chats++
		messages += n
	}
	if chats > 0 {
		c.log.Info("direct chats merged into their LID", "chats", chats, "messages", messages)
	}
}

// syncContactNames copies the names whatsmeow already keeps into contacts: the push names
// (from the history sync list and from messages) and the names saved in the address book
// (from the app state sync). Then it names the messages that lack one. It covers the names
// that arrived before this version stored them, and costs one pass per connect.
//
// It runs again when the address book finishes a full sync: on a fresh pairing that sync
// ends after the connection opens, and whatsmeow stores it without one event per contact.
// A saved name the session store no longer has was removed on the phone and is cleared.
func (c *Conn) syncContactNames(cl waClient) {
	c.namesMu.Lock()
	defer c.namesMu.Unlock()
	names, err := cl.ContactNames(c.bg)
	if err != nil {
		c.log.Warn("failed to read contact names from the session store", "error", err)
		return
	}
	stored := 0
	var saved []string
	var records []domain.ContactRecord
	for jid, n := range names {
		push, name := strings.TrimSpace(n.Push), strings.TrimSpace(n.Saved)
		if push == "-" {
			push = ""
		}
		if push == "" && name == "" {
			continue
		}
		recs := c.contactRecords(c.bg, cl, jid.ToNonAD(), types.EmptyJID, push, name)
		if len(recs) == 0 {
			continue
		}
		stored++
		records = append(records, recs...)
		if name != "" {
			for _, r := range recs {
				saved = append(saved, r.JID)
			}
		}
	}
	if c.bg.Err() != nil {
		// Shutting down: the lookups above may have failed halfway, and a short list would
		// clear names that are still saved.
		return
	}
	if err := c.store.UpsertContacts(records); err != nil {
		// Without the names of this pass, clearing the others would wipe saved names.
		c.log.Warn("failed to store contact names", "error", err)
		return
	}
	// A session with no saved name at all has not received the address book yet (a device
	// just paired again): nothing can be told apart as removed.
	cleared := 0
	if len(saved) > 0 {
		if cleared, err = c.store.KeepSavedNames(saved); err != nil {
			c.log.Warn("failed to clear the names of removed contacts", "error", err)
		}
	}
	c.log.Info("contact names synced from the session store", "contacts", stored, "removed", cleared)
	c.fillSenderNames()
}

// forgetSavedName clears the address book name of a contact the owner removed.
func (c *Conn) forgetSavedName(ctx context.Context, cl waClient, jid, alt types.JID) {
	c.namesMu.Lock()
	defer c.namesMu.Unlock()
	phone, lid, ok := c.bothJIDs(ctx, cl, jid, alt)
	if !ok {
		return
	}
	if err := c.store.ClearSavedName(jidStrings(phone, lid)...); err != nil {
		c.log.Warn("failed to clear the name of a removed contact", "error", err)
	}
}

// ForgetContact clears the names the session store keeps for a person, given by all of their
// addresses. Without it, syncContactNames would bring a deleted contact back on the next
// connection. It needs the paired session, which also knows the LID of a phone.
func (c *Conn) ForgetContact(ctx context.Context, addresses ...string) error {
	cl, err := c.requireClient()
	if err != nil {
		return err
	}
	if !cl.HasSession() {
		return ErrNotConnected
	}
	jids := make([]types.JID, 0, len(addresses))
	for _, addr := range addresses {
		jid, err := types.ParseJID(addr)
		if err != nil {
			return err
		}
		jids = append(jids, jid)
	}
	c.namesMu.Lock()
	defer c.namesMu.Unlock()
	return cl.ForgetContactNames(ctx, jids)
}

// jidStrings returns the non-empty JIDs, as stored in contacts.
func jidStrings(jids ...types.JID) []string {
	var out []string
	for _, j := range jids {
		if !j.IsEmpty() {
			out = append(out, j.ToNonAD().String())
		}
	}
	return out
}

// bothJIDs returns the phone JID and the LID of a contact given one of them, resolving the
// other through the session store when alt does not carry it. Either may come back empty;
// ok is false for anything that is not a person.
func (c *Conn) bothJIDs(ctx context.Context, cl waClient, jid, alt types.JID) (phone, lid types.JID, ok bool) {
	switch jid.Server {
	case types.HiddenUserServer:
		lid, phone = jid, alt
		if phone.IsEmpty() && cl != nil {
			phone, _ = cl.PNForLID(ctx, jid)
		}
	case types.DefaultUserServer:
		phone, lid = jid, alt
		if lid.IsEmpty() && cl != nil {
			lid, _ = cl.LIDForPN(ctx, jid)
		}
	default:
		return types.EmptyJID, types.EmptyJID, false
	}
	return phone, lid, true
}

// savePushName records the push name of jid and of its alternate JID.
func (c *Conn) savePushName(ctx context.Context, cl waClient, jid, alt types.JID, name string) bool {
	return c.saveContactNames(ctx, cl, jid, alt, name, "")
}

// saveContactNames records the names of jid and of its alternate JID (LID <-> phone),
// resolving the alternate through the session store when it is not given. An empty name is
// left as it is in the store.
func (c *Conn) saveContactNames(ctx context.Context, cl waClient, jid, alt types.JID, push, saved string) bool {
	records := c.contactRecords(ctx, cl, jid, alt, push, saved)
	if len(records) == 0 {
		return false
	}
	if err := c.store.UpsertContacts(records); err != nil {
		c.log.Warn("failed to store contact name", "error", err)
		return false
	}
	return true
}

// contactRecords builds the contact rows that carry the names of jid: one for the phone
// and one for the LID, whichever are known. The LID row also records its phone.
func (c *Conn) contactRecords(ctx context.Context, cl waClient, jid, alt types.JID, push, saved string) []domain.ContactRecord {
	phone, lid, ok := c.bothJIDs(ctx, cl, jid, alt)
	if !ok {
		return nil
	}
	var out []domain.ContactRecord
	for _, j := range []types.JID{phone, lid} {
		if j.IsEmpty() {
			continue
		}
		rec := domain.ContactRecord{JID: j.ToNonAD().String()}
		if push != "" {
			rec.PushName = &push
		}
		if saved != "" {
			rec.SavedName = &saved
		}
		if j == lid && !phone.IsEmpty() {
			rec.PhoneJID = domain.Ptr(phone.ToNonAD().String())
		}
		out = append(out, rec)
	}
	return out
}

// fillSenderNames names the stored messages that arrived before their sender's name.
func (c *Conn) fillSenderNames() {
	n, err := c.store.FillMissingSenderNames()
	if err != nil {
		c.log.Warn("failed to fill sender names", "error", err)
		return
	}
	if n > 0 {
		c.log.Info("sender names filled from contacts", "messages", n)
	}
}

// webMessageToEvent turns a WebMessageInfo (history or stored raw_json) into the event a
// live message would be. Unlike whatsmeow's ParseWebMessage it keeps edits as protocol
// messages, so they are applied to the original, and it does not need a logged in client.
func webMessageToEvent(wm *waWeb.WebMessageInfo, chat, own types.JID) *events.Message {
	key := wm.GetKey()
	if chat.IsEmpty() {
		chat, _ = types.ParseJID(key.GetRemoteJID())
		chat = chat.ToNonAD()
	}
	info := types.MessageInfo{
		MessageSource: types.MessageSource{
			Chat:     chat,
			IsFromMe: key.GetFromMe(),
			IsGroup:  chat.Server == types.GroupServer,
		},
		ID:       key.GetID(),
		PushName: wm.GetPushName(),
	}
	if ts := wm.GetMessageTimestamp(); ts > 0 {
		info.Timestamp = time.Unix(int64(ts), 0)
	}
	switch {
	case info.IsFromMe:
		info.Sender = own
	case chat.Server == types.DefaultUserServer || chat.Server == types.HiddenUserServer ||
		chat.Server == types.NewsletterServer || chat.Server == types.BotServer:
		info.Sender = chat
	default:
		participant := wm.GetParticipant()
		if participant == "" {
			participant = key.GetParticipant()
		}
		if p, err := types.ParseJID(participant); err == nil && participant != "" {
			info.Sender = p
		} else {
			info.Sender = chat
		}
	}
	evt := &events.Message{Info: info, RawMessage: wm.GetMessage(), SourceWebMsg: wm}
	return evt.UnwrapRaw()
}

// ReapplyStoredChanges reapplies the edits and deletes that older versions stored as
// 'unknown' messages and removes those rows. It runs at daemon boot; with nothing pending
// it is a single query. It returns how many rows were removed.
func (c *Conn) ReapplyStoredChanges() (int, error) {
	rows, err := c.store.ListStoredMessageChanges()
	if err != nil {
		return 0, err
	}
	cl := c.current()
	var own types.JID
	if cl != nil {
		own = cl.OwnJID()
	}
	removed := 0
	for _, row := range rows {
		if wm := c.decode(row.RawJSON); wm != nil {
			evt := webMessageToEvent(wm, types.EmptyJID, own)
			if pc := parseChange(evt); pc != nil {
				if err := c.applyIncomingChange(c.bg, cl, evt, pc); err != nil {
					c.log.Warn("failed to reapply a stored edit or delete", "id", row.ID, "error", err)
				}
			}
		} else {
			c.log.Warn("failed to parse a stored edit or delete", "id", row.ID)
		}
		if err := c.store.DropMessage(row.ID); err != nil {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

// getMessageForRetry is whatsmeow's fallback when a recipient asks to resend a message it
// could not decrypt and the retry store does not have it. It only returns the content of
// a message the account itself sent in that same chat: a forged retry receipt asking for
// a received message would make the account resend it as its own. The chat may arrive
// as a LID.
func (c *Conn) getMessageForRetry(_, to types.JID, id types.MessageID) *waE2E.Message {
	m, err := c.store.GetMessage(id)
	if err != nil || m == nil || !m.FromMe {
		return nil
	}
	ctx, cancel := context.WithTimeout(c.bg, 5*time.Second)
	defer cancel()
	if !c.sameChat(ctx, m.ChatJID, to) {
		return nil
	}
	raw, err := c.store.GetRawJSON(id)
	if err != nil {
		return nil
	}
	wm := c.decode(raw)
	if wm == nil {
		return nil
	}
	return wm.GetMessage()
}

// sameChat reports whether a stored chat JID and a JID from the network are the same
// chat, following the LID to phone mapping in both directions.
func (c *Conn) sameChat(ctx context.Context, chatJID string, to types.JID) bool {
	to = to.ToNonAD()
	if to.String() == chatJID {
		return true
	}
	cl := c.current()
	if cl == nil {
		return false
	}
	var alt types.JID
	var err error
	switch to.Server {
	case types.HiddenUserServer:
		alt, err = cl.PNForLID(ctx, to)
	case types.DefaultUserServer:
		alt, err = cl.LIDForPN(ctx, to)
	}
	return err == nil && !alt.IsEmpty() && alt.ToNonAD().String() == chatJID
}

func isGroupJID(jid string) bool { return strings.HasSuffix(jid, "@"+types.GroupServer) }

// normalizeJID removes the device suffix of a JID ("5511...:12@s.whatsapp.net").
func normalizeJID(jid string) string {
	parsed, err := types.ParseJID(jid)
	if err != nil {
		return jid
	}
	return parsed.ToNonAD().String()
}
