package send

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"

	"github.com/kelvynkrug/whats-bridge/internal/apperr"
	"github.com/kelvynkrug/whats-bridge/internal/config"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/logx"
	"github.com/kelvynkrug/whats-bridge/internal/media/outbound"
	"github.com/kelvynkrug/whats-bridge/internal/phone"
	"github.com/kelvynkrug/whats-bridge/internal/store"
	"github.com/kelvynkrug/whats-bridge/internal/whatsapp"
)

// The send gate: every send goes through Draft (preview plus an opaque token) and Confirm
// (single use of the token). It is the most sensitive part of the daemon; the security
// invariants are listed in docs/architecture.md (the send gate section).

const (
	largeTextThreshold = 1200
	ambiguityScoreGap  = 0.15
	oneHourMs          = int64(3_600_000)
	oneDayMs           = int64(86_400_000)
	// editWindowMs is how long WhatsApp accepts editing a sent message.
	editWindowMs = 15 * 60_000
	// deleteWindowMs is how long we delete for everyone. WhatsApp accepts a bit more; we
	// stay below it.
	deleteWindowMs = 2 * oneDayMs
	// newChatQuotaReserve is the share of WhatsApp's new-conversation quota kept in
	// reserve (at least 1).
	newChatQuotaReserve = 0.1
	// tokenBytes is the size of a confirm token before base64url.
	tokenBytes = 24
	// sendIDBytes is the size of a send id before base64url.
	sendIDBytes = 12
	// quotaTimeout bounds the WhatsApp new-chat quota query.
	quotaTimeout = 10 * time.Second
	// lookupTimeout bounds the lookup of a number never contacted. With quotaTimeout it must
	// stay under the 30 seconds an MCP client waits for a draft.
	lookupTimeout = 10 * time.Second
	// opTimeout bounds each network operation of a send (one bubble, one media, an edit).
	opTimeout = 60 * time.Second
)

// Quota states reported by Gate.QuotaState.
const (
	QuotaOK      = "ok"
	QuotaCapped  = "capped"
	QuotaBlocked = "blocked"
	QuotaUnknown = "unknown"
)

// Limit scopes reported in detail.scope of RATE_LIMITED.
const (
	ScopeHour          = "hour"
	ScopeDay           = "day"
	ScopeChat          = "chat"
	ScopeNewContacts   = "new_contacts"
	ScopeWhatsAppQuota = "whatsapp_quota"
)

// errShutdown is the cancellation cause of sends interrupted by Shutdown.
var errShutdown = errors.New("daemon shutting down")

// Connection is what the gate needs from the WhatsApp connection. *whatsapp.Conn
// implements it. Every network call receives its own context; the gate never passes a
// request context to a send that outlives the request.
type Connection interface {
	// BuildQuoted rebuilds the quote of a stored message, or nil when unknown.
	BuildQuoted(messageID string) (*whatsapp.QuoteRef, error)
	// ContextInfo builds the contextInfo of an outgoing message (quote and mentions).
	ContextInfo(quoted *whatsapp.QuoteRef, chatJID string, mentions []string) *waE2E.ContextInfo
	// SendText sends one text message, optionally quoting and mentioning, and returns its id.
	SendText(ctx context.Context, chatJID, text string, quoted *whatsapp.QuoteRef, mentions []string) (string, error)
	// SendMessage sends a message built elsewhere (media from outbound) and returns its id.
	SendMessage(ctx context.Context, chatJID string, msg *waE2E.Message) (string, error)
	// MarkOffline sends the unavailable presence again. Best effort.
	MarkOffline(ctx context.Context)
	// EditMessage edits the text of a message the user sent.
	EditMessage(ctx context.Context, chatJID, messageID, text string) error
	// DeleteMessage deletes for everyone a message the user sent.
	DeleteMessage(ctx context.Context, chatJID, messageID string) error
	// GetGroupParticipants refreshes (when stale) and returns a group's members.
	GetGroupParticipants(ctx context.Context, groupJID string, refresh bool, maxAge time.Duration) ([]domain.GroupParticipant, error)
	// NewChatQuota asks WhatsApp for the new-conversation quota; nil when the cycle ended.
	NewChatQuota(ctx context.Context) (*domain.NewChatQuota, error)
	// SetTyping shows or stops "typing" in a chat, going online first. Best effort.
	SetTyping(ctx context.Context, chatJID string, typing bool) error
	// CanonicalChat is the key a chat is stored under: a phone JID becomes its LID when
	// known, so one conversation never counts as two.
	CanonicalChat(ctx context.Context, jid string) string
	// OtherAddress is the other address WhatsApp knows for a person (the LID of a phone,
	// the phone of a LID), or "" when unknown.
	OtherAddress(ctx context.Context, jid string) string
	// LookupPhone asks WhatsApp whether a phone JID has an account.
	LookupPhone(ctx context.Context, phoneJID string) (domain.PhoneLookup, error)
	// React sends an emoji reaction to a message.
	React(ctx context.Context, chatJID, messageID, emoji string) error
	// LabelChat puts labels on a chat and takes others off, by label id, and returns what was
	// not like that yet.
	LabelChat(ctx context.Context, chatJID string, add, remove []string) (domain.LabelChange, error)
	// CreateLabels creates the labels the account does not have yet and returns them.
	CreateLabels(ctx context.Context, names []string) ([]domain.Label, error)
	// ForgetContact clears the names the session keeps for a person, given by all of their
	// addresses. It fails without a paired session.
	ForgetContact(ctx context.Context, addresses ...string) error
	// ReachoutBlocked reports whether WhatsApp restricts the account from starting
	// conversations, and until when (epoch ms, nil when open ended).
	ReachoutBlocked() (bool, *int64)
	// Profile reads the account's own name, about text and photo presence.
	Profile(ctx context.Context) (domain.ProfileSnapshot, error)
	// SetProfileName, SetProfileAbout and SetProfilePhoto change the account's profile.
	SetProfileName(ctx context.Context, name string) error
	SetProfileAbout(ctx context.Context, about string) error
	SetProfilePhoto(ctx context.Context, jpeg []byte) error
}

// MediaBuilder builds outgoing media messages. *outbound.Builder implements it.
type MediaBuilder interface {
	Build(ctx context.Context, path string, opts outbound.Options) (*outbound.Media, error)
}

// Auditor records audit events. *audit.Audit implements it; a failed Record is already
// logged by the auditor and never fails the gate operation.
type Auditor interface {
	Record(e domain.AuditEvent) error
}

// Deps are the gate dependencies.
type Deps struct {
	Conn   Connection
	Store  *store.Store
	Audit  Auditor
	Config *config.Config
	// Media builds media messages; nil makes media sends fail.
	Media MediaBuilder
	// Log may be nil (slog.Default).
	Log *slog.Logger
	// Blocklist may be nil: NewBlocklist(Config.BlocklistPath).
	Blocklist *Blocklist
	// Now may be nil (time.Now). Tests inject a clock.
	Now func() time.Time
}

// draftPayload is persisted in drafts.payload_json: everything Confirm needs to run the
// send without in-memory state. The JSON names are kept for compatibility with existing drafts.
type draftPayload struct {
	// Action is empty in drafts from older versions, which could only send.
	Action domain.DraftAction `json:"action,omitempty"`
	// TargetMessageID is the message an edit or delete changes; absent on sends.
	TargetMessageID *string              `json:"targetMessageId,omitempty"`
	ChatJID         string               `json:"chatJid"`
	Text            *string              `json:"text"`
	MediaPath       *string              `json:"mediaPath"`
	Caption         *string              `json:"caption"`
	QuoteMessageID  *string              `json:"quoteMessageId"`
	Bubbles         []string             `json:"bubbles"`
	Mentions        []ResolvedMention    `json:"mentions"`
	Warnings        []domain.SendWarning `json:"warnings"`
	EstimatedDelay  int64                `json:"estimatedDelayMs"`
	// AutoReply marks a draft of the autoreply mode: only ConfirmAutoReply confirms it.
	AutoReply bool `json:"autoReply,omitempty"`
	// Grant is recorded with the send of an autoreply draft, in the same transaction.
	Grant *store.AutoReplyGrant `json:"grant,omitempty"`
}

func (p draftPayload) action() domain.DraftAction {
	if p.Action == "" {
		return domain.ActionSend
	}
	return p.Action
}

func (p draftPayload) hasWarning(w domain.SendWarning) bool {
	return slices.Contains(p.Warnings, w)
}

// runningSend is a send whose goroutine is alive. Cancelling ctx interrupts the human
// delay immediately.
type runningSend struct {
	cancel context.CancelCauseFunc
	chat   string
	auto   bool
	// consultFor is the person a question to the owner is about, "" on any other send.
	consultFor string
}

// quotaCheck is the WhatsApp side of the first-contact limits, fetched before taking the
// gate mutex (it is a network call) and used inside it.
type quotaCheck struct {
	// fetched is false when the quota was not asked (not a first contact).
	fetched  bool
	quota    *domain.NewChatQuota
	reachout bool
}

// Gate is the two-step send gate. It is safe for concurrent use.
type Gate struct {
	conn      Connection
	store     *store.Store
	audit     Auditor
	cfg       *config.Config
	media     MediaBuilder
	log       *slog.Logger
	blocklist *Blocklist
	now       func() time.Time

	// mu serializes the critical sections of Draft (one active draft per chat, limits)
	// and Confirm (validation, token consumption and the sends row).
	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup

	// runMu protects running, the sends whose goroutine is alive.
	runMu   sync.Mutex
	running map[string]*runningSend

	// turn lets one send out at a time. lastChat and lastEnd, the last recipient and when
	// its send ended, belong to whoever holds the turn.
	turn     chan struct{}
	lastChat string
	lastEnd  time.Time

	// profileDrafts are the pending profile changes, by confirm token. Protected by mu.
	profileDrafts map[string]*profileDraft

	// quotaMu protects quotaState, the result of the last quota query.
	quotaMu    sync.Mutex
	quotaState string

	observer atomic.Pointer[Observer]
}

// NewGate builds the gate.
func NewGate(deps Deps) *Gate {
	g := &Gate{
		conn:       deps.Conn,
		store:      deps.Store,
		audit:      deps.Audit,
		cfg:        deps.Config,
		media:      deps.Media,
		log:        deps.Log,
		blocklist:  deps.Blocklist,
		now:        deps.Now,
		running:    map[string]*runningSend{},
		turn:       make(chan struct{}, 1),
		quotaState: QuotaUnknown,
	}
	if g.log == nil {
		g.log = slog.Default()
	}
	if g.blocklist == nil {
		g.blocklist = NewBlocklist(deps.Config.BlocklistPath)
		g.blocklist.OnInvalid = func(err error) {
			g.log.Error("blocklist.json is invalid and is being ignored: nobody in it is blocked", "error", err)
		}
	}
	if g.now == nil {
		g.now = time.Now
	}
	return g
}

// DraftIDFor is the id the dashboard uses for a draft: a hash of the confirm token
// (sha256, 16 hex). The token itself never leaves the gate: the id discards a draft
// (DiscardByID) and confirms a send (ConfirmByID), and is useless on the token routes.
func DraftIDFor(confirmToken string) string {
	sum := sha256.Sum256([]byte(confirmToken))
	return hex.EncodeToString(sum[:])[:16]
}

// NewChatQuotaExhausted reports whether WhatsApp's new-conversation quota ran out or
// reached the reserve: the gate stops before WhatsApp's limit, not after. CAPPED counts
// even without numbers.
func NewChatQuotaExhausted(q domain.NewChatQuota) bool {
	if q.Status != nil && *q.Status == "CAPPED" {
		return true
	}
	if q.Total == nil || q.Used == nil {
		return false
	}
	reserve := max(1, int(math.Ceil(float64(*q.Total)*newChatQuotaReserve)))
	return *q.Total-*q.Used <= reserve
}

// IsBlocked checks the blocklist (non-negotiable defaults plus blocklist.json) for every
// address of the person behind each jid: blocking either address of a person blocks both.
func (g *Gate) IsBlocked(ctx context.Context, jids ...string) (BlockResult, error) {
	addresses, err := g.addressesOf(ctx, jids...)
	if err != nil {
		return BlockResult{}, err
	}
	for _, addr := range addresses {
		if res := g.blocklist.IsBlocked(addr); res.Blocked {
			return res, nil
		}
	}
	return BlockResult{}, nil
}

// addressesOf returns each jid and the other addresses of the same person: the LID or phone
// WhatsApp maps it to, and the phone or LID recorded for it in contacts or in a group's
// member list.
func (g *Gate) addressesOf(ctx context.Context, jids ...string) ([]string, error) {
	var out []string
	for _, jid := range jids {
		for _, addr := range []string{jid, g.conn.CanonicalChat(ctx, jid), g.conn.OtherAddress(ctx, jid)} {
			others, err := g.store.EquivalentJIDs(addr)
			if err != nil {
				return nil, err
			}
			for _, a := range append([]string{addr}, others...) {
				if a != "" && !slices.Contains(out, a) {
					out = append(out, a)
				}
			}
		}
	}
	return out, nil
}

// QuotaState is the WhatsApp new-conversation quota as last seen: "blocked" when WhatsApp
// restricts the account from starting conversations, "capped" when the last query showed
// the quota exhausted, "ok" when it did not, and "unknown" before the first query or when
// the last one failed (the gate then relies on the local limits only).
func (g *Gate) QuotaState() string {
	if blocked, _ := g.conn.ReachoutBlocked(); blocked {
		return QuotaBlocked
	}
	g.quotaMu.Lock()
	defer g.quotaMu.Unlock()
	return g.quotaState
}

func (g *Gate) nowMs() int64 { return g.now().UnixMilli() }

func traceOf(ctx context.Context) string {
	if id := logx.TraceID(ctx); id != "" {
		return id
	}
	return logx.NewTraceID()
}

func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("random token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (g *Gate) record(e domain.AuditEvent) {
	// Audit logs its own failures with the trace id; the gate operation goes on.
	_ = g.audit.Record(e)
}

// fetchQuota asks WhatsApp for the new-chat quota and the reachout restriction. A failed
// query leaves the gate with the local limits only.
func (g *Gate) fetchQuota(ctx context.Context) quotaCheck {
	qc := quotaCheck{fetched: true}
	qc.reachout, _ = g.conn.ReachoutBlocked()
	qctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), quotaTimeout)
	defer cancel()
	q, err := g.conn.NewChatQuota(qctx)
	g.quotaMu.Lock()
	defer g.quotaMu.Unlock()
	switch {
	case err != nil:
		g.quotaState = QuotaUnknown
		g.log.WarnContext(ctx, "failed to fetch the WhatsApp new chat quota; using local limits only", "error", err)
	case q != nil && NewChatQuotaExhausted(*q):
		g.quotaState = QuotaCapped
		qc.quota = q
	default:
		g.quotaState = QuotaOK
		qc.quota = q
	}
	return qc
}

// exceededLimit checks the volume limits, at draft time and again at confirm time, and
// returns the first one exceeded, or nil. None of them guarantees anything against a ban:
// they only keep the patterns that draw attention out of the way (bursts, high volume,
// new conversations in a row). The per-chat interval only applies at confirm time: at
// draft time it would block the agent while the human reads. Call with g.mu held.
//
// A send of the autoreply mode (auto) skips the hourly and daily limits: that mode checks
// its own before drafting (ADR 0013). Everything else holds for it.
func (g *Gate) exceededLimit(jid string, firstContact bool, now int64, confirm, auto bool, qc quotaCheck) (*apperr.Error, error) {
	perHour, perDay, newPerDay := g.cfg.SendsPerHour, g.cfg.SendsPerDay, g.cfg.NewContactsPerDay
	if !auto {
		n, err := g.store.CountSendsSince(now - oneHourMs)
		if err != nil {
			return nil, err
		}
		if n >= perHour {
			return rateLimited(ScopeHour, fmt.Sprintf("limit of %d sends per hour reached", perHour), nil), nil
		}
		if n, err = g.store.CountSendsSince(now - oneDayMs); err != nil {
			return nil, err
		}
		if n >= perDay {
			return rateLimited(ScopeDay, fmt.Sprintf("limit of %d sends per day reached", perDay), nil), nil
		}
	}
	if minInterval := g.cfg.ChatMinInterval.Milliseconds(); confirm && minInterval > 0 {
		last, err := g.store.LastSendToChatAt(jid)
		if err != nil {
			return nil, err
		}
		if last != nil && now-*last < minInterval {
			retry := *last + minInterval - now
			msg := fmt.Sprintf("wait %ds to send again in this chat", int64(math.Ceil(float64(retry)/1000)))
			return rateLimited(ScopeChat, msg, &retry), nil
		}
	}
	if !firstContact {
		return nil, nil
	}
	n, err := g.store.CountFirstContactSendsSince(now - oneDayMs)
	if err != nil {
		return nil, err
	}
	if n >= newPerDay {
		msg := fmt.Sprintf("limit of %d new conversations per day reached", newPerDay)
		if newPerDay == 0 {
			msg = "starting new conversations is disabled (WA_NEW_CONTACTS_PER_DAY=0)"
		}
		return rateLimited(ScopeNewContacts, msg, nil), nil
	}
	if qc.reachout {
		return rateLimited(ScopeWhatsAppQuota, "WhatsApp is restricting new conversations for this account", nil), nil
	}
	if qc.quota != nil && NewChatQuotaExhausted(*qc.quota) {
		numbers := ""
		if qc.quota.Total != nil && qc.quota.Used != nil {
			numbers = fmt.Sprintf(" (%d of %d)", *qc.quota.Used, *qc.quota.Total)
		}
		return rateLimited(ScopeWhatsAppQuota, "WhatsApp is limiting new conversations for this account"+numbers, nil), nil
	}
	return nil, nil
}

func rateLimited(scope, message string, retryAfterMs *int64) *apperr.Error {
	detail := map[string]any{"scope": scope}
	if retryAfterMs != nil {
		detail["retryAfterMs"] = *retryAfterMs
	}
	return apperr.TooManyRequests("RATE_LIMITED", message).WithDetail(detail)
}

func blockedError(reason string) *apperr.Error {
	return apperr.Forbidden("BLOCKED", fmt.Sprintf("destination blocked (%s)", reason))
}

// resolvedTarget is the destination of a send draft.
type resolvedTarget struct {
	jid           string
	name          *string
	lastContactAt *int64
}

// canonicalizeTarget moves the target to the key its chat is stored under, so the quote
// check, the per chat interval and the pending draft rule see the same conversation for
// a phone JID and its LID. The last contact is the latest of both addresses.
func (g *Gate) canonicalizeTarget(ctx context.Context, t *resolvedTarget) error {
	canon := g.conn.CanonicalChat(ctx, t.jid)
	if canon == t.jid {
		return nil
	}
	last, err := g.store.LastContactAt(canon)
	if err != nil {
		return err
	}
	if last != nil && (t.lastContactAt == nil || *last > *t.lastContactAt) {
		t.lastContactAt = last
	}
	t.jid = canon
	return nil
}

// checkNumber asks WhatsApp about a number the account never talked to: one without an
// account is refused, instead of a send that never arrives. WhatsApp may know the person
// under another number (Brazilian numbers with or without the ninth digit), so t is moved
// to that address. It returns the phone JID in use. A failed lookup does not stop the
// draft, which still carries the NEVER_CONTACTED warning.
func (g *Gate) checkNumber(ctx context.Context, t *resolvedTarget) (string, error) {
	phoneJID := t.jid
	lctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	found, err := g.conn.LookupPhone(lctx, phoneJID)
	cancel()
	// The caller gave up: a draft created now would lock the chat with a token nobody has.
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		g.log.WarnContext(ctx, "failed to check whether a number is on WhatsApp", "error", err)
		return phoneJID, nil
	}
	if !found.Registered {
		return "", apperr.NotFound("NOT_ON_WHATSAPP", "this number does not have a WhatsApp account; check it with the human")
	}
	if found.JID != "" && found.JID != phoneJID {
		phoneJID = found.JID
		if t.lastContactAt, err = g.store.LastContactAt(phoneJID); err != nil {
			return "", err
		}
		t.jid = phoneJID
	}
	if err := g.canonicalizeTarget(ctx, t); err != nil {
		return "", err
	}
	if t.jid != phoneJID {
		// The lookup just taught the LID: without this link every preview of the draft would
		// show the LID instead of the number.
		return phoneJID, g.store.UpsertContact(domain.ContactRecord{JID: t.jid, PhoneJID: domain.Ptr(phoneJID)})
	}
	return phoneJID, nil
}

// resolveTarget resolves "to" (a literal JID or a contact query), never picking on its
// own when the query is ambiguous.
func (g *Gate) resolveTarget(to string) (resolvedTarget, error) {
	if strings.Contains(to, "@") {
		jid, err := normalizeTargetJID(to)
		if err != nil {
			return resolvedTarget{}, err
		}
		last, err := g.store.LastContactAt(jid)
		if err != nil {
			return resolvedTarget{}, err
		}
		return resolvedTarget{jid: jid, lastContactAt: last}, nil
	}
	matches, err := g.store.ResolveContact(to)
	if err != nil {
		return resolvedTarget{}, err
	}
	if len(matches) == 0 {
		return resolvedTarget{}, apperr.NotFound("NOT_FOUND", fmt.Sprintf("no contact found for %q", to))
	}
	best := matches[0]
	if len(matches) > 1 && best.Score-matches[1].Score < ambiguityScoreGap {
		return resolvedTarget{}, apperr.Conflict("AMBIGUOUS_CONTACT",
			"more than one contact matches the query; we do not pick for you").
			WithDetail(map[string]any{"candidates": matches})
	}
	return resolvedTarget{jid: best.JID, name: best.Name, lastContactAt: best.LastContactAt}, nil
}

// normalizeTargetJID parses a literal "to" JID and returns it without a device suffix.
// A JID addressing one device ("user:3@server") or agent is refused: a send goes to a
// person or group, and the suffixed forms would also slip past the blocklist.
func normalizeTargetJID(to string) (string, error) {
	parsed, err := types.ParseJID(strings.TrimSpace(to))
	if err != nil || strings.Count(to, "@") != 1 || parsed.User == "" || parsed.Server == "" {
		return "", apperr.BadRequest("VALIDATION", fmt.Sprintf("%q is not a valid JID", to))
	}
	if parsed.Device != 0 || parsed.RawAgent != 0 {
		return "", apperr.BadRequest("VALIDATION",
			fmt.Sprintf("%q addresses a single device; use the JID without the device suffix", to))
	}
	return parsed.ToNonAD().String(), nil
}

// resolveMentions resolves each requested mention into a member of the target group.
//
// Checking membership is a security requirement, not a convenience: a message's
// mentionedJid is visible to every participant, so mentioning someone outside the group
// leaks that person's number to the whole group, the same leak QUOTE_WRONG_CHAT blocks.
func (g *Gate) resolveMentions(ctx context.Context, chatJID string, requested []string) ([]ResolvedMention, error) {
	if !strings.HasSuffix(chatJID, "@g.us") {
		return nil, apperr.BadRequest("MENTION_NOT_GROUP_CHAT",
			"mentions only make sense in groups: in a private chat they notify nobody and expose the mentioned number")
	}
	participants, err := g.conn.GetGroupParticipants(ctx, chatJID, false, 0)
	if err != nil {
		g.log.WarnContext(ctx, "failed to fetch group participants", "chatJid", chatJID, "error", err)
	}
	if len(participants) == 0 {
		return nil, apperr.Unavailable("GROUP_NOT_SYNCED",
			"could not get the member list of this group; try again in a few moments")
	}

	resolved := []ResolvedMention{}
	seen := map[string]bool{}
	for _, raw := range requested {
		query := strings.TrimSpace(raw)
		if query == "" {
			continue
		}
		matches, err := g.store.ResolveGroupParticipant(chatJID, query)
		if err != nil {
			return nil, err
		}
		if len(matches) == 0 {
			// Whoever never spoke in the group has no known name, only a number. The total
			// tells the human the list exists, but is anonymous.
			return nil, apperr.NotFound("MENTION_NOT_IN_GROUP",
				fmt.Sprintf("%q was not found among the members of this group", query)).
				WithDetail(map[string]any{"groupMembers": len(participants)})
		}
		best := matches[0]
		if len(matches) > 1 && best.Score-matches[1].Score < ambiguityScoreGap {
			return nil, apperr.Conflict("MENTION_AMBIGUOUS",
				fmt.Sprintf("more than one group member matches %q; we do not pick for you", query)).
				WithDetail(map[string]any{"candidates": matches[:min(8, len(matches))]})
		}
		if seen[best.JID] {
			continue
		}
		seen[best.JID] = true
		jids := []string{best.JID}
		if best.PhoneJID != nil && *best.PhoneJID != best.JID {
			jids = append(jids, *best.PhoneJID)
		}
		resolved = append(resolved, ResolvedMention{
			JID:          best.JID,
			PhoneJID:     best.PhoneJID,
			Name:         best.Name,
			MaskedNumber: best.MaskedNumber,
			Query:        query,
			Placeholder:  PlaceholderFor(best.JID),
			MentionJIDs:  jids,
		})
	}
	return resolved, nil
}

// resolveMediaPath validates a mediaPath and returns it absolute with symlinks resolved,
// the form the preview shows and the send uses. It must be absolute (the daemon runs with
// the state folder as its working directory, so a relative path would reach the token and
// session.db), must not point inside the state folder outside media/, must be a regular
// readable file and must fit outbound.MaxSendBytes.
func (g *Gate) resolveMediaPath(mediaPath string) (string, error) {
	if !filepath.IsAbs(mediaPath) {
		return "", apperr.BadRequest("VALIDATION", fmt.Sprintf("mediaPath must be an absolute path: %s", mediaPath))
	}
	notFound := apperr.NotFound("MEDIA_NOT_FOUND", fmt.Sprintf("media file not found or unreadable: %s", mediaPath))
	resolved, err := filepath.EvalSymlinks(mediaPath)
	if err != nil {
		return "", notFound
	}
	if g.cfg.Home != "" && isInside(resolved, realPath(g.cfg.Home)) &&
		(g.cfg.MediaDir == "" || !isInside(resolved, realPath(g.cfg.MediaDir))) {
		return "", errMediaPathForbidden()
	}
	for _, root := range pseudoFileRoots {
		if isInside(resolved, root) {
			return "", apperr.BadRequest("MEDIA_PATH_FORBIDDEN",
				fmt.Sprintf("mediaPath points into %s, which is not a place for files to send", root))
		}
	}
	// The file is checked open: the path alone can name a state file in ways the prefix
	// test misses (different letter case on a case-insensitive disk, a hardlink).
	f, err := os.Open(resolved)
	if err != nil {
		return "", notFound
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", notFound
	}
	if err := g.guardStateFile(info); err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", apperr.BadRequest("VALIDATION", fmt.Sprintf("mediaPath is not a regular file: %s", mediaPath))
	}
	if info.Size() > outbound.MaxSendBytes {
		return "", apperr.BadRequest("VALIDATION", fmt.Sprintf("media file is %d MB; the limit is %d MB",
			info.Size()>>20, outbound.MaxSendBytes>>20))
	}
	return resolved, nil
}

// pseudoFileRoots are kernel file systems: their entries expose descriptors, memory and
// the environment of the daemon itself (/dev/fd/N, /proc/self/environ).
var pseudoFileRoots = []string{"/dev", "/proc", "/sys"}

func errMediaPathForbidden() error {
	return apperr.BadRequest("MEDIA_PATH_FORBIDDEN",
		"mediaPath points inside the daemon state folder; only its media/ folder can be sent")
}

// guardStateFile refuses a file that is, by identity (device and inode), one of the files
// of the state folder outside media/ or the shared .env: the token, session.db, wa.db,
// the logs. Identity sees through whatever path led to the file.
func (g *Gate) guardStateFile(info os.FileInfo) error {
	if g.cfg.Home == "" {
		return nil
	}
	if shared, err := os.Stat(config.GlobalEnvFile()); err == nil && os.SameFile(info, shared) {
		return errMediaPathForbidden()
	}
	home, media := realPath(g.cfg.Home), ""
	if g.cfg.MediaDir != "" {
		media = realPath(g.cfg.MediaDir)
	}
	forbidden := false
	_ = filepath.WalkDir(home, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if media != "" && p == media {
				return filepath.SkipDir
			}
			return nil
		}
		if other, err := d.Info(); err == nil && os.SameFile(info, other) {
			forbidden = true
			return filepath.SkipAll
		}
		return nil
	})
	if forbidden {
		return errMediaPathForbidden()
	}
	return nil
}

// realPath resolves the symlinks of a directory, so it compares with a resolved file
// path (on macOS /var is /private/var). A path that cannot be resolved is only cleaned.
func realPath(dir string) string {
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		return r
	}
	return filepath.Clean(dir)
}

// isInside reports whether target is root or lies under it.
func isInside(target, root string) bool {
	rel, err := filepath.Rel(root, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// assertNoPendingDraft enforces one active draft per chat. The error carries the draft's
// opaque id, never its confirm token: the token belongs to whoever created the draft.
// Call with g.mu held.
func (g *Gate) assertNoPendingDraft(jid string, now int64) error {
	// Marks what already expired as expired, so the database and the dashboard reflect
	// reality. The actual guard is the expiry filter of ActiveDraftForChat.
	if _, err := g.store.ExpireDrafts(now); err != nil {
		return err
	}
	pending, err := g.store.ActiveDraftForChat(jid)
	if err != nil {
		return err
	}
	if pending != nil {
		return apperr.Conflict("DRAFT_ALREADY_PENDING", "there is already a pending draft for this chat").
			WithDetail(map[string]any{"draftId": DraftIDFor(pending.ConfirmToken)})
	}
	return nil
}

// draftSlot runs the locked part of a send draft: one active draft per chat and the
// volume limits.
func (g *Gate) draftSlot(jid string, firstContact, auto bool, now int64, qc quotaCheck) error {
	if err := g.assertNoPendingDraft(jid, now); err != nil {
		return err
	}
	limit, err := g.exceededLimit(jid, firstContact, now, false, auto, qc)
	if err != nil {
		return err
	}
	if limit != nil {
		return limit
	}
	return nil
}

func (g *Gate) auditBlocked(traceID, agent, jid string, now int64, detail map[string]any) {
	g.record(domain.AuditEvent{
		TS: now, TraceID: traceID, Agent: agent, Action: domain.AuditSendBlocked,
		ChatJID: domain.Ptr(jid), Outcome: domain.CallDenied, Detail: detail,
	})
}

// Draft creates a send draft: it resolves the destination, checks the blocklist and the
// limits and builds the preview the human approves. Nothing is sent.
func (g *Gate) Draft(ctx context.Context, in domain.DraftInput, agent string) (domain.SendDraft, error) {
	return g.draft(ctx, in, agent, false, nil)
}

func (g *Gate) draft(ctx context.Context, in domain.DraftInput, agent string, auto bool, grant *store.AutoReplyGrant) (domain.SendDraft, error) {
	traceID := traceOf(ctx)
	now := g.nowMs()

	if strings.TrimSpace(in.To) == "" {
		return domain.SendDraft{}, apperr.BadRequest("VALIDATION", `"to" is required`)
	}
	if (in.Text == nil || strings.TrimSpace(*in.Text) == "") && (in.MediaPath == nil || *in.MediaPath == "") {
		return domain.SendDraft{}, apperr.BadRequest("VALIDATION", `a draft needs "text" and/or "mediaPath"`)
	}

	target, err := g.resolveTarget(in.To)
	if err != nil {
		return domain.SendDraft{}, err
	}
	requested := target.jid
	if err := g.canonicalizeTarget(ctx, &target); err != nil {
		return domain.SendDraft{}, err
	}
	jid := target.jid

	block, err := g.IsBlocked(ctx, requested, jid)
	if err != nil {
		return domain.SendDraft{}, err
	}
	if block.Blocked {
		g.auditBlocked(traceID, agent, jid, now, map[string]any{"reason": block.Reason, "stage": "draft"})
		return domain.SendDraft{}, blockedError(block.Reason)
	}

	var mediaPath *string
	if in.MediaPath != nil && *in.MediaPath != "" {
		resolved, err := g.resolveMediaPath(*in.MediaPath)
		if err != nil {
			return domain.SendDraft{}, err
		}
		mediaPath = &resolved
	}

	firstContact := target.lastContactAt == nil
	var qc quotaCheck
	if firstContact {
		qc = g.fetchQuota(ctx)
	}

	// First pass of the locked checks, so a chat with a pending draft or an exceeded limit
	// fails before the quote and mention checks (and their network call).
	// The checks run again, under the same lock as the insert, right before inserting.
	g.mu.Lock()
	err = g.draftSlot(jid, firstContact, auto, now, qc)
	g.mu.Unlock()
	if err != nil {
		return domain.SendDraft{}, err
	}

	if firstContact && !auto && strings.HasSuffix(jid, "@"+types.DefaultUserServer) {
		phoneJID, err := g.checkNumber(ctx, &target)
		if err != nil {
			return domain.SendDraft{}, err
		}
		jid = target.jid
		firstContact = target.lastContactAt == nil
		if block, err = g.IsBlocked(ctx, phoneJID, jid); err != nil {
			return domain.SendDraft{}, err
		}
		if block.Blocked {
			g.auditBlocked(traceID, agent, jid, now, map[string]any{"reason": block.Reason, "stage": "draft"})
			return domain.SendDraft{}, blockedError(block.Reason)
		}
	}

	// The quote is checked BEFORE building the draft: quoting a message from ANOTHER chat
	// would leak its content to this one, and quoting a missing id would send without the
	// quote the human approved. Both silently.
	var quoted *domain.QuotedPreview
	if in.QuoteMessageID != nil && *in.QuoteMessageID != "" {
		msg, err := g.store.GetMessage(*in.QuoteMessageID)
		if err != nil {
			return domain.SendDraft{}, err
		}
		if msg == nil {
			return domain.SendDraft{}, apperr.NotFound("QUOTE_NOT_FOUND",
				fmt.Sprintf("quoted message %q not found", *in.QuoteMessageID))
		}
		if msg.ChatJID != jid {
			return domain.SendDraft{}, apperr.Conflict("QUOTE_WRONG_CHAT",
				"the quoted message belongs to another chat; quoting it here would leak its content")
		}
		sender := msg.SenderName
		if msg.FromMe {
			sender = domain.Ptr("you")
		}
		quoted = &domain.QuotedPreview{MessageID: msg.ID, SenderName: sender, Text: msg.Text}
	}

	// Mentions are resolved BEFORE the final text: they change it (the @<digits>
	// placeholder is injected) and the preview must show exactly what goes out.
	mentions := []ResolvedMention{}
	if len(in.Mentions) > 0 {
		if mentions, err = g.resolveMentions(ctx, jid, in.Mentions); err != nil {
			return domain.SendDraft{}, err
		}
	}

	text, caption := in.Text, in.Caption
	if len(mentions) > 0 {
		if text != nil {
			text = domain.Ptr(ApplyMentionPlaceholders(*text, mentions))
		} else {
			c := ""
			if caption != nil {
				c = *caption
			}
			caption = domain.Ptr(ApplyMentionPlaceholders(c, mentions))
		}
	}

	bubbles := []string{}
	if text != nil && *text != "" {
		bubbles = SplitBubbles(*text)
	}
	plan := CompressPlan(PlanDelay(bubbles), g.cfg.SendMaxDelay.Milliseconds())

	warnings := []domain.SendWarning{}
	if firstContact {
		warnings = append(warnings, domain.WarnNeverContacted)
	}
	if g.cfg.QuietHours.Contains(time.UnixMilli(now)) {
		warnings = append(warnings, domain.WarnQuietHours)
	}
	if strings.HasSuffix(jid, "@g.us") {
		warnings = append(warnings, domain.WarnGroupChat)
	}
	if text != nil && jsLen(*text) > largeTextThreshold {
		warnings = append(warnings, domain.WarnLargeText)
	}

	token, err := randomToken(tokenBytes)
	if err != nil {
		return domain.SendDraft{}, err
	}
	expiresAt := now + g.cfg.DraftTTL.Milliseconds()
	payload := draftPayload{
		ChatJID:        jid,
		Text:           text,
		MediaPath:      mediaPath,
		Caption:        caption,
		QuoteMessageID: nonEmpty(in.QuoteMessageID),
		Bubbles:        bubbles,
		Mentions:       mentions,
		Warnings:       warnings,
		EstimatedDelay: plan.TotalMs,
		AutoReply:      auto,
		Grant:          grant,
	}
	if err := g.insertDraft(token, jid, payload, agent, traceID, now, expiresAt, func() error {
		return g.draftSlot(jid, firstContact, auto, now, qc)
	}); err != nil {
		return domain.SendDraft{}, err
	}

	detail := map[string]any{"draftId": DraftIDFor(token), "warnings": warnings, "bubbles": len(bubbles)}
	if auto {
		detail["autoReply"] = true
	}
	if len(mentions) > 0 {
		jids := make([]string, len(mentions))
		for i, m := range mentions {
			jids[i] = m.JID
		}
		detail["mentions"] = jids
	}
	g.record(domain.AuditEvent{
		TS: now, TraceID: traceID, Agent: agent, Action: domain.AuditDraftCreated,
		ChatJID: domain.Ptr(jid), Outcome: domain.CallOK, Detail: detail,
	})

	previews := make([]domain.MentionPreview, len(mentions))
	for i, m := range mentions {
		previews[i] = domain.MentionPreview{JID: m.JID, Name: m.Name, MaskedNumber: m.MaskedNumber, Placeholder: m.Placeholder}
	}
	masked, err := g.maskedNumber(jid)
	if err != nil {
		return domain.SendDraft{}, err
	}
	return domain.SendDraft{
		ConfirmToken:     token,
		Action:           domain.ActionSend,
		ChatJID:          jid,
		ResolvedName:     target.name,
		MaskedNumber:     masked,
		LastContactAt:    target.lastContactAt,
		NeverContacted:   firstContact,
		Bubbles:          bubbles,
		MediaPath:        mediaPath,
		QuotedPreview:    quoted,
		MentionsPreview:  previews,
		EstimatedDelayMs: plan.TotalMs,
		Warnings:         warnings,
		ExpiresAt:        expiresAt,
	}, nil
}

func nonEmpty(s *string) *string {
	if s == nil || *s == "" {
		return nil
	}
	return s
}

func (g *Gate) maskedNumber(jid string) (string, error) {
	p, err := g.store.PhoneFor(jid)
	if err != nil {
		return "", err
	}
	return phone.Mask(p), nil
}

// insertDraft runs check and inserts the draft under the gate mutex, so two drafts for
// the same chat never both pass the one-draft-per-chat check.
func (g *Gate) insertDraft(token, jid string, payload draftPayload, agent, traceID string, now, expiresAt int64, check func() error) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := check(); err != nil {
		return err
	}
	return g.store.InsertDraft(store.DraftRecord{
		ConfirmToken: token,
		ChatJID:      jid,
		PayloadJSON:  string(raw),
		Agent:        domain.Ptr(agent),
		TraceID:      domain.Ptr(traceID),
		CreatedAt:    now,
		ExpiresAt:    expiresAt,
		Status:       store.DraftPending,
	})
}

// pendingPayload returns the payload of a draft still pending and valid, without
// consuming the token. DRAFT_NOT_FOUND for a missing, used, discarded or expired token.
func (g *Gate) pendingPayload(token, agent, traceID string, now int64) (draftPayload, error) {
	d, err := g.store.GetDraft(token)
	if err != nil {
		return draftPayload{}, err
	}
	if d == nil {
		return draftPayload{}, apperr.NotFound("DRAFT_NOT_FOUND", "confirmation token not found")
	}
	if d.Status != store.DraftPending {
		return draftPayload{}, apperr.NotFound("DRAFT_NOT_FOUND", fmt.Sprintf("confirmation token already %s", d.Status))
	}
	if d.ExpiresAt <= now {
		g.record(domain.AuditEvent{
			TS: now, TraceID: traceID, Agent: agent, Action: domain.AuditDraftExpired,
			ChatJID: domain.Ptr(d.ChatJID), Outcome: domain.CallDenied,
			Detail: map[string]any{"draftId": DraftIDFor(token)},
		})
		return draftPayload{}, apperr.NotFound("DRAFT_NOT_FOUND", "confirmation token expired")
	}
	var p draftPayload
	if err := json.Unmarshal([]byte(d.PayloadJSON), &p); err != nil {
		return draftPayload{}, fmt.Errorf("draft payload: %w", err)
	}
	return p, nil
}

var actionNames = map[domain.DraftAction]string{
	domain.ActionSend:   "send",
	domain.ActionEdit:   "edit",
	domain.ActionDelete: "delete",
}

// assertDraftAction refuses a draft confirmed through another action's path (an edit on
// /send/confirm would send the edited text as a new message).
func assertDraftAction(p draftPayload, expected domain.DraftAction) error {
	action := p.action()
	if action == expected {
		return nil
	}
	return apperr.Conflict("WRONG_DRAFT_ACTION",
		fmt.Sprintf("this draft is a %s, not a %s; confirm it with the %s tool",
			actionNames[action], actionNames[expected], actionNames[action])).
		WithDetail(map[string]any{"action": action})
}

// assertNotBlocked checks the blocklist again at confirm time: the file may have changed
// since the draft.
func (g *Gate) assertNotBlocked(ctx context.Context, jid, agent, traceID string, now int64) error {
	block, err := g.IsBlocked(ctx, jid)
	if err != nil {
		return err
	}
	if !block.Blocked {
		return nil
	}
	g.auditBlocked(traceID, agent, jid, now, map[string]any{"reason": block.Reason, "stage": "confirm"})
	return blockedError(block.Reason)
}

// CheckNotBlocked refuses, with the BLOCKED error and an audit record, an action aimed at
// a blocked chat that does not go through a draft (a reaction).
func (g *Gate) CheckNotBlocked(ctx context.Context, jid, agent, stage string) error {
	block, err := g.IsBlocked(ctx, jid)
	if err != nil {
		return err
	}
	if !block.Blocked {
		return nil
	}
	g.auditBlocked(traceOf(ctx), agent, jid, g.now().UnixMilli(), map[string]any{"reason": block.Reason, "stage": stage})
	return blockedError(block.Reason)
}

// Confirm consumes the confirm token atomically (once), checks the blocklist, the
// pending confirmations and the limits again, and starts the send in the background. It
// returns right away: the human delay never blocks the response. ctx is the request
// context; the send runs on its own context, cancelable by Cancel and Shutdown.
func (g *Gate) Confirm(ctx context.Context, token string, urgent bool, acknowledge []string, agent string) (string, int64, error) {
	return g.confirm(ctx, token, urgent, acknowledge, agent, nil, false)
}

// confirm is Confirm; approval is added to the detail of the audit event. auto is true
// only for ConfirmAutoReply, and a draft of the autoreply mode confirms only that way.
func (g *Gate) confirm(ctx context.Context, token string, urgent bool, acknowledge []string, agent string, approval map[string]any, auto bool) (string, int64, error) {
	traceID := traceOf(ctx)

	// The quota query is a network call: it runs before the mutex, only for first
	// contacts, and its result is used inside.
	var qc quotaCheck
	if d, err := g.store.GetDraft(token); err == nil && d != nil && d.Status == store.DraftPending {
		var p draftPayload
		if json.Unmarshal([]byte(d.PayloadJSON), &p) == nil && p.action() == domain.ActionSend &&
			p.hasWarning(domain.WarnNeverContacted) {
			qc = g.fetchQuota(ctx)
		}
	}

	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return "", 0, apperr.Unavailable("SHUTTING_DOWN", "the daemon is shutting down; try again after it restarts")
	}
	now := g.nowMs()

	// Every check runs BEFORE consuming the token. If consumption came first, a confirm
	// without the required acknowledge/urgent would burn the draft: the agent gets
	// CONFIRMATION_REQUIRED, retries with the right field and gets "already consumed",
	// having to redo the draft and show everything to the human again.
	payload, err := g.pendingPayload(token, agent, traceID, now)
	if err != nil {
		return "", 0, err
	}
	if err := assertDraftAction(payload, domain.ActionSend); err != nil {
		return "", 0, err
	}
	if payload.AutoReply != auto {
		return "", 0, apperr.NotFound("DRAFT_NOT_FOUND", "confirmation token not found")
	}
	jid := payload.ChatJID
	if err := g.assertNotBlocked(ctx, jid, agent, traceID, now); err != nil {
		return "", 0, err
	}

	missing := []string{}
	if payload.hasWarning(domain.WarnNeverContacted) && !slices.Contains(acknowledge, string(domain.WarnNeverContacted)) {
		missing = append(missing, "acknowledge:NEVER_CONTACTED")
	}
	if payload.hasWarning(domain.WarnQuietHours) && !urgent {
		missing = append(missing, "urgent")
	}
	if len(missing) > 0 {
		return "", 0, apperr.New("CONFIRMATION_REQUIRED", http.StatusPreconditionRequired, "additional confirmation required").
			WithDetail(map[string]any{"missing": missing})
	}

	if payload.MediaPath != nil {
		if _, err := g.resolveMediaPath(*payload.MediaPath); err != nil {
			return "", 0, err
		}
	}

	// Limits HERE too, not only at draft time. Rows of sends are only born at confirm, so
	// checking only the draft is leaky: N drafts in N chats while the counter is zero, then
	// confirm them all. The confirm is where the message really goes out, so it is where
	// the limit has to hold. The mutex makes the count and the insert below atomic.
	firstContact := payload.hasWarning(domain.WarnNeverContacted)
	limit, err := g.exceededLimit(jid, firstContact, now, true, auto, qc)
	if err != nil {
		return "", 0, err
	}
	if limit != nil {
		g.auditBlocked(traceID, agent, jid, now, map[string]any{
			"reason": "RATE_LIMITED", "scope": limit.Detail.(map[string]any)["scope"], "stage": "confirm",
		})
		return "", 0, limit
	}

	sendID, err := randomToken(sendIDBytes)
	if err != nil {
		return "", 0, err
	}
	// Atomic consumption: UPDATE ... WHERE status='pending' AND expires_at > now inside
	// the store, in the same transaction as the sends row. This is what guarantees single
	// use; the read above only validates without burning the token.
	var grants []store.AutoReplyGrant
	if auto && payload.Grant != nil {
		grants = append(grants, *payload.Grant)
	}
	row, err := g.store.ConsumeDraftAndInsertSend(token, now, store.SendRecord{
		SendID:         sendID,
		ChatJID:        jid,
		Agent:          domain.Ptr(agent),
		TraceID:        domain.Ptr(traceID),
		StartedAt:      now,
		Stage:          string(domain.StageQueued),
		BubblesTotal:   domain.Ptr(len(payload.Bubbles)),
		BubblesSent:    domain.Ptr(0),
		MessageIDsJSON: domain.Ptr("[]"),
		FirstContact:   firstContact,
		AutoReply:      auto,
	}, grants...)
	if errors.Is(err, store.ErrApprovalSpent) {
		return "", 0, apperr.Conflict("AUTOREPLY_APPROVAL_USED",
			"this /admin message of the owner already released a reply, or its consultation is already answered")
	}
	if err != nil {
		return "", 0, err
	}
	if row == nil {
		return "", 0, apperr.NotFound("DRAFT_NOT_FOUND", "confirmation token already used by another call")
	}

	sendCtx, cancel := context.WithCancelCause(logx.WithTraceID(context.Background(), traceID))
	running := &runningSend{cancel: cancel, chat: jid, auto: auto}
	if payload.Grant != nil {
		running.consultFor = payload.Grant.ConsultFor
	}
	g.runMu.Lock()
	g.running[sendID] = running
	g.runMu.Unlock()

	detail := map[string]any{"sendId": sendID}
	maps.Copy(detail, approval)
	g.record(domain.AuditEvent{
		TS: now, TraceID: traceID, Agent: agent, Action: domain.AuditSendConfirmed,
		ChatJID: domain.Ptr(jid), Outcome: domain.CallOK, Detail: detail,
	})

	// The wait group is incremented under g.mu, which Shutdown also takes before waiting,
	// so no send starts after Shutdown began waiting.
	g.wg.Add(1)
	go g.runSend(sendCtx, sendID, jid, payload, agent, traceID)

	return sendID, payload.EstimatedDelay, nil
}
