package send

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/apperr"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/store"
)

// The reaction of the autoreply mode (ADR 0018): an emoji on the person's latest message,
// for one that asks for no answer ("thanks", "got it"). It follows the rules of a reply, and
// the emoji comes from a closed list.

// ReactionEmojis are the only emojis the mode reacts with.
var ReactionEmojis = []string{"👍", "🙏", "❤️", "😄", "🎉", "👏", "👋"}

// reactionLookback is how many of the latest messages may share the time of the last one.
const reactionLookback = 10

// reactionEmoji finds emoji in the list, with or without the variation selector that some
// keyboards and models leave out.
func reactionEmoji(emoji string) (string, bool) {
	bare := func(s string) string { return strings.ReplaceAll(strings.TrimSpace(s), "\ufe0f", "") }
	i := slices.IndexFunc(ReactionEmojis, func(e string) bool { return bare(e) == bare(emoji) })
	if i < 0 {
		return "", false
	}
	return ReactionEmojis[i], true
}

// React reacts to the latest message of chatJID if every rule allows it.
func (a *AutoReply) React(ctx context.Context, in domain.ReactionInput) (domain.ReactionResult, error) {
	traceID := traceOf(ctx)
	now := a.g.nowMs()
	out := domain.ReactionResult{}

	asked, err := a.admitMode(traceID, kindReaction, in.ChatJID, now)
	if err != nil {
		return out, err
	}
	emoji, ok := reactionEmoji(in.Emoji)
	if !ok {
		return out, a.refuseKind(traceID, kindReaction, asked, now, autoRefusal(http.StatusBadRequest, "AUTOREPLY_REACTION_EMOJI",
			"the mode does not react with this emoji").WithDetail(map[string]any{"emojis": ReactionEmojis}))
	}
	jid, err := a.admitChat(ctx, traceID, kindReaction, asked, now)
	if err != nil {
		return out, err
	}
	messageTS, refusal, err := a.checkReaction(jid, in.MessageID, now)
	if err != nil {
		return out, err
	}
	if refusal == nil {
		reserved, err := a.g.store.ReserveAutoReaction(in.MessageID, jid, messageTS, now)
		if err != nil {
			return out, err
		}
		if !reserved {
			refusal = autoRefusal(http.StatusConflict, "AUTOREPLY_ALREADY_ANSWERED", "the mode already reacted to this message")
		}
	}
	if refusal != nil {
		return out, a.refuseKind(traceID, kindReaction, jid, now, refusal)
	}

	// The caller hanging up must not stop a reaction already on its way. After a timeout it may
	// have gone, so the message stays reserved.
	opCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), opTimeout)
	defer cancel()
	if err := a.g.conn.React(opCtx, jid, in.MessageID, emoji); err != nil {
		if opCtx.Err() != nil {
			return out, err
		}
		if undo := a.g.store.ReleaseAutoReaction(in.MessageID); undo != nil {
			a.g.log.Error("autoreply: failed to undo a reaction that did not go", "error", undo)
		}
		return out, err
	}
	a.g.record(domain.AuditEvent{
		TS: now, TraceID: traceID, Agent: AutoReplyAgent, Action: domain.AuditAutoReplyReacted,
		ChatJID: domain.Ptr(jid), Outcome: domain.CallOK, Detail: map[string]any{"messageId": in.MessageID, "emoji": emoji},
	})
	return domain.ReactionResult{ChatJID: jid, MessageID: in.MessageID, Emoji: emoji}, nil
}

// checkReaction is the inbound rule for a reaction: the message is the latest of the chat,
// from the other person, recent and not answered yet, outside quiet hours. A reaction the
// person left after it does not count as a message. It returns when the message was sent.
func (a *AutoReply) checkReaction(jid, messageID string, now int64) (int64, *apperr.Error, error) {
	latest, err := a.g.store.LatestChatMessages(jid, reactionLookback)
	if err != nil {
		return 0, nil, err
	}
	// WhatsApp dates messages by the second, so several may share the latest time.
	target := slices.IndexFunc(latest, func(m store.AutoReplyChatMessage) bool {
		return m.ID == messageID && m.TS == latest[0].TS && !m.FromMe && m.DeletedAt == nil
	})
	switch {
	case len(latest) == 0 || latest[0].FromMe:
		return 0, autoRefusal(http.StatusConflict, "AUTOREPLY_NOT_INBOUND",
			"the latest message of this chat is not from the other person"), nil
	case target < 0:
		return 0, autoRefusal(http.StatusConflict, "AUTOREPLY_REACTION_NOT_LATEST",
			"messageId is not the latest message of this chat, or it was deleted"), nil
	}
	if age, window := now-latest[0].TS, a.cfg.InboundWindow.Milliseconds(); age > window {
		return 0, autoRefusal(http.StatusConflict, "AUTOREPLY_INBOUND_STALE",
			"the latest message of this chat is too old to react to automatically").
			WithDetail(map[string]any{"ageMs": age, "windowMs": window}), nil
	}
	answered, err := a.alreadyAnswered(jid, latest[0].TS)
	if err != nil {
		return 0, nil, err
	}
	if answered {
		return 0, autoRefusal(http.StatusConflict, "AUTOREPLY_ALREADY_ANSWERED",
			"the mode already answered the latest message of this chat, or a reply to it is still on its way"), nil
	}
	recent, err := a.g.store.ListMessages(jid, reactionLookback, nil)
	if err != nil {
		return 0, nil, err
	}
	if slices.ContainsFunc(recent, func(m domain.StoredMessage) bool {
		return m.FromMe && m.Type == domain.TypeReaction && m.TS >= latest[0].TS
	}) {
		return 0, autoRefusal(http.StatusConflict, "AUTOREPLY_ALREADY_ANSWERED",
			"the account already reacted here, and another reaction could replace that one"), nil
	}
	if a.g.cfg.QuietHours.Contains(time.UnixMilli(now)) {
		return 0, autoRefusal(http.StatusConflict, "AUTOREPLY_QUIET_HOURS",
			fmt.Sprintf("quiet hours (%s): the autoreply mode does not react now", a.g.cfg.QuietHours.Raw)), nil
	}
	return latest[0].TS, nil, nil
}
