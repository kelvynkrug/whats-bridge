// Package waproto holds the WhatsApp message helpers that do not need a client: the
// filters that keep non-conversation traffic out of the database (status, broadcast,
// newsletter, device sync, album headers, media copies), the edit and revoke detection,
// and the classification of a message into the contract's type, text and caption.
//
// It is a leaf package: it imports whatsmeow types and protos, never other internal
// packages. Message types are returned as plain strings that match domain.MessageType.
package waproto

import (
	"strings"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Message types, with the same values as domain.MessageType.
const (
	TypeText     = "text"
	TypeImage    = "image"
	TypeVideo    = "video"
	TypeAudio    = "audio"
	TypeDocument = "document"
	TypeSticker  = "sticker"
	TypeLocation = "location"
	TypeContact  = "contact"
	TypePoll     = "poll"
	TypeReaction = "reaction"
	TypeUnknown  = "unknown"
)

// Change kinds returned by MessageChangeKind, with the same values as
// domain.MessageChange.Kind.
const (
	ChangeEdit   = "edit"
	ChangeRevoke = "revoke"
)

// DeviceSyncProtocolTypes are the protocolMessage types that the account's own devices
// exchange only to stay in sync: history, app state keys, security settings and phone
// responses. They are not conversation. They arrive as the user's own message in the
// chat with themselves and, when stored, became 'unknown' rows there. Edits, revokes and
// similar are left out: they come from other people and belong to the conversation.
var DeviceSyncProtocolTypes = map[waE2E.ProtocolMessage_Type]bool{
	waE2E.ProtocolMessage_EPHEMERAL_SYNC_RESPONSE:                      true,
	waE2E.ProtocolMessage_HISTORY_SYNC_NOTIFICATION:                    true,
	waE2E.ProtocolMessage_APP_STATE_SYNC_KEY_SHARE:                     true,
	waE2E.ProtocolMessage_APP_STATE_SYNC_KEY_REQUEST:                   true,
	waE2E.ProtocolMessage_MSG_FANOUT_BACKFILL_REQUEST:                  true,
	waE2E.ProtocolMessage_INITIAL_SECURITY_NOTIFICATION_SETTING_SYNC:   true,
	waE2E.ProtocolMessage_APP_STATE_FATAL_EXCEPTION_NOTIFICATION:       true,
	waE2E.ProtocolMessage_PEER_DATA_OPERATION_REQUEST_MESSAGE:          true,
	waE2E.ProtocolMessage_PEER_DATA_OPERATION_REQUEST_RESPONSE_MESSAGE: true,
	waE2E.ProtocolMessage_LID_MIGRATION_MAPPING_SYNC:                   true,
}

// MediaCopyAssociationTypes are the messageAssociation types where the child
// (associatedChildMessage) is just another copy of media that already arrived as its own
// message: the HD version of a photo or video (dual upload) and the video part of a
// motion photo. The original is the one stored and downloaded; stored, the copy became
// one more 'unknown' row (and one more unread). MEDIA_ALBUM is left out: each album
// photo arrives as a normal message.
var MediaCopyAssociationTypes = map[waE2E.MessageAssociation_AssociationType]bool{
	waE2E.MessageAssociation_HD_VIDEO_DUAL_UPLOAD:   true,
	waE2E.MessageAssociation_HD_IMAGE_DUAL_UPLOAD:   true,
	waE2E.MessageAssociation_MOTION_PHOTO:           true,
	waE2E.MessageAssociation_HEVC_VIDEO_DUAL_UPLOAD: true,
}

// IsDeviceSyncProtocolType reports whether a protocolMessage type is device sync traffic.
func IsDeviceSyncProtocolType(t waE2E.ProtocolMessage_Type) bool {
	return DeviceSyncProtocolTypes[t]
}

// IsMediaCopyAssociation reports whether an association type marks a media copy.
func IsMediaCopyAssociation(t waE2E.MessageAssociation_AssociationType) bool {
	return MediaCopyAssociationTypes[t]
}

// MessageChangeKind returns ChangeRevoke for delete-for-everyone, ChangeEdit for an edit
// and "" for any other protocolMessage type.
func MessageChangeKind(t waE2E.ProtocolMessage_Type) string {
	switch t {
	case waE2E.ProtocolMessage_REVOKE:
		return ChangeRevoke
	case waE2E.ProtocolMessage_MESSAGE_EDIT:
		return ChangeEdit
	}
	return ""
}

// IsBroadcastJID reports whether a JID is status, a broadcast list or a newsletter: none
// of them is a conversation, so they stay out of the history.
func IsBroadcastJID(jid string) bool {
	return jid == types.StatusBroadcastJID.String() ||
		strings.HasSuffix(jid, "@"+types.BroadcastServer) ||
		strings.HasSuffix(jid, "@"+types.NewsletterServer)
}

// IsStatus reports whether a message is a status (Baileys' statusKind): personal status
// on status@broadcast, a channel post, or a group status, which arrives with the group's
// own JID and is only told apart by the <status> stanza or the group status wrapper.
// raw is the message as received, before unwrapping.
func IsStatus(info *types.MessageInfo, raw *waE2E.Message) bool {
	if IsBroadcastJID(info.Chat.String()) || info.StanzaTag == "status" {
		return true
	}
	return raw.GetGroupStatusMessageV2().GetMessage() != nil || raw.GetGroupStatusMessage().GetMessage() != nil
}

// IsDeviceSyncMessage reports whether an unwrapped message is device sync traffic.
func IsDeviceSyncMessage(m *waE2E.Message) bool {
	p := m.GetProtocolMessage()
	return p != nil && p.Type != nil && IsDeviceSyncProtocolType(p.GetType())
}

// IsRedundantMessage reports whether a message has no content of its own: an album
// header (albumMessage, which only says how many photos follow; each photo arrives as a
// normal message) or a copy of media that already arrived (HD version, motion photo).
func IsRedundantMessage(m *waE2E.Message) bool {
	if m.GetAlbumMessage() != nil {
		return true
	}
	if m.GetAssociatedChildMessage() == nil {
		return false
	}
	assoc := m.GetMessageContextInfo().GetMessageAssociation()
	return assoc != nil && assoc.AssociationType != nil && IsMediaCopyAssociation(assoc.GetAssociationType())
}

// IsSilent reports whether an unwrapped message leaves the chat as read on the phone: a
// reaction, a vote, a pin, a comment, an encrypted edit, a notice. It is something about
// another message, not a new one, so no device ever sends a read receipt for it, and
// counted as unread it would stay unread here for good. A kind that is not listed counts:
// business templates and buttons are real messages even though their type is unknown.
func IsSilent(m *waE2E.Message) bool {
	return m != nil && (m.ReactionMessage != nil || m.EncReactionMessage != nil ||
		m.PollUpdateMessage != nil || m.PollAddOptionMessage != nil ||
		m.CommentMessage != nil || m.EncCommentMessage != nil ||
		m.EncEventResponseMessage != nil || m.SecretEncryptedMessage != nil ||
		m.PinInChatMessage != nil || m.KeepInChatMessage != nil ||
		m.MessageHistoryNotice != nil || m.MessageHistoryBundle != nil ||
		m.ProtocolMessage != nil)
}

// contextInfoOf finds the content of an unwrapped message that carries a contextInfo, and
// that field, or ok false when it has none.
func contextInfoOf(m *waE2E.Message) (content protoreflect.Message, field protoreflect.FieldDescriptor, ok bool) {
	if m == nil {
		return nil, nil, false
	}
	m.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if fd.Kind() != protoreflect.MessageKind || fd.IsList() || fd.IsMap() {
			return true
		}
		if ci := fd.Message().Fields().ByName("contextInfo"); ci != nil {
			content, field, ok = v.Message(), ci, true
			return false
		}
		return true
	})
	return content, field, ok
}

// Timer reads what an unwrapped message says about the disappearing messages timer of its
// chat: a change of the setting (seconds 0 is off), or a message sent under a timer. setAt
// is when the timer was set (epoch seconds), 0 when not told. ok is false when the message
// says nothing: a message without a timer does not mean that the timer is off.
func Timer(m *waE2E.Message) (seconds uint32, setAt int64, ok bool) {
	if p := m.GetProtocolMessage(); p != nil && p.Type != nil && p.GetType() == waE2E.ProtocolMessage_EPHEMERAL_SETTING {
		return p.GetEphemeralExpiration(), p.GetEphemeralSettingTimestamp(), true
	}
	content, field, found := contextInfoOf(m)
	if !found || !content.Has(field) {
		return 0, 0, false
	}
	ci, isCI := content.Get(field).Message().Interface().(*waE2E.ContextInfo)
	if !isCI || ci.GetExpiration() == 0 {
		return 0, 0, false
	}
	return ci.GetExpiration(), ci.GetEphemeralSettingTimestamp(), true
}

// SetTimer makes an outgoing message disappear after seconds, as WhatsApp clients do in a
// chat with a timer set at setAt (epoch seconds). Plain text becomes an extended text, the
// only text that carries a contextInfo.
func SetTimer(m *waE2E.Message, seconds uint32, setAt int64) {
	if m.Conversation != nil {
		m.ExtendedTextMessage = &waE2E.ExtendedTextMessage{Text: m.Conversation}
		m.Conversation = nil
	}
	inner, _ := Unwrap(m)
	content, field, ok := contextInfoOf(inner)
	if !ok {
		return
	}
	ci, ok := content.Mutable(field).Message().Interface().(*waE2E.ContextInfo)
	if !ok {
		return
	}
	ci.Expiration = &seconds
	if setAt > 0 {
		ci.EphemeralSettingTimestamp = &setAt
	}
}

// HasContent reports whether a message carries anything besides key distribution and
// context metadata. whatsmeow dispatches one event per encrypted node, and a group
// message often comes as a node with only the senderKeyDistributionMessage followed by
// the node with the content, both with the same id. Baileys merged them; here the empty
// one is skipped, otherwise it would be stored first and the real content dropped as a
// duplicate.
func HasContent(m *waE2E.Message) bool {
	if m == nil {
		return false
	}
	has := false
	m.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		switch fd.Name() {
		case "senderKeyDistributionMessage", "fastRatchetKeySenderKeyDistributionMessage", "messageContextInfo":
			return true
		}
		has = true
		return false
	})
	return has
}

// Unwrap returns the inner content of a message with the same unwrapping whatsmeow does
// for incoming events (device sent, ephemeral, view once, document with caption, edited
// and the other future-proof wrappers), and whether it was a view-once wrapper.
func Unwrap(m *waE2E.Message) (*waE2E.Message, bool) {
	if m == nil {
		return nil, false
	}
	evt := (&events.Message{RawMessage: m}).UnwrapRaw()
	return evt.Message, evt.IsViewOnce
}

// IsViewOnce reports whether a message (still wrapped) is a view-once send.
func IsViewOnce(m *waE2E.Message) bool {
	_, viewOnce := Unwrap(m)
	return viewOnce
}

// UnwrapDeviceSent removes only the deviceSentMessage wrapper, the one that wraps the
// user's own messages sent from another device. The context info of the wrapper is kept
// when the inner message has none. Other wrappers (view once, ephemeral) are kept, so the
// stored raw message still shows them.
func UnwrapDeviceSent(m *waE2E.Message) *waE2E.Message {
	inner := m.GetDeviceSentMessage().GetMessage()
	if inner == nil {
		return m
	}
	if inner.MessageContextInfo == nil && m.MessageContextInfo != nil {
		inner.MessageContextInfo = m.MessageContextInfo
	}
	return inner
}

// MessageType classifies an unwrapped message into the contract's message type.
func MessageType(m *waE2E.Message) string {
	switch {
	case m == nil:
		return TypeUnknown
	case m.GetConversation() != "" || m.ExtendedTextMessage != nil:
		return TypeText
	case m.ImageMessage != nil:
		return TypeImage
	case m.VideoMessage != nil:
		return TypeVideo
	case m.AudioMessage != nil:
		return TypeAudio
	case m.StickerMessage != nil:
		return TypeSticker
	case m.DocumentMessage != nil:
		return TypeDocument
	case m.LocationMessage != nil:
		return TypeLocation
	case m.ContactMessage != nil || m.ContactsArrayMessage != nil:
		return TypeContact
	case m.PollCreationMessage != nil || m.PollCreationMessageV3 != nil:
		return TypePoll
	case m.ReactionMessage != nil:
		return TypeReaction
	}
	return TypeUnknown
}

// HasMedia reports whether a message type has downloadable media.
func HasMedia(messageType string) bool {
	switch messageType {
	case TypeImage, TypeVideo, TypeAudio, TypeDocument, TypeSticker:
		return true
	}
	return false
}

// ExtractText returns the resolved text of an unwrapped message, caption included, or
// nil. The bracketed labels are stored data shown to the user and stay in Portuguese, as
// in the original implementation.
func ExtractText(m *waE2E.Message) *string {
	if m == nil {
		return nil
	}
	str := func(s string) *string { return &s }
	switch {
	case m.GetConversation() != "":
		return str(m.GetConversation())
	case m.GetExtendedTextMessage().GetText() != "":
		return str(m.GetExtendedTextMessage().GetText())
	case m.GetImageMessage().GetCaption() != "":
		return str("[Imagem] " + m.GetImageMessage().GetCaption())
	case m.GetVideoMessage().GetCaption() != "":
		return str("[Vídeo] " + m.GetVideoMessage().GetCaption())
	case m.GetDocumentMessage().GetCaption() != "":
		return str("[Documento] " + m.GetDocumentMessage().GetCaption())
	case m.ImageMessage != nil:
		return str("[Imagem enviada]")
	case m.VideoMessage != nil:
		return str("[Vídeo enviado]")
	case m.AudioMessage != nil:
		return str("[Áudio enviado]")
	case m.StickerMessage != nil:
		return str("[Sticker]")
	case m.DocumentMessage != nil:
		name := "arquivo"
		if m.DocumentMessage.FileName != nil {
			name = m.DocumentMessage.GetFileName()
		}
		return str("[Documento: " + name + "]")
	case m.LocationMessage != nil:
		return str("[Localização enviada]")
	case m.ContactMessage != nil || m.ContactsArrayMessage != nil:
		return str("[Contato enviado]")
	case m.PollCreationMessage != nil || m.PollCreationMessageV3 != nil:
		return str("[Enquete enviada]")
	case m.ReactionMessage != nil:
		if m.ReactionMessage.Text != nil {
			return str(m.ReactionMessage.GetText())
		}
		return str("[Reação]")
	}
	return nil
}

// ExtractCaption returns only the caption (no label) of an image, video or document of an
// unwrapped message, or nil.
func ExtractCaption(m *waE2E.Message) *string {
	switch {
	case m == nil:
		return nil
	case m.GetImageMessage() != nil && m.ImageMessage.Caption != nil:
		return m.ImageMessage.Caption
	case m.GetVideoMessage() != nil && m.VideoMessage.Caption != nil:
		return m.VideoMessage.Caption
	case m.GetDocumentMessage() != nil && m.DocumentMessage.Caption != nil:
		return m.DocumentMessage.Caption
	}
	return nil
}

// QuotedText returns the text of the message a reply quotes, or nil.
func QuotedText(m *waE2E.Message) *string {
	quoted := m.GetExtendedTextMessage().GetContextInfo().GetQuotedMessage()
	if quoted == nil {
		return nil
	}
	inner, _ := Unwrap(quoted)
	return ExtractText(inner)
}
