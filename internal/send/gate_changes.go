package send

import (
	"context"
	"fmt"
	"strings"

	"github.com/kelvynkrug/whats-bridge/internal/apperr"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/store"
)

// DraftEdit creates a draft that edits a text message the user sent (up to 15 minutes
// after sending).
func (g *Gate) DraftEdit(ctx context.Context, messageID, text, agent string) (domain.SendDraft, error) {
	if strings.TrimSpace(text) == "" {
		return domain.SendDraft{}, apperr.BadRequest("VALIDATION", `"text" is required`)
	}
	return g.draftChange(ctx, domain.ActionEdit, messageID, &text, agent)
}

// DraftDelete creates a draft that deletes for everyone a message the user sent (up to 2
// days after sending).
func (g *Gate) DraftDelete(ctx context.Context, messageID, agent string) (domain.SendDraft, error) {
	return g.draftChange(ctx, domain.ActionDelete, messageID, nil, agent)
}

// draftChange builds an edit or delete draft. It goes through the same guards as a send
// (single-use opaque token, blocklist, one active draft per chat), and the preview shows
// the message as it is today (targetPreview) for the human to check the target. Volume
// limits do not apply.
func (g *Gate) draftChange(ctx context.Context, action domain.DraftAction, messageID string, text *string, agent string) (domain.SendDraft, error) {
	traceID := traceOf(ctx)
	now := g.nowMs()

	target, err := g.assertChangeable(action, messageID, now)
	if err != nil {
		return domain.SendDraft{}, err
	}
	if action == domain.ActionEdit && target.Text != nil && *target.Text == *text {
		return domain.SendDraft{}, apperr.BadRequest("VALIDATION", "the new text is the same as the current one")
	}
	jid := target.ChatJID

	block, err := g.IsBlocked(ctx, jid)
	if err != nil {
		return domain.SendDraft{}, err
	}
	if block.Blocked {
		g.auditBlocked(traceID, agent, jid, now, map[string]any{"reason": block.Reason, "stage": "draft"})
		return domain.SendDraft{}, blockedError(block.Reason)
	}

	warnings := []domain.SendWarning{}
	if strings.HasSuffix(jid, "@g.us") {
		warnings = append(warnings, domain.WarnGroupChat)
	}
	if text != nil && jsLen(*text) > largeTextThreshold {
		warnings = append(warnings, domain.WarnLargeText)
	}

	// An edit replaces the whole text of a single message: it is not split in bubbles.
	bubbles := []string{}
	if text != nil {
		bubbles = []string{*text}
	}
	token, err := randomToken(tokenBytes)
	if err != nil {
		return domain.SendDraft{}, err
	}
	expiresAt := now + g.cfg.DraftTTL.Milliseconds()
	payload := draftPayload{
		Action:          action,
		TargetMessageID: domain.Ptr(messageID),
		ChatJID:         jid,
		Text:            text,
		Bubbles:         bubbles,
		Mentions:        []ResolvedMention{},
		Warnings:        warnings,
	}
	if err := g.insertDraft(token, jid, payload, agent, traceID, now, expiresAt, func() error {
		return g.assertNoPendingDraft(jid, now)
	}); err != nil {
		return domain.SendDraft{}, err
	}

	g.record(domain.AuditEvent{
		TS: now, TraceID: traceID, Agent: agent, Action: domain.AuditDraftCreated,
		ChatJID: domain.Ptr(jid), Outcome: domain.CallOK,
		Detail: map[string]any{"draftId": DraftIDFor(token), "action": action, "messageId": messageID, "warnings": warnings},
	})

	name, err := g.store.GetChatName(jid)
	if err != nil {
		return domain.SendDraft{}, err
	}
	masked, err := g.maskedNumber(jid)
	if err != nil {
		return domain.SendDraft{}, err
	}
	last, err := g.store.LastContactAt(jid)
	if err != nil {
		return domain.SendDraft{}, err
	}
	return domain.SendDraft{
		ConfirmToken:    token,
		Action:          action,
		TargetPreview:   &domain.DraftTarget{MessageID: messageID, TS: target.TS, Text: target.Text},
		ChatJID:         jid,
		ResolvedName:    name,
		MaskedNumber:    masked,
		LastContactAt:   last,
		Bubbles:         bubbles,
		MentionsPreview: []domain.MentionPreview{},
		Warnings:        warnings,
		ExpiresAt:       expiresAt,
	}, nil
}

// assertChangeable checks that the message can be edited or deleted now: it exists, the
// user sent it, it was not deleted, it is text (for an edit) and it is within WhatsApp's
// window. It runs at draft time and again at confirm time, because the window may close
// while the human reads the preview.
func (g *Gate) assertChangeable(action domain.DraftAction, messageID string, now int64) (*domain.StoredMessage, error) {
	target, err := g.store.GetMessage(messageID)
	if err != nil {
		return nil, err
	}
	if target == nil {
		return nil, apperr.NotFound("NOT_FOUND", fmt.Sprintf("message %q not found", messageID))
	}
	if !target.FromMe {
		return nil, apperr.Forbidden("NOT_OWN_MESSAGE", "only messages you sent can be edited or deleted")
	}
	if target.DeletedAt != nil {
		return nil, apperr.Conflict("MESSAGE_DELETED", "this message was already deleted")
	}
	if action == domain.ActionEdit {
		if target.Type != domain.TypeText {
			return nil, apperr.Conflict("EDIT_NOT_SUPPORTED", "only text messages can be edited")
		}
		if now-target.TS > editWindowMs {
			return nil, apperr.Conflict("EDIT_WINDOW_EXPIRED", "WhatsApp only allows editing up to 15 minutes after sending")
		}
	} else if now-target.TS > deleteWindowMs {
		return nil, apperr.Conflict("DELETE_WINDOW_EXPIRED", "we only delete for everyone up to 2 days after sending")
	}
	return target, nil
}

// ConfirmChange confirms an edit or delete draft and runs it right away, without human
// delay (it is not a new message). Same guarantees as Confirm: single-use token, consumed
// only after every check, blocklist checked again. Volume limits do not apply: the change
// fixes or undoes something already sent and starts no conversation, and blocking a fix
// on a limit would be worse than letting it through.
func (g *Gate) ConfirmChange(ctx context.Context, token string, action domain.DraftAction, agent string) (domain.MessageChangeDone, error) {
	if action != domain.ActionEdit && action != domain.ActionDelete {
		return domain.MessageChangeDone{}, apperr.BadRequest("VALIDATION", `action must be "edit" or "delete"`)
	}
	traceID := traceOf(ctx)

	payload, err := g.consumeChange(ctx, token, action, agent, traceID)
	if err != nil {
		return domain.MessageChangeDone{}, err
	}
	defer g.wg.Done()
	jid, messageID := payload.ChatJID, *payload.TargetMessageID

	// The token is already consumed: the change must not die with the request.
	opCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), opTimeout)
	defer cancel()
	auditAction := domain.AuditMessageEdited
	if action == domain.ActionEdit {
		err = g.conn.EditMessage(opCtx, jid, messageID, *payload.Text)
	} else {
		auditAction = domain.AuditMessageDeleted
		err = g.conn.DeleteMessage(opCtx, jid, messageID)
	}
	if err != nil {
		g.log.ErrorContext(ctx, "failed to apply message change", "action", string(action), "messageId", messageID, "error", err)
		g.record(domain.AuditEvent{
			TS: g.nowMs(), TraceID: traceID, Agent: agent, Action: auditAction,
			ChatJID: domain.Ptr(jid), Outcome: domain.CallError,
			Detail: map[string]any{"messageId": messageID, "error": err.Error()},
		})
		return domain.MessageChangeDone{}, err
	}
	g.record(domain.AuditEvent{
		TS: g.nowMs(), TraceID: traceID, Agent: agent, Action: auditAction,
		ChatJID: domain.Ptr(jid), Outcome: domain.CallOK, Detail: map[string]any{"messageId": messageID},
	})
	return domain.MessageChangeDone{Action: action, MessageID: messageID, ChatJID: jid}, nil
}

// consumeChange validates an edit or delete draft and consumes its token, under the gate
// mutex.
func (g *Gate) consumeChange(ctx context.Context, token string, action domain.DraftAction, agent, traceID string) (draftPayload, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return draftPayload{}, apperr.Unavailable("SHUTTING_DOWN", "the daemon is shutting down; try again after it restarts")
	}
	now := g.nowMs()

	payload, err := g.pendingPayload(token, agent, traceID, now)
	if err != nil {
		return draftPayload{}, err
	}
	if err := assertDraftAction(payload, action); err != nil {
		return draftPayload{}, err
	}
	if payload.TargetMessageID == nil || *payload.TargetMessageID == "" ||
		(action == domain.ActionEdit && (payload.Text == nil || *payload.Text == "")) {
		return draftPayload{}, apperr.NotFound("DRAFT_NOT_FOUND", "incomplete draft; create it again")
	}
	if err := g.assertNotBlocked(ctx, payload.ChatJID, agent, traceID, now); err != nil {
		return draftPayload{}, err
	}
	if _, err := g.assertChangeable(action, *payload.TargetMessageID, now); err != nil {
		return draftPayload{}, err
	}
	row, err := g.store.ConsumeDraft(token, now)
	if err != nil {
		return draftPayload{}, err
	}
	if row == nil {
		return draftPayload{}, apperr.NotFound("DRAFT_NOT_FOUND", "confirmation token already used by another call")
	}
	// Counted under the mutex, like a send: Shutdown waits for the change to be applied.
	g.wg.Add(1)
	return payload, nil
}

// Discard discards a draft not yet confirmed, freeing the chat for a new one. Without it,
// revising the text before sending would mean waiting for the TTL: the gate refuses a
// second draft for the same chat (DRAFT_ALREADY_PENDING), the right guard against mass
// sending, but a deadlock in a normal review.
func (g *Gate) Discard(ctx context.Context, token, agent string) (bool, error) {
	if g.discardProfile(token) {
		g.record(domain.AuditEvent{
			TS: g.nowMs(), TraceID: traceOf(ctx), Agent: agent, Action: domain.AuditSendCancelled,
			Outcome: domain.CallOK, Detail: map[string]any{"stage": "draft", "action": "profile", "discarded": true},
		})
		return true, nil
	}
	d, err := g.store.GetDraft(token)
	if err != nil {
		return false, err
	}
	if d == nil {
		return false, apperr.NotFound("DRAFT_NOT_FOUND", "confirmation token not found")
	}
	discarded, err := g.store.CancelDraft(token)
	if err != nil {
		return false, err
	}
	g.record(domain.AuditEvent{
		TS: g.nowMs(), TraceID: traceOf(ctx), Agent: agent, Action: domain.AuditSendCancelled,
		ChatJID: domain.Ptr(d.ChatJID), Outcome: domain.CallOK,
		Detail: map[string]any{"stage": "draft", "discarded": discarded},
	})
	return discarded, nil
}

// DiscardByID discards a draft by its dashboard id (DraftIDFor), without exposing the
// confirm token.
func (g *Gate) DiscardByID(ctx context.Context, id, agent string) (bool, error) {
	d, err := g.pendingDraftByID(id)
	if err != nil {
		return false, err
	}
	return g.Discard(ctx, d.ConfirmToken, agent)
}

// pendingDraftByID finds a pending draft by its dashboard id (DraftIDFor).
func (g *Gate) pendingDraftByID(id string) (store.DraftRecord, error) {
	drafts, err := g.store.ListPendingDrafts(g.nowMs())
	if err != nil {
		return store.DraftRecord{}, err
	}
	for _, d := range drafts {
		if DraftIDFor(d.ConfirmToken) == id {
			return d, nil
		}
	}
	return store.DraftRecord{}, apperr.NotFound("DRAFT_NOT_FOUND", "draft not found or already expired")
}

// ConfirmByID confirms a send draft by its dashboard id (DraftIDFor), whoever created it.
// It is the human approving in the dashboard: the checks are the ones of Confirm, and
// agent (the dashboard) is recorded as who confirmed. Edit and delete drafts are refused
// with WRONG_DRAFT_ACTION, like on Confirm. The audit event also says which draft it was
// and who wrote it, so "agent X drafted, the dashboard approved" can be traced.
func (g *Gate) ConfirmByID(ctx context.Context, id string, urgent bool, acknowledge []string, agent string) (string, int64, error) {
	d, err := g.pendingDraftByID(id)
	if err != nil {
		return "", 0, err
	}
	approval := map[string]any{"draftId": id}
	if d.Agent != nil {
		approval["draftedBy"] = *d.Agent
	}
	return g.confirm(ctx, d.ConfirmToken, urgent, acknowledge, agent, approval, false)
}
