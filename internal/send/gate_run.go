package send

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/apperr"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/media/outbound"
	"github.com/kelvynkrug/whats-bridge/internal/store"
	"github.com/kelvynkrug/whats-bridge/internal/whatsapp"
)

// sendProgress tracks the messages already sent by one send.
type sendProgress struct {
	g      *Gate
	sendID string
	chat   string
	agent  string
	auto   bool
	ids    []string
}

func (p *sendProgress) idsJSON() *string {
	raw, _ := json.Marshal(p.ids)
	return domain.Ptr(string(raw))
}

func (p *sendProgress) stage(s domain.SendStage) {
	p.update(store.UpdateSendOptions{Stage: domain.Ptr(string(s))})
}

func (p *sendProgress) sent(id string) {
	p.ids = append(p.ids, id)
	p.update(store.UpdateSendOptions{BubblesSent: domain.Ptr(len(p.ids)), MessageIDsJSON: p.idsJSON()})
	now := p.g.nowMs()
	if p.auto {
		if err := p.g.store.InsertAutoReplyMessage(id, p.chat, p.sendID, now); err != nil {
			p.g.log.Error("failed to record autoreply message", "sendId", p.sendID, "error", err)
		}
	}
	if o := p.g.observe(); o != nil {
		o.MessageSent(SentMessage{SendID: p.sendID, ChatJID: p.chat, MessageID: id, Agent: p.agent, AutoReply: p.auto, TS: now})
	}
}

func (p *sendProgress) update(patch store.UpdateSendOptions) {
	if err := p.g.store.UpdateSend(p.sendID, patch); err != nil {
		p.g.log.Error("failed to update send", "sendId", p.sendID, "error", err)
	}
}

// opContext is the context of one network operation of a send. It is detached from the
// send context on purpose: cancelling a send stops it before the next bubble, never in the
// middle of a message already on its way.
func opContext(sendCtx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(sendCtx), opTimeout)
}

// runSend runs a confirmed send (media first, then the text bubbles with the human delay)
// and records the stage as it goes. It runs in its own goroutine.
func (g *Gate) runSend(ctx context.Context, sendID, jid string, payload draftPayload, agent, traceID string) {
	defer g.wg.Done()
	prog := &sendProgress{g: g, sendID: sendID, chat: jid, agent: agent, auto: payload.AutoReply, ids: []string{}}
	var err error
	held := false
	if g.waitTurn(ctx, jid) {
		err = g.executeSend(ctx, prog, jid, payload)
		g.endTurn(jid, len(prog.ids) > 0)
	}
	if errors.Is(err, errAutoReplyHeld) {
		err, held = nil, true
	}

	finishedAt := g.nowMs()
	final := domain.StageDone
	switch {
	case err != nil:
		final = domain.StageFailed
		prog.update(store.UpdateSendOptions{
			Stage: domain.Ptr(string(domain.StageFailed)), FinishedAt: &finishedAt, MessageIDsJSON: prog.idsJSON(),
		})
		g.log.ErrorContext(ctx, "send failed", "sendId", sendID, "error", err)
		g.record(domain.AuditEvent{
			TS: finishedAt, TraceID: traceID, Agent: agent, Action: domain.AuditSendFailed,
			ChatJID: domain.Ptr(jid), Outcome: domain.CallError,
			Detail: map[string]any{"sendId": sendID, "error": err.Error()},
		})
	case ctx.Err() != nil || held:
		final = domain.StageCancelled
		prog.update(store.UpdateSendOptions{
			Stage: domain.Ptr(string(domain.StageCancelled)), FinishedAt: &finishedAt,
			Cancelled: domain.Ptr(true), MessageIDsJSON: prog.idsJSON(),
		})
		detail := map[string]any{"sendId": sendID, "sent": len(prog.ids)}
		switch cause := context.Cause(ctx); {
		case errors.Is(cause, errShutdown):
			detail["reason"] = "shutdown"
		case held || errors.Is(cause, errAutoReplyHeld):
			detail["reason"] = "autoreply_held"
		}
		g.record(domain.AuditEvent{
			TS: finishedAt, TraceID: traceID, Agent: agent, Action: domain.AuditSendCancelled,
			ChatJID: domain.Ptr(jid), Outcome: domain.CallOK, Detail: detail,
		})
	default:
		prog.update(store.UpdateSendOptions{
			Stage: domain.Ptr(string(domain.StageDone)), FinishedAt: &finishedAt, MessageIDsJSON: prog.idsJSON(),
		})
		g.record(domain.AuditEvent{
			TS: finishedAt, TraceID: traceID, Agent: agent, Action: domain.AuditSendCompleted,
			ChatJID: domain.Ptr(jid), Outcome: domain.CallOK,
			Detail: map[string]any{"sendId": sendID, "sent": len(prog.ids)},
		})
	}

	g.runMu.Lock()
	if r, ok := g.running[sendID]; ok {
		r.cancel(nil)
		delete(g.running, sendID)
	}
	g.runMu.Unlock()

	if o := g.observe(); o != nil {
		o.SendFinished(FinishedSend{SendID: sendID, ChatJID: jid, AutoReply: payload.AutoReply, Stage: final})
	}

	// Every send, including one that failed halfway, ends by telling WhatsApp the device
	// is offline again: sending marks it in use, and then the phone stops notifying.
	offCtx, cancel := opContext(ctx)
	defer cancel()
	g.conn.MarkOffline(offCtx)
}

// waitTurn waits until no other send is running and, when the last send went to someone
// else, for a random gap between WA_SEND_GAP_MIN_SECONDS and WA_SEND_GAP_MAX_SECONDS after
// it ended. The send stays queued meanwhile. False means ctx ended first, without the turn.
func (g *Gate) waitTurn(ctx context.Context, jid string) bool {
	select {
	case g.turn <- struct{}{}:
	case <-ctx.Done():
		return false
	}
	if g.lastChat == "" || g.lastChat == jid {
		return true
	}
	wait := g.lastEnd.Add(g.sendGap()).Sub(g.now())
	if wait <= 0 {
		return true
	}
	g.log.InfoContext(ctx, "waiting before sending to another recipient", "wait", wait.Round(time.Second).String())
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		<-g.turn
		return false
	}
}

// endTurn releases the turn. A send that delivered something becomes the last one.
func (g *Gate) endTurn(jid string, sent bool) {
	if sent {
		g.lastChat = jid
		g.lastEnd = g.now()
	}
	<-g.turn
}

func (g *Gate) sendGap() time.Duration {
	lo, hi := g.cfg.SendGapMin, g.cfg.SendGapMax
	return lo + time.Duration(float64(hi-lo)*cryptoRng())
}

// executeSend sends the media and the bubbles. A cancelled ctx stops before the next
// message and is not an error.
func (g *Gate) executeSend(ctx context.Context, prog *sendProgress, jid string, payload draftPayload) error {
	if ctx.Err() != nil {
		return nil
	}
	if payload.AutoReply && !g.allowAuto(jid, payload) {
		return errAutoReplyHeld
	}
	prog.stage(domain.StageReading)

	// The quote only goes on the FIRST message of the send. Quoting the same message on
	// every bubble is what a bot does; a human quotes once and goes on.
	var quoted *whatsapp.QuoteRef
	if payload.QuoteMessageID != nil {
		q, err := g.conn.BuildQuoted(*payload.QuoteMessageID)
		if err != nil || q == nil {
			g.log.WarnContext(ctx, "quoted message not found; sending without the quote",
				"sendId", prog.sendID, "quoteMessageId", *payload.QuoteMessageID, "error", err)
		} else {
			quoted = q
		}
	}
	// Drafts from older versions have no mentions in the payload.
	mentions := payload.Mentions

	if payload.MediaPath != nil {
		if ctx.Err() != nil {
			return nil
		}
		caption := ""
		if payload.Caption != nil {
			caption = *payload.Caption
		}
		id, err := g.sendMedia(ctx, jid, *payload.MediaPath, caption, quoted, MentionsForChunk(caption, mentions))
		if err != nil {
			return err
		}
		quoted = nil // used by the media
		prog.sent(id)
	}

	if len(payload.Bubbles) == 0 {
		return nil
	}
	prog.stage(domain.StageTyping)
	plan := CompressPlan(PlanDelay(payload.Bubbles), g.cfg.SendMaxDelay.Milliseconds())
	_, err := ExecutePlan(ctx, plan, PlanIO{
		Presence: g.typingPresence(ctx, jid),
		Send: func(bubble string) (string, error) {
			if payload.AutoReply && len(prog.ids) == 0 && !g.allowAuto(jid, payload) {
				return "", errAutoReplyHeld
			}
			prog.stage(domain.StageSending)
			opCtx, cancel := opContext(ctx)
			defer cancel()
			// Mentions are not consumed like the quote: each bubble carries its own,
			// because the app matches the @<digits> present in that bubble.
			id, err := g.conn.SendText(opCtx, jid, bubble, quoted, MentionsForChunk(bubble, mentions))
			if err != nil {
				return "", err
			}
			quoted = nil // only the first bubble quotes
			prog.sent(id)
			return id, nil
		},
	})
	return err
}

// typingPresence is the chat state callback of a send. Without WA_SEND_TYPING it only
// keeps the plan's timing: going online keeps the device in use, and the phone stops
// notifying until the MarkOffline at the end of the send. With it, the recipient sees
// "typing" before each bubble. A presence failure is logged and never stops the send.
func (g *Gate) typingPresence(ctx context.Context, jid string) func(Presence) error {
	if !g.cfg.SendTyping {
		return func(Presence) error { return nil }
	}
	return func(p Presence) error {
		if ctx.Err() != nil {
			return nil
		}
		opCtx, cancel := opContext(ctx)
		defer cancel()
		if err := g.conn.SetTyping(opCtx, jid, p == PresenceComposing); err != nil {
			g.log.WarnContext(ctx, "failed to update the typing state", "state", string(p), "error", err)
		}
		return nil
	}
}

// sendMedia builds the media message with outbound and sends it.
func (g *Gate) sendMedia(ctx context.Context, jid, path, caption string, quoted *whatsapp.QuoteRef, mentions []string) (string, error) {
	if g.media == nil {
		return "", errors.New("media sending is not configured")
	}
	// Checked again: the file may have changed between the confirm and the send.
	path, err := g.resolveMediaPath(path)
	if err != nil {
		return "", err
	}
	opCtx, cancel := opContext(ctx)
	defer cancel()
	opts := outbound.Options{Caption: caption, Mentions: mentions, Guard: g.guardStateFile}
	if quoted != nil {
		opts.Quoted = g.conn.ContextInfo(quoted, jid, nil)
	}
	m, err := g.media.Build(opCtx, path, opts)
	if err != nil {
		return "", fmt.Errorf("build media: %w", err)
	}
	return g.conn.SendMessage(opCtx, jid, m.Message)
}

// Cancel interrupts a running send: its context is cancelled, so the human delay stops
// at once and nothing else goes out. A send that already finished reports cancelled
// false with its final stage.
func (g *Gate) Cancel(ctx context.Context, sendID string) (bool, string, error) {
	row, err := g.store.GetSend(sendID)
	if err != nil {
		return false, "", err
	}
	if row == nil {
		return false, "", apperr.NotFound("NOT_FOUND", fmt.Sprintf("send %q not found", sendID))
	}
	g.runMu.Lock()
	r, ok := g.running[sendID]
	g.runMu.Unlock()
	if !ok {
		// Not running anymore: it finished before the cancel request arrived.
		return false, row.Stage, nil
	}
	r.cancel(context.Canceled)
	return true, row.Stage, nil
}

// Shutdown stops the gate: new confirms are refused, every running send is cancelled and
// Shutdown waits for their goroutines to record the outcome, or for ctx to end.
func (g *Gate) Shutdown(ctx context.Context) error {
	g.mu.Lock()
	g.closed = true
	g.mu.Unlock()

	g.runMu.Lock()
	for _, r := range g.running {
		r.cancel(errShutdown)
	}
	g.runMu.Unlock()

	done := make(chan struct{})
	go func() {
		g.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Snapshot is the gate state for the dashboard: the hourly limit usage, quiet hours,
// drafts waiting for approval (without the token) and running sends.
func (g *Gate) Snapshot(ctx context.Context) (domain.GateSnapshot, error) {
	now := g.nowMs()
	pending, err := g.store.ListPendingDrafts(now)
	if err != nil {
		return domain.GateSnapshot{}, err
	}
	drafts := make([]domain.PendingDraftView, 0, len(pending))
	for _, d := range pending {
		var p draftPayload
		if err := json.Unmarshal([]byte(d.PayloadJSON), &p); err != nil {
			g.log.WarnContext(ctx, "unreadable draft payload", "draftId", DraftIDFor(d.ConfirmToken), "error", err)
			continue
		}
		name, err := g.store.GetChatName(d.ChatJID)
		if err != nil {
			return domain.GateSnapshot{}, err
		}
		masked, err := g.maskedNumber(d.ChatJID)
		if err != nil {
			return domain.GateSnapshot{}, err
		}
		drafts = append(drafts, domain.PendingDraftView{
			ID:           DraftIDFor(d.ConfirmToken),
			Action:       p.action(),
			ChatJID:      d.ChatJID,
			Name:         name,
			MaskedNumber: masked,
			Bubbles:      domain.NonNil(p.Bubbles),
			MediaPath:    p.MediaPath,
			Warnings:     domain.NonNil(p.Warnings),
			Mentions:     len(p.Mentions),
			Agent:        d.Agent,
			CreatedAt:    d.CreatedAt,
			ExpiresAt:    d.ExpiresAt,
		})
	}

	// Running means a live goroutine: the stage in the database of a send that died with
	// the previous process never moves again.
	g.runMu.Lock()
	ids := make([]string, 0, len(g.running))
	for id := range g.running {
		ids = append(ids, id)
	}
	g.runMu.Unlock()
	sends := make([]domain.ActiveSendView, 0, len(ids))
	for _, id := range ids {
		s, err := g.store.GetSend(id)
		if err != nil {
			return domain.GateSnapshot{}, err
		}
		if s == nil {
			continue
		}
		name, err := g.store.GetChatName(s.ChatJID)
		if err != nil {
			return domain.GateSnapshot{}, err
		}
		sends = append(sends, domain.ActiveSendView{
			SendID:       s.SendID,
			ChatJID:      s.ChatJID,
			Name:         name,
			Stage:        s.Stage,
			BubblesTotal: deref(s.BubblesTotal),
			BubblesSent:  deref(s.BubblesSent),
			Agent:        s.Agent,
			StartedAt:    s.StartedAt,
		})
	}
	sort.Slice(sends, func(i, j int) bool { return sends[i].StartedAt < sends[j].StartedAt })

	lastHour, err := g.store.CountSendsSince(now - oneHourMs)
	if err != nil {
		return domain.GateSnapshot{}, err
	}
	return domain.GateSnapshot{
		SendsLastHour: lastHour,
		SendsPerHour:  g.cfg.SendsPerHour,
		QuietHours: domain.QuietHoursView{
			Active: g.cfg.QuietHours.Contains(g.now()),
			Window: g.cfg.QuietHours.Raw,
		},
		DraftTTLMs: g.cfg.DraftTTL.Milliseconds(),
		Drafts:     drafts,
		Sends:      sends,
	}, nil
}

func deref(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}
