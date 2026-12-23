package send

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/apperr"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/store"
)

// The follow-up of the autoreply mode (ADR 0014): a message that picks up again a
// conversation the person left without an answer, such as a lead that went quiet or a date
// the person asked to be called back on. It is the only send of the mode that does not
// answer a message that just arrived, so it has rules and limits of its own on top of every
// rule of the mode.

// Limit scopes of the follow-up, in detail.scope of RATE_LIMITED.
const (
	ScopeFollowUpDay  = "followup_day"
	ScopeFollowUpChat = "followup_chat"
)

// FollowUp sends text to chatJID as a follow-up if every rule allows it, and returns the
// send id and the estimated delay like POST /send/confirm.
func (a *AutoReply) FollowUp(ctx context.Context, in domain.FollowUpInput) (string, int64, error) {
	traceID := traceOf(ctx)
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.g.nowMs()

	jid, err := a.admit(ctx, traceID, kindFollowUp, in.ChatJID, in.Text, now)
	if err != nil {
		return "", 0, err
	}
	refusal, err := a.checkFollowUp(ctx, jid, now)
	if err == nil && refusal == nil {
		refusal, err = a.exceededLimit(jid, now)
	}
	if err == nil && refusal == nil {
		refusal, err = a.exceededFollowUpLimit(jid, now)
	}
	if err != nil {
		return "", 0, err
	}
	if refusal != nil {
		return "", 0, a.refuseKind(traceID, kindFollowUp, jid, now, refusal)
	}
	return a.deliver(ctx, traceID, kindFollowUp, jid, in.Text, nil, &store.AutoReplyGrant{FollowUp: true}, now, map[string]any{})
}

// checkFollowUp is the rule of the follow-up: a person's chat other than the owner's, where
// the person wrote in the last WA_AUTOREPLY_FOLLOWUP_INBOUND_DAYS, the account already
// answered and the person did not write after that answer (or the mode reacted to what they
// wrote), with fewer than
// WA_AUTOREPLY_FOLLOWUP_MAX_UNANSWERED follow-ups delivered since the person last wrote,
// nothing of the mode on its way, and outside quiet hours.
func (a *AutoReply) checkFollowUp(ctx context.Context, jid string, now int64) (*apperr.Error, error) {
	if a.isOwner(a.ownerAddresses(ctx), jid) {
		return autoRefusal(http.StatusConflict, "AUTOREPLY_FOLLOWUP_OWNER_CHAT",
			"a follow-up never goes to the owner's chat"), nil
	}
	inbound, err := a.g.store.LastInboundMessageAt(jid)
	if err != nil {
		return nil, err
	}
	if inbound == nil {
		return autoRefusal(http.StatusConflict, "AUTOREPLY_FOLLOWUP_NEVER_INBOUND",
			"the person never wrote in this chat; a follow-up never starts a conversation"), nil
	}
	if age, window := now-*inbound, a.cfg.FollowUp.InboundWindow.Milliseconds(); age > window {
		return autoRefusal(http.StatusConflict, "AUTOREPLY_FOLLOWUP_INBOUND_STALE",
			"the person's latest message is too old for a follow-up").
			WithDetail(map[string]any{"ageMs": age, "windowMs": window}), nil
	}
	outbound, err := a.g.store.LastOutboundMessageAt(jid)
	if err != nil {
		return nil, err
	}
	if outbound == nil {
		return autoRefusal(http.StatusConflict, "AUTOREPLY_FOLLOWUP_NOT_ANSWERED",
			"the account never answered this chat; a follow-up only picks up a conversation already answered"), nil
	}
	waiting, err := a.personWroteLast(jid)
	if err != nil {
		return nil, err
	}
	if waiting {
		return autoRefusal(http.StatusConflict, "AUTOREPLY_FOLLOWUP_UNANSWERED_INBOUND",
			"the person wrote after the account's last message: answer it with POST /auto/reply"), nil
	}
	if limit := a.cfg.FollowUp.MaxUnanswered; limit > 0 {
		n, _, err := a.g.store.CountFollowUpsSince(jid, *inbound+1)
		if err != nil {
			return nil, err
		}
		if n >= limit {
			return autoRefusal(http.StatusConflict, "AUTOREPLY_FOLLOWUP_UNANSWERED_LIMIT",
				fmt.Sprintf("this chat already got %d follow-ups since the person last wrote; wait for an answer", n)).
				WithDetail(map[string]any{"sent": n, "max": limit}), nil
		}
	}
	pending, err := a.g.store.PendingAutoReplySendsToChat(jid)
	if err != nil {
		return nil, err
	}
	if pending > 0 {
		return autoRefusal(http.StatusConflict, "AUTOREPLY_FOLLOWUP_IN_FLIGHT",
			"a send of the mode to this chat is still queued or sending"), nil
	}
	if a.g.cfg.QuietHours.Contains(time.UnixMilli(now)) {
		return a.followUpQuietHours(now), nil
	}
	return nil, nil
}

// personWroteLast reports whether the person's latest message in jid came after the
// account's latest one and got no reaction of the mode, which settles it (ADR 0018).
func (a *AutoReply) personWroteLast(jid string) (bool, error) {
	inbound, err := a.g.store.LastInboundMessageAt(jid)
	if err != nil || inbound == nil {
		return false, err
	}
	outbound, err := a.g.store.LastOutboundMessageAt(jid)
	if err != nil || (outbound != nil && *inbound <= *outbound) {
		return false, err
	}
	reacted, err := a.g.store.LastAutoReactedMessageAt(jid)
	return reacted == nil || *reacted < *inbound, err
}

// followUpQuietHours refuses a follow-up in quiet hours, with how long until they end, so
// the executor can try again then.
func (a *AutoReply) followUpQuietHours(now int64) *apperr.Error {
	ends := a.g.cfg.QuietHours.Ends(time.UnixMilli(now)).UnixMilli()
	return autoRefusal(http.StatusConflict, "AUTOREPLY_FOLLOWUP_QUIET_HOURS",
		fmt.Sprintf("quiet hours (%s): try the follow-up again after they end", a.g.cfg.QuietHours.Raw)).
		WithDetail(map[string]any{"retryAfterMs": max(0, ends-now), "endsAt": ends})
}

// exceededFollowUpLimit checks the follow-up's own limits: one per chat in
// WA_AUTOREPLY_FOLLOWUP_CHAT_INTERVAL_HOURS and WA_AUTOREPLY_FOLLOWUP_PER_DAY in all. They
// count on top of the mode's limits, which a follow-up also uses.
func (a *AutoReply) exceededFollowUpLimit(jid string, now int64) (*apperr.Error, error) {
	gap := a.cfg.FollowUp.ChatInterval.Milliseconds()
	n, oldest, err := a.g.store.CountFollowUpsSince(jid, now-gap)
	if err != nil {
		return nil, err
	}
	if n > 0 {
		var retry *int64
		if oldest != nil {
			retry = domain.Ptr(max(0, *oldest+gap-now))
		}
		return rateLimited(ScopeFollowUpChat, fmt.Sprintf("this chat already had a follow-up in the last %d hours",
			int64(a.cfg.FollowUp.ChatInterval.Hours())), retry), nil
	}
	n, oldest, err = a.g.store.CountFollowUpsSince("", now-oneDayMs)
	if err != nil || n < a.cfg.FollowUp.PerDay {
		return nil, err
	}
	var retry *int64
	if oldest != nil {
		retry = domain.Ptr(max(0, *oldest+oneDayMs-now))
	}
	return rateLimited(ScopeFollowUpDay, fmt.Sprintf("limit of %d follow-ups per day reached", a.cfg.FollowUp.PerDay), retry), nil
}

// followUpStatus is the follow-up part of GET /auto.
func (a *AutoReply) followUpStatus(now int64, events []domain.AuditEvent, active bool) (domain.FollowUpStatus, error) {
	f := a.cfg.FollowUp
	out := domain.FollowUpStatus{
		Enabled:         f.Enabled,
		Active:          active && f.Enabled,
		PerDay:          f.PerDay,
		ChatIntervalMs:  f.ChatInterval.Milliseconds(),
		InboundWindowMs: f.InboundWindow.Milliseconds(),
		MaxUnanswered:   f.MaxUnanswered,
	}
	var err error
	if out.SentLastHour, _, err = a.g.store.CountFollowUpsSince("", now-oneHourMs); err != nil {
		return out, err
	}
	if out.SentLastDay, _, err = a.g.store.CountFollowUpsSince("", now-oneDayMs); err != nil {
		return out, err
	}
	for _, e := range events {
		if e.Action == domain.AuditAutoReplyRefused && e.Detail["kind"] == kindFollowUp {
			out.RefusedLastHour++
		}
	}
	return out, nil
}
