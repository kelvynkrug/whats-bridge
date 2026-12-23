package send

import (
	"context"
	"slices"

	"github.com/kelvynkrug/whats-bridge/internal/apperr"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/store"
)

// ForgetChat deletes the stored conversation with a person under every address known for
// them, with its media files, drafts and names (store.ForgetChat says what stays). The chat on
// WhatsApp is not touched. A chat that is not stored answers zeros, so a caller can repeat the
// call until it works.
//
// The session goes first: without it the LID of a phone is unknown, and the call would report
// success on a conversation it did not find.
func (g *Gate) ForgetChat(ctx context.Context, chatJID, agent string) (domain.ForgottenChat, error) {
	jid, err := normalizeTargetJID(chatJID)
	if err != nil {
		return domain.ForgottenChat{}, err
	}
	if !isDirectChat(jid) {
		return domain.ForgottenChat{}, apperr.BadRequest("VALIDATION",
			"only the chat with a person can be forgotten (@s.whatsapp.net or @lid)")
	}
	// Held to the end, so that no draft is created or confirmed for the chat meanwhile.
	g.mu.Lock()
	defer g.mu.Unlock()
	addresses, err := g.addressesOf(ctx, jid)
	if err != nil {
		return domain.ForgottenChat{}, err
	}
	if slices.Contains(addresses, g.cfg.AutoReply.OwnerJID) {
		return domain.ForgottenChat{}, apperr.BadRequest("VALIDATION",
			"the owner's chat cannot be forgotten: the consultations about other people are there")
	}
	if g.isSendingAbout(addresses) {
		return domain.ForgottenChat{}, apperr.Conflict("SEND_IN_PROGRESS",
			"a message to this person, or a question to the owner about them, is on its way; try again when it is done")
	}
	if err := g.conn.ForgetContact(ctx, addresses...); err != nil {
		return domain.ForgottenChat{}, err
	}
	messages, files, err := g.store.ForgetChat(addresses)
	if err != nil {
		return domain.ForgottenChat{}, err
	}
	if err := store.RemoveChatFiles(files, addresses, g.cfg.MediaDir); err != nil {
		return domain.ForgottenChat{}, err
	}
	out := domain.ForgottenChat{ChatJIDs: addresses, Messages: messages, MediaFiles: len(files)}
	g.record(domain.AuditEvent{
		TS: g.nowMs(), TraceID: traceOf(ctx), Agent: agent, Action: domain.AuditChatForgotten,
		ChatJID: domain.Ptr(jid), Outcome: domain.CallOK,
		Detail: map[string]any{"messages": out.Messages, "mediaFiles": out.MediaFiles},
	})
	// Last, because repeating the call is enough when it fails.
	if err := g.store.EmptyLog(); err != nil {
		return domain.ForgottenChat{}, err
	}
	return out, nil
}

// isSendingAbout says whether what is on its way would store words of the person: a message to
// them, or a question to the owner about them.
func (g *Gate) isSendingAbout(person []string) bool {
	g.runMu.Lock()
	defer g.runMu.Unlock()
	for _, r := range g.running {
		if slices.Contains(person, r.chat) || slices.Contains(person, r.consultFor) {
			return true
		}
	}
	return false
}
