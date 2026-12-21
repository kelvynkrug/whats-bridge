package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/waproto"
)

// QuoteRef is a received message a reply quotes. It comes from the stored raw_json, which
// keeps the full key: in a group the participant identifies who wrote the quoted message,
// and without it the quote does not render on the phone.
type QuoteRef struct {
	ID      string
	ChatJID string
	FromMe  bool
	// Participant is who wrote the quoted message; empty when FromMe.
	Participant string
	// Message is the quoted content, unwrapped and reduced to its main field.
	Message *waE2E.Message
}

// BuildQuoted rebuilds the quote of a stored message, or nil when the message or its raw
// content is unknown.
func (c *Conn) BuildQuoted(messageID string) (*QuoteRef, error) {
	raw, err := c.store.GetRawJSON(messageID)
	if err != nil {
		return nil, err
	}
	wm := c.decode(raw)
	if wm == nil || wm.GetKey().GetID() == "" || wm.GetMessage() == nil {
		return nil, nil
	}
	key := wm.GetKey()
	q := &QuoteRef{
		ID:      key.GetID(),
		ChatJID: normalizeJID(key.GetRemoteJID()),
		FromMe:  key.GetFromMe(),
		Message: quotedContent(wm.GetMessage()),
	}
	if !q.FromMe {
		participant := wm.GetParticipant()
		if participant == "" {
			participant = key.GetParticipant()
		}
		if participant == "" {
			participant = key.GetRemoteJID()
		}
		q.Participant = normalizeJID(participant)
	}
	return q, nil
}

// quotedContent keeps only the main field of a message (the first set one, besides key
// distribution and context metadata) and drops its contextInfo, as WhatsApp clients do
// when quoting.
func quotedContent(m *waE2E.Message) *waE2E.Message {
	inner, _ := waproto.Unwrap(m)
	if inner == nil {
		return nil
	}
	src := inner.ProtoReflect()
	out := &waE2E.Message{}
	dst := out.ProtoReflect()
	fields := src.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		switch fd.Name() {
		case "senderKeyDistributionMessage", "fastRatchetKeySenderKeyDistributionMessage", "messageContextInfo":
			continue
		}
		if !src.Has(fd) {
			continue
		}
		v := src.Get(fd)
		if fd.Kind() == protoreflect.MessageKind && !fd.IsList() && !fd.IsMap() {
			clone := proto.Clone(v.Message().Interface())
			if ci := clone.ProtoReflect().Descriptor().Fields().ByName("contextInfo"); ci != nil {
				clone.ProtoReflect().Clear(ci)
			}
			v = protoreflect.ValueOfMessage(clone.ProtoReflect())
		}
		dst.Set(fd, v)
		break
	}
	return out
}

// ContextInfo builds the contextInfo of an outgoing message: the quote and the mentioned
// JIDs. It returns nil when there is neither. WhatsApp only notifies who is in mentions;
// the recipient's app renders each mention by matching a literal @digits in the text,
// which the gate guarantees.
func (c *Conn) ContextInfo(quoted *QuoteRef, chatJID string, mentions []string) *waE2E.ContextInfo {
	if quoted == nil && len(mentions) == 0 {
		return nil
	}
	ci := &waE2E.ContextInfo{}
	if len(mentions) > 0 {
		ci.MentionedJID = append([]string(nil), mentions...)
	}
	if quoted != nil {
		participant := quoted.Participant
		if quoted.FromMe {
			if cl := c.current(); cl != nil && !cl.OwnJID().IsEmpty() {
				participant = cl.OwnJID().String()
			}
		}
		ci.StanzaID = proto.String(quoted.ID)
		if participant != "" {
			ci.Participant = proto.String(participant)
		}
		ci.QuotedMessage = quoted.Message
		if quoted.ChatJID != "" && quoted.ChatJID != chatJID {
			ci.RemoteJID = proto.String(quoted.ChatJID)
		}
	}
	return ci
}

// SendText sends plain text to a chat. quoted marks it as a reply and mentions fills
// contextInfo.mentionedJID. The message is recorded in messages, since whatsmeow does not
// echo our own sends: an agent that sends and then reads the chat must see it.
func (c *Conn) SendText(ctx context.Context, chatJID, text string, quoted *QuoteRef, mentions []string) (string, error) {
	cl, err := c.requireClient()
	if err != nil {
		return "", err
	}
	to, err := parseChat(chatJID)
	if err != nil {
		return "", err
	}
	msg := &waE2E.Message{}
	if ci := c.ContextInfo(quoted, chatJID, mentions); ci != nil {
		msg.ExtendedTextMessage = &waE2E.ExtendedTextMessage{Text: proto.String(text), ContextInfo: ci}
	} else {
		msg.Conversation = proto.String(text)
	}
	c.applyTimer(ctx, cl, to, msg)
	resp, err := cl.SendMessage(ctx, to, msg)
	if err != nil {
		return "", err
	}
	if resp.ID == "" {
		return "", errors.New("send returned no message id")
	}
	c.markOutbound(chatJID)
	c.recordOutgoing(cl, to, resp, domain.TypeText, domain.Ptr(text), nil, msg)
	return resp.ID, nil
}

// SendMessage sends a message built elsewhere (media/outbound builds the media protos)
// and records it like SendText. The type comes from the message; text and caption are
// the caption.
func (c *Conn) SendMessage(ctx context.Context, chatJID string, msg *waE2E.Message) (string, error) {
	cl, err := c.requireClient()
	if err != nil {
		return "", err
	}
	to, err := parseChat(chatJID)
	if err != nil {
		return "", err
	}
	c.applyTimer(ctx, cl, to, msg)
	resp, err := cl.SendMessage(ctx, to, msg)
	if err != nil {
		return "", err
	}
	if resp.ID == "" {
		return "", errors.New("send returned no message id")
	}
	c.markOutbound(chatJID)
	inner, _ := waproto.Unwrap(msg)
	typ := domain.MessageType(waproto.MessageType(inner))
	if typ == domain.TypeUnknown {
		typ = domain.TypeDocument
	}
	caption := waproto.ExtractCaption(inner)
	text := caption
	if typ == domain.TypeText {
		text = waproto.ExtractText(inner)
	}
	c.recordOutgoing(cl, to, resp, typ, text, caption, msg)
	return resp.ID, nil
}

// Upload encrypts and uploads media for a message built elsewhere.
func (c *Conn) Upload(ctx context.Context, data []byte, mediaType whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
	cl, err := c.requireClient()
	if err != nil {
		return whatsmeow.UploadResponse{}, err
	}
	return cl.Upload(ctx, data, mediaType)
}

func parseChat(chatJID string) (types.JID, error) {
	to, err := types.ParseJID(chatJID)
	if err != nil {
		return types.EmptyJID, fmt.Errorf("invalid chat JID %q: %w", chatJID, err)
	}
	return to, nil
}

// markOutbound records the last outbound contact after a successful send.
func (c *Conn) markOutbound(chatJID string) {
	now := c.nowMs()
	if err := c.store.UpsertContact(domain.ContactRecord{JID: chatJID, LastOutboundAt: &now}); err != nil {
		c.log.Error("failed to record outbound contact", "error", err)
	}
}

// recordOutgoing stores a message we sent. A failure here is logged and never undoes a
// send that already went out.
func (c *Conn) recordOutgoing(cl waClient, to types.JID, resp whatsmeow.SendResponse, typ domain.MessageType, text, caption *string, msg *waE2E.Message) {
	c.mu.Lock()
	me := c.state.Me
	c.mu.Unlock()
	chatJID := c.canonicalChat(c.bg, cl, to).String()
	stored := domain.StoredMessage{
		ID:         resp.ID,
		ChatJID:    chatJID,
		FromMe:     true,
		TS:         c.nowMs(),
		Type:       typ,
		Text:       text,
		Caption:    caption,
		HasMedia:   typ != domain.TypeText,
		MediaState: domain.MediaNone,
	}
	if stored.HasMedia {
		stored.MediaState = domain.MediaPending
	}
	if me != nil {
		stored.SenderJID = domain.Ptr(me.JID)
		stored.SenderName = me.Name
	}
	info := types.MessageInfo{
		MessageSource: types.MessageSource{Chat: to.ToNonAD(), Sender: cl.OwnJID(), IsFromMe: true, IsGroup: to.Server == types.GroupServer},
		ID:            resp.ID,
		Timestamp:     resp.Timestamp,
	}
	if info.Timestamp.IsZero() {
		info.Timestamp = c.now()
	}
	rawJSON, err := c.encode(&info, msg)
	if err != nil {
		c.log.Warn("failed to encode sent message", "id", resp.ID, "error", err)
		rawJSON = "{}"
	}
	if err := c.store.UpsertMessage(stored, rawJSON); err != nil {
		c.log.Error("failed to record sent message", "id", resp.ID, "error", err)
		return
	}
	ts := stored.TS
	if err := c.store.UpsertChat(domain.ChatSummary{JID: chatJID, IsGroup: isGroupJID(chatJID), LastMessageAt: &ts}); err != nil {
		c.log.Error("failed to record sent message chat", "id", resp.ID, "error", err)
	}
}

// MarkOffline tells WhatsApp again that this device is unavailable. The gate calls it at
// the end of every send; react, edit, delete and mark read call it themselves.
//
// A linked device "in use" stops the phone's notifications, and the presence sent on
// connect only lasts until the first action. The daemon never sends available, typing or
// presence subscriptions. Best effort: a failure here does not undo the action.
func (c *Conn) MarkOffline(ctx context.Context) {
	cl := c.current()
	if cl == nil {
		return
	}
	err := cl.SendPresence(ctx, types.PresenceUnavailable)
	switch {
	case err == nil:
	case errors.Is(err, whatsmeow.ErrNoPushName):
		c.log.Warn("push name not synced yet; could not send the offline presence")
	default:
		c.log.Warn("failed to send the offline presence; the phone may not notify", "error", err)
	}
}

// SetTyping shows "typing" (or stops it) in a chat. WhatsApp only shows a chat state from
// a device that is online, so typing marks the device available first; the gate ends
// every send with MarkOffline, which brings the phone notifications back.
func (c *Conn) SetTyping(ctx context.Context, chatJID string, typing bool) error {
	cl := c.current()
	if cl == nil {
		return errors.New("not connected")
	}
	jid, err := types.ParseJID(chatJID)
	if err != nil {
		return err
	}
	if !typing {
		return cl.SendChatPresence(ctx, jid, types.ChatPresencePaused, "")
	}
	if err := cl.SendPresence(ctx, types.PresenceAvailable); err != nil {
		return err
	}
	return cl.SendChatPresence(ctx, jid, types.ChatPresenceComposing, "")
}

// keyFor is the full key of a stored message, from its raw_json. In a group the key needs
// the participant; building it from chat and id alone makes reactions and read receipts
// not show on the phone. Falls back to the minimal key when the raw is missing.
func (c *Conn) keyFor(chatJID, messageID string, fromMe bool) *waCommon.MessageKey {
	if raw, err := c.store.GetRawJSON(messageID); err == nil {
		if wm := c.decode(raw); wm != nil && wm.GetKey().GetID() == messageID {
			key := proto.Clone(wm.GetKey()).(*waCommon.MessageKey)
			if key.GetRemoteJID() == "" {
				key.RemoteJID = proto.String(chatJID)
			}
			return key
		}
	}
	return &waCommon.MessageKey{RemoteJID: proto.String(chatJID), ID: proto.String(messageID), FromMe: proto.Bool(fromMe)}
}

// MarkRead marks as read the last message someone else sent in a chat, and zeroes the
// local unread counter. Reactions and the like are skipped: the phone keeps the chat unread
// after a receipt for one of them.
func (c *Conn) MarkRead(ctx context.Context, chatJID string) error {
	cl, err := c.requireClient()
	if err != nil {
		return err
	}
	chat, err := parseChat(chatJID)
	if err != nil {
		return err
	}
	// The last message may be ours, and reading our own message marks nothing.
	msgs, err := c.store.ListMessages(chatJID, 50, nil)
	if err != nil {
		return err
	}
	for _, m := range msgs {
		if m.FromMe || c.isSilent(m) {
			continue
		}
		key := c.keyFor(chatJID, m.ID, false)
		var sender types.JID
		if p := key.GetParticipant(); p != "" {
			sender, _ = types.ParseJID(p)
		} else if m.SenderJID != nil {
			sender, _ = types.ParseJID(*m.SenderJID)
		}
		if err := cl.MarkRead(ctx, []types.MessageID{m.ID}, c.now(), chat, sender); err != nil {
			return err
		}
		c.MarkOffline(ctx)
		break
	}
	// The local counter accumulates (see Store.UpsertChat); marking read must zero it.
	return c.store.ClearUnread(chatJID)
}

// isSilent is waproto.IsSilent for a stored message.
func (c *Conn) isSilent(m domain.StoredMessage) bool {
	if m.Type != domain.TypeUnknown {
		return m.Type == domain.TypeReaction
	}
	raw, err := c.store.GetRawJSON(m.ID)
	if err != nil {
		return false
	}
	inner, _ := waproto.Unwrap(c.decode(raw).GetMessage())
	return waproto.IsSilent(inner)
}

// mirrorRead copies to the local unread counter a chat read at readAt on another device of
// the owner: messages that arrived after the read stay unread.
func (c *Conn) mirrorRead(ctx context.Context, cl waClient, chat types.JID, readAt time.Time) {
	jid := c.canonicalChat(ctx, cl, chat).String()
	c.log.Debug("chat read on another device", "chat", jid, "readAt", readAt)
	if err := c.store.ReadUpTo(jid, readAt.UnixMilli()); err != nil {
		c.log.Warn("failed to mirror the read state", "chat", jid, "error", err)
	}
}

// mirrorUnread copies a chat marked as unread on another device of the owner.
func (c *Conn) mirrorUnread(ctx context.Context, cl waClient, chat types.JID) {
	jid := c.canonicalChat(ctx, cl, chat).String()
	c.log.Debug("chat marked unread on another device", "chat", jid)
	if err := c.store.MarkUnread(jid); err != nil {
		c.log.Warn("failed to mirror the read state", "chat", jid, "error", err)
	}
}

// React sends an emoji reaction to a message.
func (c *Conn) React(ctx context.Context, chatJID, messageID, emoji string) error {
	cl, err := c.requireClient()
	if err != nil {
		return err
	}
	chat, err := parseChat(chatJID)
	if err != nil {
		return err
	}
	fromMe := false
	if m, err := c.store.GetMessage(messageID); err == nil && m != nil {
		fromMe = m.FromMe
	}
	msg := &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{
		Key:               c.keyFor(chatJID, messageID, fromMe),
		Text:              proto.String(emoji),
		SenderTimestampMS: proto.Int64(c.nowMs()),
	}}
	if _, err := cl.SendMessage(ctx, chat, msg); err != nil {
		return err
	}
	c.MarkOffline(ctx)
	return nil
}

// EditMessage edits the text of a message the user sent and records the edit. The gate
// checks authorship, type and the time window; this only sends the protocolMessage.
func (c *Conn) EditMessage(ctx context.Context, chatJID, messageID, text string) error {
	cl, err := c.requireClient()
	if err != nil {
		return err
	}
	chat, err := parseChat(chatJID)
	if err != nil {
		return err
	}
	msg := &waE2E.Message{EditedMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{
		ProtocolMessage: &waE2E.ProtocolMessage{
			Key:           c.keyFor(chatJID, messageID, true),
			Type:          waE2E.ProtocolMessage_MESSAGE_EDIT.Enum(),
			EditedMessage: &waE2E.Message{Conversation: proto.String(text)},
			TimestampMS:   proto.Int64(c.nowMs()),
		},
	}}}
	if _, err := cl.SendMessage(ctx, chat, msg); err != nil {
		return err
	}
	if _, err := c.applyChange(c.ownChange(waproto.ChangeEdit, chatJID, messageID, domain.Ptr(text))); err != nil {
		c.log.Error("failed to record own edit", "id", messageID, "error", err)
	}
	c.MarkOffline(ctx)
	return nil
}

// DeleteMessage deletes for everyone a message the user sent and records the delete.
func (c *Conn) DeleteMessage(ctx context.Context, chatJID, messageID string) error {
	cl, err := c.requireClient()
	if err != nil {
		return err
	}
	chat, err := parseChat(chatJID)
	if err != nil {
		return err
	}
	msg := &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
		Type: waE2E.ProtocolMessage_REVOKE.Enum(),
		Key:  c.keyFor(chatJID, messageID, true),
	}}
	if _, err := cl.SendMessage(ctx, chat, msg); err != nil {
		return err
	}
	if _, err := c.applyChange(c.ownChange(waproto.ChangeRevoke, chatJID, messageID, nil)); err != nil {
		c.log.Error("failed to record own delete", "id", messageID, "error", err)
	}
	c.MarkOffline(ctx)
	return nil
}

// ownChange is the MessageChange of an edit or delete made by the daemon itself.
func (c *Conn) ownChange(kind, chatJID, targetID string, text *string) domain.MessageChange {
	return domain.MessageChange{Kind: kind, ChatJID: chatJID, TargetID: targetID, FromMe: true, At: c.nowMs(), Text: text}
}

// rawMessage decodes the stored content of a message, still wrapped.
func (c *Conn) rawMessage(messageID string) (*waE2E.Message, error) {
	raw, err := c.store.GetRawJSON(messageID)
	if err != nil {
		return nil, err
	}
	wm := c.decode(raw)
	if wm == nil || wm.GetMessage() == nil {
		return nil, ErrRawUnavailable
	}
	return wm.GetMessage(), nil
}

// IsViewOnce reports whether a stored message was a view-once send.
func (c *Conn) IsViewOnce(messageID string) (bool, error) {
	msg, err := c.rawMessage(messageID)
	if err != nil {
		return false, err
	}
	return waproto.IsViewOnce(msg), nil
}

// Download fetches and decrypts the media of a stored message, unwrapping view-once
// first. It returns the bytes and the mime type the sender declared. whatsmeow's
// ErrMediaDownloadFailedWith404 and 410 (media expired on the CDN) pass through wrapped,
// after the phone was asked to upload the file again and could not.
// The download is bounded by mediaDownloadTimeout, whatever the caller's context.
func (c *Conn) Download(ctx context.Context, messageID string) ([]byte, string, error) {
	cl, err := c.requireClient()
	if err != nil {
		return nil, "", err
	}
	msg, err := c.rawMessage(messageID)
	if err != nil {
		return nil, "", err
	}
	inner, _ := waproto.Unwrap(msg)
	media, mime := downloadable(inner)
	if media == nil {
		return nil, "", ErrNoMedia
	}
	dctx, cancel := context.WithTimeout(ctx, mediaDownloadTimeout)
	defer cancel()
	data, err := cl.Download(dctx, media)
	if isExpired(err) {
		data, err = c.downloadAgain(dctx, cl, messageID, media, err)
	}
	if err != nil {
		return nil, mime, fmt.Errorf("download media: %w", err)
	}
	return data, mime, nil
}

// downloadable picks the media part of an unwrapped message.
func downloadable(m *waE2E.Message) (whatsmeow.DownloadableMessage, string) {
	switch {
	case m.GetImageMessage() != nil:
		return m.ImageMessage, m.ImageMessage.GetMimetype()
	case m.GetVideoMessage() != nil:
		return m.VideoMessage, m.VideoMessage.GetMimetype()
	case m.GetAudioMessage() != nil:
		return m.AudioMessage, m.AudioMessage.GetMimetype()
	case m.GetDocumentMessage() != nil:
		return m.DocumentMessage, m.DocumentMessage.GetMimetype()
	case m.GetStickerMessage() != nil:
		return m.StickerMessage, m.StickerMessage.GetMimetype()
	}
	return nil, ""
}

// timeoutCtx is a context bounded by d that also ends on Close.
func (c *Conn) timeoutCtx(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(c.bg, d)
}
