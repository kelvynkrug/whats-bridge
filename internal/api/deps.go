package api

import (
	"context"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/media"
	"github.com/kelvynkrug/whats-bridge/internal/status"
	"github.com/kelvynkrug/whats-bridge/internal/store"
)

// Store is the part of the store the API reads and writes.
type Store interface {
	ListChats(limit int, onlyUnread bool) ([]domain.ChatSummary, error)
	ResolveContact(query string) ([]domain.ContactMatch, error)
	SetAlias(alias, jid string) error
	ListGroupMembers(groupJID string) ([]domain.GroupMember, error)
	ListMessages(chatJID string, limit int, since *int64) ([]domain.StoredMessage, error)
	SearchMessages(opts store.SearchMessagesOptions) ([]domain.SearchHit, error)
	GetMessage(id string) (*domain.StoredMessage, error)
	Labels() (domain.Labels, error)
}

// WhatsApp is the part of the WhatsApp connection the API uses.
type WhatsApp interface {
	SessionState() domain.SessionState
	ForcePair(ctx context.Context) error
	// PairCode returns the code that links the device when typed on the phone. phone has
	// only digits.
	PairCode(ctx context.Context, phone string) (string, error)
	GetGroupParticipants(ctx context.Context, groupJID string, refresh bool, maxAge time.Duration) ([]domain.GroupParticipant, error)
	MarkRead(ctx context.Context, chatJID string) error
	React(ctx context.Context, chatJID, messageID, emoji string) error
	// FetchHistory asks the phone for older messages of a chat and waits for them.
	FetchHistory(ctx context.Context, chatJID string, count int) (domain.HistoryFetch, error)
	// ContactProfile reads the business profile and the photo of a known chat or contact.
	ContactProfile(ctx context.Context, jid string) (domain.ContactProfile, error)
	// OrganizeChat archives, pins or mutes a chat, or undoes it, and returns the canonical
	// chat. A nil mutedUntil mutes for good.
	OrganizeChat(ctx context.Context, chatJID string, action domain.ChatAction, mutedUntil *time.Time) (string, error)
	// LabelChat puts labels on a chat and takes others off, by label id, and returns what was
	// not like that yet.
	LabelChat(ctx context.Context, chatJID string, add, remove []string) (domain.LabelChange, error)
}

// MediaProcessor materializes media on demand. Nil options mean the processor's defaults.
type MediaProcessor interface {
	Materialize(ctx context.Context, messageID string, opts media.MaterializeOptions) (domain.MediaArtifact, error)
}

// Gate is the two-step send gate. The trace id travels in ctx (logx.TraceID). Confirm
// returns as soon as the send is queued; ctx is the request context and ends with the
// response, so the gate must not run the send on it.
type Gate interface {
	Draft(ctx context.Context, input domain.DraftInput, agent string) (domain.SendDraft, error)
	Confirm(ctx context.Context, token string, urgent bool, acknowledge []string, agent string) (sendID string, etaMs int64, err error)
	DraftEdit(ctx context.Context, messageID, text, agent string) (domain.SendDraft, error)
	DraftDelete(ctx context.Context, messageID, agent string) (domain.SendDraft, error)
	ConfirmChange(ctx context.Context, token string, action domain.DraftAction, agent string) (domain.MessageChangeDone, error)
	Discard(ctx context.Context, token, agent string) (bool, error)
	DiscardByID(ctx context.Context, id, agent string) (bool, error)
	// ConfirmByID confirms a send draft by its dashboard id, with the checks of Confirm.
	ConfirmByID(ctx context.Context, id string, urgent bool, acknowledge []string, agent string) (sendID string, etaMs int64, err error)
	Cancel(ctx context.Context, sendID string) (cancelled bool, stage string, err error)
	// DraftProfile and ConfirmProfile change the account's own name, about text or photo
	// behind the same two steps as a send.
	DraftProfile(ctx context.Context, in domain.ProfileChangeInput, agent string) (domain.ProfileDraft, error)
	ConfirmProfile(ctx context.Context, token, agent string) (domain.ProfileChangeDone, error)
	// ForgetChat deletes the stored conversation with a person. WhatsApp keeps its own.
	ForgetChat(ctx context.Context, chatJID, agent string) (domain.ForgottenChat, error)
	Snapshot(ctx context.Context) (domain.GateSnapshot, error)
	// CheckNotBlocked returns the BLOCKED error when jid is on the blocklist.
	CheckNotBlocked(ctx context.Context, jid, agent, stage string) error
}

// Metrics records calls and builds the dashboard aggregates. RecordCall must be cheap
// and never fail the request.
type Metrics interface {
	RecordCall(c domain.CallRecord)
	Summary(windowMs int64) (domain.MetricsSummary, error)
	RecentCalls(limit int) ([]domain.CallRecord, error)
	RecentErrorCalls(windowMs int64, limit int) ([]domain.CallRecord, error)
}

// Audit is the append-only audit log. A failed Record is logged and never fails the request.
type Audit interface {
	Record(e domain.AuditEvent) error
	Recent(limit int) ([]domain.AuditEvent, error)
}

// StatusSource builds GET /status.
type StatusSource interface {
	Snapshot(ctx context.Context) (status.Snapshot, error)
}

// InstanceLister builds GET /instances.
type InstanceLister interface {
	List(ctx context.Context) []status.InstanceView
}
