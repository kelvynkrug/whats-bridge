package send

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"go.mau.fi/whatsmeow/types"

	"github.com/kelvynkrug/whats-bridge/internal/apperr"
	"github.com/kelvynkrug/whats-bridge/internal/config"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/logx"
	"github.com/kelvynkrug/whats-bridge/internal/phone"
)

// The autoreply mode (ADR 0013): a trusted local executor answers a chat without a human
// approving each message. It is the opposite of the human gate, so it is off by default,
// takes a token of its own, has limits of its own and only ever answers the latest message
// of a person who wrote recently. Its sends still go through Draft and Confirm.

// Limit scopes of the autoreply mode, in detail.scope of RATE_LIMITED.
const (
	ScopeAutoHour = "auto_hour"
	ScopeAutoDay  = "auto_day"
	ScopeAutoChat = "auto_chat"
	// ScopeAutoOwner is the hourly limit of messages to the owner's chat.
	ScopeAutoOwner = "auto_owner"
)

// Reasons of a pause.
const (
	PauseManual       = "manual"
	PauseSendFailures = "send_failures"
	PauseTakeover     = "takeover"
)

const (
	// failureWindowMs, failureMinAttempts and failureMaxShare drive the automatic pause:
	// at least failureMinAttempts replies in the window and more than failureMaxShare of
	// them failed to send.
	failureWindowMs    = int64(10 * 60_000)
	failureMinAttempts = 5
	failureMaxShare    = 0.2
)

// AutoReply is the autoreply mode. It is safe for concurrent use; replies run one at a
// time, so its limits hold under concurrent calls.
type AutoReply struct {
	g   *Gate
	cfg config.AutoReply

	mu      sync.Mutex
	stateMu sync.Mutex
}

// NewAutoReply builds the autoreply mode on top of the gate and registers it as the
// gate's observer, to see takeovers and failed sends.
func NewAutoReply(g *Gate, cfg config.AutoReply) *AutoReply {
	a := &AutoReply{g: g, cfg: cfg}
	g.SetObserver(a)
	return a
}

func autoRefusal(status int, code, message string) *apperr.Error {
	return apperr.New(code, status, message)
}

// refuse records autoreply.refused with the error code and returns err.
func (a *AutoReply) refuse(traceID, chat string, now int64, err *apperr.Error) error {
	detail := map[string]any{"code": err.Code}
	if d, ok := err.Detail.(map[string]any); ok {
		if scope, ok := d["scope"]; ok {
			detail["scope"] = scope
		}
	}
	e := domain.AuditEvent{
		TS: now, TraceID: traceID, Agent: AutoReplyAgent, Action: domain.AuditAutoReplyRefused,
		Outcome: domain.CallDenied, Detail: detail,
	}
	if chat != "" {
		e.ChatJID = domain.Ptr(chat)
	}
	a.g.record(e)
	return err
}

// directChat parses a chat JID and accepts only a person: a phone JID or a LID.
func directChat(raw string) (string, error) {
	jid, err := normalizeTargetJID(raw)
	if err != nil {
		return "", err
	}
	parsed, _ := types.ParseJID(jid)
	switch parsed.Server {
	case types.DefaultUserServer, types.HiddenUserServer:
		return jid, nil
	}
	return "", autoRefusal(http.StatusBadRequest, "AUTOREPLY_NOT_DIRECT_CHAT",
		"the autoreply mode only answers a person's chat (@s.whatsapp.net or @lid), never a group, status, broadcast or channel")
}

func isDirectChat(jid string) bool {
	return strings.HasSuffix(jid, "@"+types.DefaultUserServer) || strings.HasSuffix(jid, "@"+types.HiddenUserServer)
}

// Reply sends text to chatJID if every rule of the mode allows it, and returns the send id
// and the estimated delay like POST /send/confirm.
func (a *AutoReply) Reply(ctx context.Context, in domain.AutoReplyInput) (string, int64, error) {
	traceID := traceOf(ctx)
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.g.nowMs()

	if !a.cfg.Enabled {
		return "", 0, a.refuse(traceID, "", now, autoRefusal(http.StatusConflict, "AUTOREPLY_DISABLED",
			"the autoreply mode is disabled on this daemon (WA_AUTOREPLY_ENABLED)"))
	}
	state, err := a.g.store.GetAutoReplyState()
	if err != nil {
		return "", 0, err
	}
	if state.Paused {
		return "", 0, a.refuse(traceID, "", now, autoRefusal(http.StatusConflict, "AUTOREPLY_PAUSED",
			"the autoreply mode is paused; resume it with 'whats-bridge auto on'").
			WithDetail(map[string]any{"reason": state.Reason, "changedAt": state.ChangedAt}))
	}

	jid, err := directChat(in.ChatJID)
	if err != nil {
		if ae, ok := apperr.As(err); ok && ae.Code != "VALIDATION" {
			return "", 0, a.refuse(traceID, in.ChatJID, now, ae)
		}
		return "", 0, err
	}
	if strings.TrimSpace(in.Text) == "" {
		return "", 0, a.refuse(traceID, jid, now, autoRefusal(http.StatusBadRequest, "AUTOREPLY_TEXT_EMPTY", `"text" is empty`))
	}
	if n := utf8.RuneCountInString(in.Text); n > a.cfg.MaxChars {
		return "", 0, a.refuse(traceID, jid, now, autoRefusal(http.StatusBadRequest, "AUTOREPLY_TEXT_TOO_LONG",
			fmt.Sprintf("the text has %d characters; the limit is %d", n, a.cfg.MaxChars)).
			WithDetail(map[string]any{"chars": n, "maxChars": a.cfg.MaxChars}))
	}
	requested := jid
	jid = a.g.conn.CanonicalChat(ctx, jid)

	block, err := a.g.IsBlocked(ctx, requested, jid)
	if err != nil {
		return "", 0, err
	}
	if block.Blocked {
		return "", 0, a.refuse(traceID, jid, now, autoRefusal(http.StatusForbidden, "AUTOREPLY_BLOCKED",
			fmt.Sprintf("destination blocked (%s)", block.Reason)))
	}

	view, err := a.chatView(jid, now)
	if err != nil {
		return "", 0, err
	}
	if view.Paused {
		code, msg := "AUTOREPLY_CHAT_PAUSED", "the autoreply mode is paused in this chat"
		if *view.Reason == PauseTakeover {
			code, msg = "AUTOREPLY_TAKEOVER", "a human answered this chat; the autoreply mode stays out of it for now"
		}
		return "", 0, a.refuse(traceID, jid, now, autoRefusal(http.StatusConflict, code, msg).
			WithDetail(map[string]any{"pausedUntil": view.PausedUntil}))
	}

	owner := a.isOwner(a.ownerAddresses(ctx), jid)
	if !owner {
		if refusal, err := a.checkInbound(jid, now); err != nil || refusal != nil {
			if err != nil {
				return "", 0, err
			}
			return "", 0, a.refuse(traceID, jid, now, refusal)
		}
	}

	quote := nonEmpty(in.ReplyToMessageID)
	if quote != nil {
		msg, err := a.g.store.GetMessage(*quote)
		if err != nil {
			return "", 0, err
		}
		if msg == nil {
			return "", 0, a.refuse(traceID, jid, now, autoRefusal(http.StatusNotFound, "AUTOREPLY_REPLY_NOT_FOUND",
				fmt.Sprintf("message %q not found", *quote)))
		}
		if msg.ChatJID != jid {
			return "", 0, a.refuse(traceID, jid, now, autoRefusal(http.StatusConflict, "AUTOREPLY_REPLY_WRONG_CHAT",
				"replyToMessageId belongs to another chat"))
		}
	}

	limit, err := a.exceededLimit(jid, now)
	if err == nil && limit == nil && owner {
		limit, err = a.exceededOwnerLimit(ctx, now)
	}
	if err != nil {
		return "", 0, err
	}
	if limit != nil {
		return "", 0, a.refuse(traceID, jid, now, limit)
	}

	draft, err := a.g.DraftAutoReply(ctx, jid, in.Text, quote)
	if err != nil {
		if ae, ok := apperr.As(err); ok {
			return "", 0, a.refuse(traceID, jid, now, ae)
		}
		return "", 0, err
	}
	var warning *apperr.Error
	switch {
	case slices.Contains(draft.Warnings, domain.WarnNeverContacted):
		warning = autoRefusal(http.StatusConflict, "AUTOREPLY_NEW_CONTACT",
			"the autoreply mode never starts a conversation")
	case slices.Contains(draft.Warnings, domain.WarnQuietHours):
		warning = autoRefusal(http.StatusConflict, "AUTOREPLY_QUIET_HOURS",
			fmt.Sprintf("quiet hours (%s): the autoreply mode does not send now", a.g.cfg.QuietHours.Raw))
	}
	if warning != nil {
		a.discard(ctx, draft.ConfirmToken)
		return "", 0, a.refuse(traceID, jid, now, warning)
	}

	sendID, etaMs, err := a.g.ConfirmAutoReply(ctx, draft.ConfirmToken)
	if err != nil {
		a.discard(ctx, draft.ConfirmToken)
		if ae, ok := apperr.As(err); ok {
			return "", 0, a.refuse(traceID, jid, now, ae)
		}
		return "", 0, err
	}
	detail := map[string]any{"sendId": sendID, "draftId": DraftIDFor(draft.ConfirmToken), "bubbles": len(draft.Bubbles)}
	if quote != nil {
		detail["replyToMessageId"] = *quote
	}
	if owner {
		detail["owner"] = true
	}
	a.g.record(domain.AuditEvent{
		TS: now, TraceID: traceID, Agent: AutoReplyAgent, Action: domain.AuditAutoReplySent,
		ChatJID: domain.Ptr(jid), Outcome: domain.CallOK, Detail: detail,
	})
	return sendID, etaMs, nil
}

// checkInbound is the rule that the mode only answers: the latest message of the chat is
// from the other person, recent, and not answered yet.
func (a *AutoReply) checkInbound(jid string, now int64) (*apperr.Error, error) {
	latest, err := a.g.store.ListMessages(jid, 1, nil)
	if err != nil {
		return nil, err
	}
	if len(latest) == 0 || latest[0].FromMe {
		return autoRefusal(http.StatusConflict, "AUTOREPLY_NOT_INBOUND",
			"the latest message of this chat is not from the other person"), nil
	}
	if age, window := now-latest[0].TS, a.cfg.InboundWindow.Milliseconds(); age > window {
		return autoRefusal(http.StatusConflict, "AUTOREPLY_INBOUND_STALE",
			"the latest message of this chat is too old to answer automatically").
			WithDetail(map[string]any{"ageMs": age, "windowMs": window}), nil
	}
	answered, err := a.alreadyAnswered(jid, latest[0].TS)
	if err != nil {
		return nil, err
	}
	if answered {
		return autoRefusal(http.StatusConflict, "AUTOREPLY_ALREADY_ANSWERED",
			"the mode already answered the latest message of this chat, or a reply to it is still on its way"), nil
	}
	return nil, nil
}

// ownerAddresses are the addresses of the owner's chat (WA_AUTOREPLY_OWNER_JID): as
// configured, its canonical chat and the other address of the same person. None when no
// owner is configured.
func (a *AutoReply) ownerAddresses(ctx context.Context) []string {
	if a.cfg.OwnerJID == "" {
		return nil
	}
	out := []string{a.cfg.OwnerJID}
	for _, addr := range []string{a.g.conn.CanonicalChat(ctx, a.cfg.OwnerJID), a.g.conn.OtherAddress(ctx, a.cfg.OwnerJID)} {
		if addr != "" && !slices.Contains(out, addr) {
			out = append(out, addr)
		}
	}
	return out
}

// isOwner reports whether jid, the chat the reply really goes to, is the owner's. The
// address the caller asked for does not count: only where the message lands.
func (a *AutoReply) isOwner(owner []string, jid string) bool {
	return slices.Contains(owner, jid)
}

// exceededOwnerLimit is the owner's own hourly limit, on top of the mode's limits.
func (a *AutoReply) exceededOwnerLimit(ctx context.Context, now int64) (*apperr.Error, error) {
	n, oldest, err := a.g.store.CountAutoReplySendsToChatsSince(a.ownerAddresses(ctx), now-oneHourMs)
	if err != nil || n < a.cfg.OwnerPerHour {
		return nil, err
	}
	var retry *int64
	if oldest != nil {
		retry = domain.Ptr(max(0, *oldest+oneHourMs-now))
	}
	return rateLimited(ScopeAutoOwner, fmt.Sprintf("limit of %d messages to the owner per hour reached", a.cfg.OwnerPerHour), retry), nil
}

// alreadyAnswered reports whether a reply of the mode to this chat is still queued or
// sending, or the mode delivered a message after the latest inbound one (at inboundTS).
func (a *AutoReply) alreadyAnswered(jid string, inboundTS int64) (bool, error) {
	pending, err := a.g.store.PendingAutoReplySendsToChat(jid)
	if err != nil || pending > 0 {
		return pending > 0, err
	}
	last, err := a.g.store.LastAutoReplyMessageAt(jid)
	return last != nil && *last >= inboundTS, err
}

// discard drops a draft of the mode that will not be confirmed. It is not a human
// cancelling a send, so it leaves no send.cancelled: autoreply.refused tells the story.
func (a *AutoReply) discard(ctx context.Context, token string) {
	if _, err := a.g.store.CancelDraft(token); err != nil {
		a.g.log.ErrorContext(ctx, "failed to discard an autoreply draft", "draftId", DraftIDFor(token), "error", err)
	}
}

// exceededLimit checks the mode's own limits: replies per hour, per day and the gap
// between two replies in the same chat.
func (a *AutoReply) exceededLimit(jid string, now int64) (*apperr.Error, error) {
	windows := []struct {
		scope, unit string
		span        int64
		limit       int
	}{
		{ScopeAutoHour, "hour", oneHourMs, a.cfg.PerHour},
		{ScopeAutoDay, "day", oneDayMs, a.cfg.PerDay},
	}
	for _, w := range windows {
		n, err := a.g.store.CountAutoReplySendsSince(now - w.span)
		if err != nil {
			return nil, err
		}
		if n < w.limit {
			continue
		}
		var retry *int64
		oldest, err := a.g.store.OldestAutoReplySendSince(now - w.span)
		if err != nil {
			return nil, err
		}
		if oldest != nil {
			retry = domain.Ptr(max(0, *oldest+w.span-now))
		}
		return rateLimited(w.scope, fmt.Sprintf("limit of %d automatic replies per %s reached", w.limit, w.unit), retry), nil
	}
	if gap := a.cfg.ChatMinInterval.Milliseconds(); gap > 0 {
		last, err := a.g.store.LastAutoReplySendToChatAt(jid)
		if err != nil {
			return nil, err
		}
		if last != nil && now-*last < gap {
			retry := *last + gap - now
			msg := fmt.Sprintf("wait %ds to answer this chat again", int64(math.Ceil(float64(retry)/1000)))
			return rateLimited(ScopeAutoChat, msg, &retry), nil
		}
	}
	return nil, nil
}

// chatView is the pause of a chat: by hand, by a human taking over, or none. A takeover is
// the newest message from the account in the chat that the mode did not send, within the
// pause, and after the last manual resume.
func (a *AutoReply) chatView(jid string, now int64) (domain.AutoReplyChatView, error) {
	view := domain.AutoReplyChatView{ChatJID: jid}
	rec, err := a.g.store.GetAutoReplyChat(jid)
	if err != nil {
		return view, err
	}
	if rec != nil && rec.Paused && (rec.PausedUntil == nil || *rec.PausedUntil > now) {
		view.Paused, view.Reason, view.PausedUntil = true, domain.Ptr(PauseManual), rec.PausedUntil
		return view, nil
	}
	pause := a.cfg.TakeoverPause.Milliseconds()
	since := now - pause
	if rec != nil && rec.ResumedAt != nil && *rec.ResumedAt > since {
		since = *rec.ResumedAt
	}
	last, err := a.g.store.LastHumanMessageAt(jid, since, "")
	if err != nil {
		return view, err
	}
	if last != nil && *last+pause > now {
		view.Paused, view.Reason, view.PausedUntil = true, domain.Ptr(PauseTakeover), domain.Ptr(*last+pause)
	}
	return view, nil
}

// ObserveMessage looks at a new message from WhatsApp (the phone or another linked
// device). A message from the account that the mode did not send is a human taking over.
func (a *AutoReply) ObserveMessage(m domain.StoredMessage) {
	if !a.cfg.Enabled || !m.FromMe || !isDirectChat(m.ChatJID) {
		return
	}
	auto, err := a.g.store.IsAutoReplyMessage(m.ID)
	if err != nil {
		a.g.log.Error("autoreply: failed to check a message from the account", "error", err)
		return
	}
	if !auto {
		a.holdChat(m.ChatJID)
		a.takeover(m.ChatJID, m.ID, m.TS, "whatsapp", "")
	}
}

// holdChat cancels the mode's sends still running in chat, under either of its addresses.
func (a *AutoReply) holdChat(chat string) {
	canonical := a.g.conn.CanonicalChat(context.Background(), chat)
	if n := a.g.CancelAutoReplies(chat, canonical); n > 0 {
		a.g.log.Info("autoreply: held back replies still on their way in a chat", "sends", n)
	}
}

// AllowAutoSend implements Observer: the last check before a reply's first message goes
// out, so a pause or a takeover that came while it waited in the queue holds it back.
func (a *AutoReply) AllowAutoSend(jid string) bool {
	if !a.cfg.Enabled {
		return false
	}
	state, err := a.g.store.GetAutoReplyState()
	if err != nil {
		a.g.log.Error("autoreply: failed to read the switch before a send", "error", err)
		return false
	}
	if state.Paused {
		return false
	}
	view, err := a.chatView(jid, a.g.nowMs())
	if err != nil {
		a.g.log.Error("autoreply: failed to check the chat before a send", "error", err)
		return false
	}
	return !view.Paused
}

// MessageSent implements Observer: a message the gate sent for anyone but the mode is a
// human (the dashboard) or another agent taking over.
func (a *AutoReply) MessageSent(m SentMessage) {
	if m.AutoReply || !a.cfg.Enabled || !isDirectChat(m.ChatJID) {
		return
	}
	a.holdChat(m.ChatJID)
	a.takeover(m.ChatJID, m.MessageID, m.TS, "gate", m.Agent)
}

// takeover records autoreply.takeover when the message starts one: no other message from
// a human in the chat within the pause before it.
func (a *AutoReply) takeover(chat, messageID string, ts int64, source, agent string) {
	pause := a.cfg.TakeoverPause.Milliseconds()
	prev, err := a.g.store.LastHumanMessageAt(chat, ts-pause, messageID)
	if err != nil {
		a.g.log.Error("autoreply: failed to check a takeover", "error", err)
		return
	}
	if prev != nil {
		return
	}
	detail := map[string]any{"messageId": messageID, "source": source, "pausedUntil": ts + pause}
	if agent != "" {
		detail["agent"] = agent
	}
	a.g.record(domain.AuditEvent{
		TS: a.g.nowMs(), TraceID: logx.NewTraceID(), Agent: AutoReplyAgent, Action: domain.AuditAutoReplyTakeover,
		ChatJID: domain.Ptr(chat), Outcome: domain.CallOK, Detail: detail,
	})
	a.g.log.Info("autoreply: a human took over a chat; the mode stays out of it",
		"source", source, "pausedUntil", time.UnixMilli(ts+pause).Format(time.RFC3339))
}

// SendFinished implements Observer: a failed reply may pause the whole mode.
func (a *AutoReply) SendFinished(s FinishedSend) {
	if !s.AutoReply || s.Stage != domain.StageFailed {
		return
	}
	now := a.g.nowMs()
	attempts, err := a.g.store.CountAutoReplySendsSince(now - failureWindowMs)
	if err != nil {
		a.g.log.Error("autoreply: failed to count recent replies", "error", err)
		return
	}
	failed, err := a.g.store.CountAutoReplyFailedSince(now - failureWindowMs)
	if err != nil {
		a.g.log.Error("autoreply: failed to count recent failures", "error", err)
		return
	}
	if attempts < failureMinAttempts || float64(failed) <= failureMaxShare*float64(attempts) {
		return
	}
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	state, err := a.g.store.GetAutoReplyState()
	if err != nil || state.Paused {
		return
	}
	if err := a.g.store.SetAutoReplyState(true, domain.Ptr(PauseSendFailures), now); err != nil {
		a.g.log.Error("autoreply: failed to pause after send failures", "error", err)
		return
	}
	held := a.g.CancelAutoReplies()
	a.g.record(domain.AuditEvent{
		TS: now, TraceID: logx.NewTraceID(), Agent: AutoReplyAgent, Action: domain.AuditAutoReplyPaused, Outcome: domain.CallOK,
		Detail: map[string]any{"scope": "global", "reason": PauseSendFailures, "attempts": attempts, "failed": failed,
			"windowMs": failureWindowMs, "cancelled": held},
	})
	a.g.log.Error("autoreply paused: too many replies failed to send; resume with 'whats-bridge auto on'",
		"attempts", attempts, "failed", failed)
}

// Status is GET /auto. chat, when not empty, adds the state of that chat.
func (a *AutoReply) Status(ctx context.Context, chat string) (domain.AutoReplyStatus, *domain.AutoReplyChatView, error) {
	now := a.g.nowMs()
	state, err := a.g.store.GetAutoReplyState()
	if err != nil {
		return domain.AutoReplyStatus{}, nil, err
	}
	out := domain.AutoReplyStatus{
		Enabled:      a.cfg.Enabled,
		Paused:       state.Paused,
		PausedReason: state.Reason,
		ChangedAt:    state.ChangedAt,
		Active:       a.cfg.Enabled && !state.Paused,
		Limits: domain.AutoReplyLimits{
			PerHour:           a.cfg.PerHour,
			PerDay:            a.cfg.PerDay,
			ChatMinIntervalMs: a.cfg.ChatMinInterval.Milliseconds(),
			InboundWindowMs:   a.cfg.InboundWindow.Milliseconds(),
			MaxChars:          a.cfg.MaxChars,
			TakeoverPauseMs:   a.cfg.TakeoverPause.Milliseconds(),
			OwnerPerHour:      a.cfg.OwnerPerHour,
		},
		PausedChats: []domain.AutoReplyChatView{},
	}
	counts := []struct {
		dst   *int
		count func(int64) (int, error)
		since int64
	}{
		{&out.Counters.SentLastHour, a.g.store.CountAutoReplySendsSince, now - oneHourMs},
		{&out.Counters.SentLastDay, a.g.store.CountAutoReplySendsSince, now - oneDayMs},
		{&out.Counters.AttemptsInWindow, a.g.store.CountAutoReplySendsSince, now - failureWindowMs},
		{&out.Counters.FailedInWindow, a.g.store.CountAutoReplyFailedSince, now - failureWindowMs},
	}
	for _, c := range counts {
		if *c.dst, err = c.count(c.since); err != nil {
			return out, nil, err
		}
	}
	if a.cfg.OwnerJID != "" {
		out.Owner = domain.Ptr(phone.Mask(a.cfg.OwnerJID))
		if out.Counters.OwnerSentLastHour, _, err = a.g.store.CountAutoReplySendsToChatsSince(a.ownerAddresses(ctx), now-oneHourMs); err != nil {
			return out, nil, err
		}
	}
	events, err := a.g.store.AuditSince(now - oneHourMs)
	if err != nil {
		return out, nil, err
	}
	for _, e := range events {
		if e.Action == domain.AuditAutoReplyRefused {
			out.Counters.RefusedLastHour++
		}
	}
	paused, err := a.g.store.ListPausedAutoReplyChats(now)
	if err != nil {
		return out, nil, err
	}
	for _, c := range paused {
		out.PausedChats = append(out.PausedChats, domain.AutoReplyChatView{
			ChatJID: c.ChatJID, Paused: true, Reason: domain.Ptr(PauseManual), PausedUntil: c.PausedUntil,
		})
	}
	if chat == "" {
		return out, nil, nil
	}
	jid, err := directChat(chat)
	if err != nil {
		return out, nil, err
	}
	view, err := a.chatView(a.g.conn.CanonicalChat(ctx, jid), now)
	if err != nil {
		return out, nil, err
	}
	return out, &view, nil
}

// Pause turns the mode off until Resume, across restarts.
func (a *AutoReply) Pause(ctx context.Context, agent string) error {
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	now := a.g.nowMs()
	if err := a.g.store.SetAutoReplyState(true, domain.Ptr(PauseManual), now); err != nil {
		return err
	}
	held := a.g.CancelAutoReplies()
	a.g.record(domain.AuditEvent{
		TS: now, TraceID: traceOf(ctx), Agent: agent, Action: domain.AuditAutoReplyPaused, Outcome: domain.CallOK,
		Detail: map[string]any{"scope": "global", "reason": PauseManual, "cancelled": held},
	})
	a.g.log.InfoContext(ctx, "autoreply paused", "agent", agent)
	return nil
}

// Resume turns the mode back on. It fails with AUTOREPLY_DISABLED when the daemon runs
// without WA_AUTOREPLY_ENABLED.
func (a *AutoReply) Resume(ctx context.Context, agent string) error {
	if !a.cfg.Enabled {
		return autoRefusal(http.StatusConflict, "AUTOREPLY_DISABLED",
			"the autoreply mode is disabled on this daemon: set WA_AUTOREPLY_ENABLED=true and restart it")
	}
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	now := a.g.nowMs()
	if err := a.g.store.SetAutoReplyState(false, nil, now); err != nil {
		return err
	}
	a.g.record(domain.AuditEvent{
		TS: now, TraceID: traceOf(ctx), Agent: agent, Action: domain.AuditAutoReplyResumed, Outcome: domain.CallOK,
		Detail: map[string]any{"scope": "global"},
	})
	a.g.log.InfoContext(ctx, "autoreply resumed", "agent", agent)
	return nil
}

// PauseChat pauses the mode in one chat, for minutes when not nil, else until ResumeChat.
func (a *AutoReply) PauseChat(ctx context.Context, chat string, minutes *int64, agent string) (domain.AutoReplyChatView, error) {
	jid, err := directChat(chat)
	if err != nil {
		return domain.AutoReplyChatView{}, err
	}
	jid = a.g.conn.CanonicalChat(ctx, jid)
	now := a.g.nowMs()
	var until *int64
	if minutes != nil {
		until = domain.Ptr(now + *minutes*60_000)
	}
	if err := a.g.store.PauseAutoReplyChat(jid, until, now); err != nil {
		return domain.AutoReplyChatView{}, err
	}
	held := a.g.CancelAutoReplies(jid)
	a.g.record(domain.AuditEvent{
		TS: now, TraceID: traceOf(ctx), Agent: agent, Action: domain.AuditAutoReplyPaused,
		ChatJID: domain.Ptr(jid), Outcome: domain.CallOK,
		Detail: map[string]any{"scope": "chat", "reason": PauseManual, "pausedUntil": until, "cancelled": held},
	})
	return a.chatView(jid, now)
}

// ResumeChat ends the manual pause of a chat and any takeover until now.
func (a *AutoReply) ResumeChat(ctx context.Context, chat, agent string) (domain.AutoReplyChatView, error) {
	jid, err := directChat(chat)
	if err != nil {
		return domain.AutoReplyChatView{}, err
	}
	jid = a.g.conn.CanonicalChat(ctx, jid)
	now := a.g.nowMs()
	if err := a.g.store.ResumeAutoReplyChat(jid, now); err != nil {
		return domain.AutoReplyChatView{}, err
	}
	a.g.record(domain.AuditEvent{
		TS: now, TraceID: traceOf(ctx), Agent: agent, Action: domain.AuditAutoReplyResumed,
		ChatJID: domain.Ptr(jid), Outcome: domain.CallOK, Detail: map[string]any{"scope": "chat"},
	})
	return a.chatView(jid, now)
}

var _ Observer = (*AutoReply)(nil)
