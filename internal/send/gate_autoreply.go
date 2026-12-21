package send

import (
	"context"
	"errors"
	"slices"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/store"
)

// AutoReplyAgent is the agent the autoreply mode sends as (ADR 0013).
const AutoReplyAgent = "autoreply"

// SentMessage is one message the gate delivered.
type SentMessage struct {
	SendID    string
	ChatJID   string
	MessageID string
	Agent     string
	AutoReply bool
	TS        int64
}

// FinishedSend is a send that reached its final stage.
type FinishedSend struct {
	SendID    string
	ChatJID   string
	AutoReply bool
	Stage     domain.SendStage
}

// Observer hears what the gate delivers. Its methods run on the send goroutine and must
// not block.
type Observer interface {
	MessageSent(m SentMessage)
	SendFinished(s FinishedSend)
	// AllowAutoSend is asked before the first message of an autoreply send goes out, with
	// followUp for a follow-up (ADR 0014). False holds the send back: it ends cancelled,
	// with nothing sent.
	AllowAutoSend(chatJID string, followUp bool) bool
}

// errAutoReplyHeld cancels an autoreply send that the mode no longer allows: the mode or
// the chat was paused, or a human took the chat over, while it waited.
var errAutoReplyHeld = errors.New("autoreply send held back")

// CancelAutoReplies cancels the autoreply sends still running, in chats (every chat when
// none is given), through the same path as POST /send/cancel. A bubble already on its way
// still arrives; nothing after it goes out. It returns how many sends it cancelled.
func (g *Gate) CancelAutoReplies(chats ...string) int {
	g.runMu.Lock()
	defer g.runMu.Unlock()
	n := 0
	for _, r := range g.running {
		if !r.auto || (len(chats) > 0 && !slices.Contains(chats, r.chat)) {
			continue
		}
		r.cancel(errAutoReplyHeld)
		n++
	}
	return n
}

// allowAuto asks the observer whether the autoreply send of payload to jid may still go out.
func (g *Gate) allowAuto(jid string, payload draftPayload) bool {
	o := g.observe()
	return o == nil || o.AllowAutoSend(jid, payload.Grant != nil && payload.Grant.FollowUp)
}

// SetObserver registers the observer of the gate's sends, replacing any earlier one.
func (g *Gate) SetObserver(o Observer) {
	g.observer.Store(&o)
}

func (g *Gate) observe() Observer {
	if p := g.observer.Load(); p != nil {
		return *p
	}
	return nil
}

// DraftAutoReply is Draft for the autoreply mode: text only, to a chat JID, under
// AutoReplyAgent and outside the hourly and daily limits of the gate. The draft is
// confirmed only by ConfirmAutoReply.
func (g *Gate) DraftAutoReply(ctx context.Context, chatJID, text string, quoteMessageID *string, grant *store.AutoReplyGrant) (domain.SendDraft, error) {
	return g.draft(ctx, domain.DraftInput{To: chatJID, Text: &text, QuoteMessageID: quoteMessageID}, AutoReplyAgent, true, grant)
}

// ConfirmAutoReply confirms a draft of DraftAutoReply, without urgent or acknowledge: a
// draft with QUIET_HOURS or NEVER_CONTACTED answers CONFIRMATION_REQUIRED.
func (g *Gate) ConfirmAutoReply(ctx context.Context, token string) (string, int64, error) {
	return g.confirm(ctx, token, false, nil, AutoReplyAgent, map[string]any{"autoReply": true}, true)
}
