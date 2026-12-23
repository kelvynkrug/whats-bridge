// Package domain holds the data types of the HTTP contract, shared by the store, the send
// gate, the API and the MCP server. JSON field names and shapes are part of the public
// contract: nullable fields are pointers serialized as null, slices are never nil when
// encoded (use the constructors or NonNil helpers), and no field uses omitempty unless
// noted.
package domain

// MessageType is the normalized kind of a WhatsApp message.
type MessageType string

// Message types.
const (
	TypeText     MessageType = "text"
	TypeImage    MessageType = "image"
	TypeVideo    MessageType = "video"
	TypeAudio    MessageType = "audio"
	TypeDocument MessageType = "document"
	TypeSticker  MessageType = "sticker"
	TypeLocation MessageType = "location"
	TypeContact  MessageType = "contact"
	TypePoll     MessageType = "poll"
	TypeReaction MessageType = "reaction"
	TypeUnknown  MessageType = "unknown"
)

// MediaState is the processing state of a message's media.
type MediaState string

// Media states.
const (
	MediaNone    MediaState = "none"
	MediaPending MediaState = "pending"
	MediaReady   MediaState = "ready"
	MediaFailed  MediaState = "failed"
	MediaExpired MediaState = "expired"
)

// MissingMessage is a message that arrived without content, which only the phone has.
type MissingMessage struct {
	ID         string  `json:"id"`
	ChatJID    string  `json:"chatJid"`
	SenderName *string `json:"senderName"`
	TS         int64   `json:"ts"`
}

// StoredMessage is a normalized message, as persisted and returned by the API.
type StoredMessage struct {
	ID         string      `json:"id"`
	ChatJID    string      `json:"chatJid"`
	SenderJID  *string     `json:"senderJid"`
	SenderName *string     `json:"senderName"`
	FromMe     bool        `json:"fromMe"`
	TS         int64       `json:"ts"`
	Type       MessageType `json:"type"`
	Text       *string     `json:"text"`
	Caption    *string     `json:"caption"`
	ViewOnce   bool        `json:"viewOnce"`
	QuotedText *string     `json:"quotedText"`
	HasMedia   bool        `json:"hasMedia"`
	MediaState MediaState  `json:"mediaState"`
	// EditedAt is the last edit (epoch ms); Text already holds the edited text.
	EditedAt *int64 `json:"editedAt"`
	// DeletedAt is when the message was deleted for everyone (epoch ms).
	DeletedAt *int64 `json:"deletedAt"`
	// SenderPhoneJID is the real phone JID behind a LID sender. Only GET /messages fills
	// it; the MCP server removes it. Omitted elsewhere.
	SenderPhoneJID *string `json:"senderPhoneJid,omitempty"`
	// DeliveredAt and ReadAt are when the other person's phone received and read a message
	// of the account (epoch ms). Direct chats only, and ReadAt only when both sides have read
	// receipts on. Only GET /messages fills them. Omitted elsewhere.
	DeliveredAt *int64 `json:"deliveredAt,omitempty"`
	ReadAt      *int64 `json:"readAt,omitempty"`
}

// HistoryFetch is the result of asking the phone for older messages of a chat.
type HistoryFetch struct {
	ChatJID string `json:"chatJid"`
	// Complete is false when the phone did not answer in time. Its answer is still stored
	// when it arrives.
	Complete bool `json:"complete"`
	Imported int  `json:"imported"`
	// OldestAt is the oldest message stored in the chat now (epoch ms).
	OldestAt *int64 `json:"oldestAt"`
}

// PhoneLookup is what WhatsApp says about a phone number.
type PhoneLookup struct {
	Registered bool
	// JID is the phone JID WhatsApp uses for the number, which may differ from the one asked
	// (Brazilian numbers with or without the ninth digit). Empty when not told.
	JID string
}

// SearchSource says where a search hit matched.
type SearchSource string

// Search sources.
const (
	SourceText       SearchSource = "text"
	SourceTranscript SearchSource = "transcript"
)

// SearchHit is one result of GET /search.
type SearchHit struct {
	Message  StoredMessage `json:"message"`
	ChatName *string       `json:"chatName"`
	Source   SearchSource  `json:"source"`
	// Snippet is the text around the term, with the term between « and ».
	Snippet string `json:"snippet"`
}

// ChatSummary is a chat in a listing.
type ChatSummary struct {
	JID           string  `json:"jid"`
	Name          *string `json:"name"`
	IsGroup       bool    `json:"isGroup"`
	LastMessageAt *int64  `json:"lastMessageAt"`
	UnreadCount   int     `json:"unreadCount"`
	// PhoneJID is the real phone JID of a LID-addressed chat. Only GET /chats fills it;
	// the MCP server removes it. Omitted elsewhere.
	PhoneJID *string `json:"phoneJid,omitempty"`
	// How the owner organized the chat, on any device. Only GET /chats fills these, and each
	// is omitted when it does not apply. MutedUntil is absent on a chat muted for good.
	Archived   bool     `json:"archived,omitempty"`
	Pinned     bool     `json:"pinned,omitempty"`
	Muted      bool     `json:"muted,omitempty"`
	MutedUntil *int64   `json:"mutedUntil,omitempty"`
	Labels     []string `json:"labels,omitempty"`
}

// GroupParticipant is a group member as stored internally. JID is the addressing id in
// the group (may be a LID) and is what goes in mentionedJid; PhoneJID is only used to mask.
type GroupParticipant struct {
	GroupJID  string  `json:"groupJid"`
	JID       string  `json:"jid"`
	PhoneJID  *string `json:"phoneJid"`
	Name      *string `json:"name"`
	IsAdmin   bool    `json:"isAdmin"`
	UpdatedAt int64   `json:"updatedAt"`
}

// GroupMember is a group member as the API returns it, with a masked number.
type GroupMember struct {
	JID          string  `json:"jid"`
	Name         *string `json:"name"`
	Alias        *string `json:"alias"`
	MaskedNumber string  `json:"maskedNumber"`
	IsAdmin      bool    `json:"isAdmin"`
}

// MatchReason explains why a contact or participant matched a query.
type MatchReason string

// Match reasons, from most to least confident.
const (
	ReasonAlias       MatchReason = "alias"
	ReasonExactName   MatchReason = "exact-name"
	ReasonPartialName MatchReason = "partial-name"
	ReasonNumber      MatchReason = "number"
)

// GroupParticipantMatch is a candidate when resolving a member inside a group.
type GroupParticipantMatch struct {
	JID          string      `json:"jid"`
	PhoneJID     *string     `json:"phoneJid"`
	Name         *string     `json:"name"`
	Alias        *string     `json:"alias"`
	MaskedNumber string      `json:"maskedNumber"`
	IsAdmin      bool        `json:"isAdmin"`
	Score        float64     `json:"score"`
	Reason       MatchReason `json:"reason"`
}

// MediaKind is the kind of a materialized media file.
type MediaKind string

// Media kinds.
const (
	KindImage    MediaKind = "image"
	KindVideo    MediaKind = "video"
	KindAudio    MediaKind = "audio"
	KindDocument MediaKind = "document"
	KindSticker  MediaKind = "sticker"
)

// MediaArtifact is media materialized on disk, with transcript and keyframes when they apply.
type MediaArtifact struct {
	MessageID  string    `json:"messageId"`
	Kind       MediaKind `json:"kind"`
	Mime       string    `json:"mime"`
	Path       string    `json:"path"`
	Bytes      int64     `json:"bytes"`
	DurationMs *int64    `json:"durationMs"`
	Transcript *string   `json:"transcript"`
	FramePaths []string  `json:"framePaths"`
	ViewOnce   bool      `json:"viewOnce"`
	Error      *string   `json:"error"`
}

// MediaFiles are the files on disk of a materialized media item, for retention to delete.
type MediaFiles struct {
	MessageID  string
	Path       string
	FramePaths []string
}

// ContactRecord is a known contact with the user's alias and contact dates.
type ContactRecord struct {
	JID string
	// PushName is the name the contact chose for their own profile.
	PushName *string
	// SavedName is the name the account owner saved for the contact in the address book.
	SavedName *string
	Alias     *string
	// PhoneJID is the real phone JID when JID is a LID. It is what the gate preview masks.
	PhoneJID       *string
	LastInboundAt  *int64
	LastOutboundAt *int64
}

// ContactMatch is a candidate when resolving a contact query.
type ContactMatch struct {
	JID           string      `json:"jid"`
	Name          *string     `json:"name"`
	Alias         *string     `json:"alias"`
	MaskedNumber  string      `json:"maskedNumber"`
	Score         float64     `json:"score"`
	Reason        MatchReason `json:"reason"`
	LastContactAt *int64      `json:"lastContactAt"`
}

// SessionStatus is the state of the WhatsApp session.
type SessionStatus string

// Session states.
const (
	SessionConnecting SessionStatus = "connecting"
	SessionOpen       SessionStatus = "open"
	SessionClose      SessionStatus = "close"
	SessionPairing    SessionStatus = "pairing"
)

// SessionMe identifies the logged in account.
type SessionMe struct {
	JID  string  `json:"jid"`
	Name *string `json:"name"`
}

// SessionState is the current session state.
type SessionState struct {
	State     SessionStatus `json:"state"`
	Me        *SessionMe    `json:"me"`
	QRDataURL *string       `json:"qrDataUrl"`
	// PairingCode is the code to type on the phone, set only after one was requested in
	// the current pairing round.
	PairingCode *string `json:"pairingCode,omitempty"`
	Since       int64   `json:"since"`
	LastError   *string `json:"lastError"`
}

// DraftInput creates a send draft. To accepts a JID or a contact query.
type DraftInput struct {
	To             string   `json:"to"`
	Text           *string  `json:"text,omitempty"`
	MediaPath      *string  `json:"mediaPath,omitempty"`
	Caption        *string  `json:"caption,omitempty"`
	QuoteMessageID *string  `json:"quoteMessageId,omitempty"`
	Mentions       []string `json:"mentions,omitempty"`
}

// MentionPreview is a resolved mention: who gets notified and the literal that shows it.
type MentionPreview struct {
	JID          string  `json:"jid"`
	Name         *string `json:"name"`
	MaskedNumber string  `json:"maskedNumber"`
	Placeholder  string  `json:"placeholder"`
}

// SendWarning is a condition the human must see before approving a draft.
type SendWarning string

// Send warnings.
const (
	WarnNeverContacted SendWarning = "NEVER_CONTACTED"
	WarnQuietHours     SendWarning = "QUIET_HOURS"
	WarnGroupChat      SendWarning = "GROUP_CHAT"
	WarnLargeText      SendWarning = "LARGE_TEXT"
)

// DraftAction is what a draft does when confirmed.
type DraftAction string

// Draft actions.
const (
	ActionSend   DraftAction = "send"
	ActionEdit   DraftAction = "edit"
	ActionDelete DraftAction = "delete"
)

// DraftTarget is the message an edit or delete draft will change, as it is today.
type DraftTarget struct {
	MessageID string  `json:"messageId"`
	TS        int64   `json:"ts"`
	Text      *string `json:"text"`
}

// QuotedPreview is the message a reply will quote.
type QuotedPreview struct {
	MessageID  string  `json:"messageId"`
	SenderName *string `json:"senderName"`
	Text       *string `json:"text"`
}

// MessageChangeDone is the result of confirming an edit or delete.
type MessageChangeDone struct {
	Action    DraftAction `json:"action"`
	MessageID string      `json:"messageId"`
	ChatJID   string      `json:"chatJid"`
}

// NewChatQuota is the new-conversation quota WhatsApp reports to the account.
type NewChatQuota struct {
	Total       *int    `json:"total"`
	Used        *int    `json:"used"`
	Status      *string `json:"status"`
	CycleEndsAt *int64  `json:"cycleEndsAt"`
	ReceivedAt  int64   `json:"receivedAt"`
}

// SendDraft is the draft returned to the agent for the human to review.
type SendDraft struct {
	ConfirmToken     string           `json:"confirmToken"`
	Action           DraftAction      `json:"action"`
	TargetPreview    *DraftTarget     `json:"targetPreview"`
	ChatJID          string           `json:"chatJid"`
	ResolvedName     *string          `json:"resolvedName"`
	MaskedNumber     string           `json:"maskedNumber"`
	LastContactAt    *int64           `json:"lastContactAt"`
	NeverContacted   bool             `json:"neverContacted"`
	Bubbles          []string         `json:"bubbles"`
	MediaPath        *string          `json:"mediaPath"`
	QuotedPreview    *QuotedPreview   `json:"quotedPreview"`
	MentionsPreview  []MentionPreview `json:"mentionsPreview"`
	EstimatedDelayMs int64            `json:"estimatedDelayMs"`
	Warnings         []SendWarning    `json:"warnings"`
	ExpiresAt        int64            `json:"expiresAt"`
}

// SendStage is the stage of a send in progress.
type SendStage string

// Send stages.
const (
	StageQueued    SendStage = "queued"
	StageReading   SendStage = "reading"
	StageTyping    SendStage = "typing"
	StageSending   SendStage = "sending"
	StageDone      SendStage = "done"
	StageCancelled SendStage = "cancelled"
	StageFailed    SendStage = "failed"
)

// DelayBubble is one bubble of a delay plan.
type DelayBubble struct {
	Text         string `json:"text"`
	TypeMs       int64  `json:"typeMs"`
	PauseAfterMs int64  `json:"pauseAfterMs"`
}

// DelayPlan is the human-like timing of a send.
type DelayPlan struct {
	ReadMs     int64         `json:"readMs"`
	Bubbles    []DelayBubble `json:"bubbles"`
	TotalMs    int64         `json:"totalMs"`
	Compressed bool          `json:"compressed"`
}

// CallStatus is the outcome of a tool or route call.
type CallStatus string

// Call statuses.
const (
	CallOK     CallStatus = "ok"
	CallError  CallStatus = "error"
	CallDenied CallStatus = "denied"
)

// CallRecord is one tool or route call, for the dashboard metrics.
type CallRecord struct {
	ID         *int64     `json:"id,omitempty"`
	TS         int64      `json:"ts"`
	TraceID    string     `json:"traceId"`
	Agent      string     `json:"agent"`
	Tool       string     `json:"tool"`
	DurationMs int64      `json:"durationMs"`
	Status     CallStatus `json:"status"`
	Error      *string    `json:"error"`
}

// ForgottenChat is what POST /chats/:jid/forget deleted.
type ForgottenChat struct {
	// ChatJIDs are the addresses known for the person.
	ChatJIDs   []string `json:"chatJids"`
	Messages   int      `json:"messages"`
	MediaFiles int      `json:"mediaFiles"`
}

// AuditAction is the kind of an audit event.
type AuditAction string

// Audit actions.
const (
	AuditDraftCreated      AuditAction = "draft.created"
	AuditDraftExpired      AuditAction = "draft.expired"
	AuditSendConfirmed     AuditAction = "send.confirmed"
	AuditSendCompleted     AuditAction = "send.completed"
	AuditSendCancelled     AuditAction = "send.cancelled"
	AuditSendFailed        AuditAction = "send.failed"
	AuditSendBlocked       AuditAction = "send.blocked"
	AuditMessageEdited     AuditAction = "message.edited"
	AuditMessageDeleted    AuditAction = "message.deleted"
	AuditMediaMaterialized AuditAction = "media.materialized"
	AuditSessionPaired     AuditAction = "session.paired"
	AuditSessionLost       AuditAction = "session.lost"
	AuditAliasSet          AuditAction = "alias.set"
	AuditProfileChanged    AuditAction = "profile.changed"
	AuditChatOrganized     AuditAction = "chat.organized"
	AuditChatLabeled       AuditAction = "chat.labeled"
	AuditChatForgotten     AuditAction = "chat.forgotten"
	AuditAutoReplySent     AuditAction = "autoreply.sent"
	AuditAutoReplyRefused  AuditAction = "autoreply.refused"
	AuditAutoReplyPaused   AuditAction = "autoreply.paused"
	AuditAutoReplyResumed  AuditAction = "autoreply.resumed"
	AuditAutoReplyTakeover AuditAction = "autoreply.takeover"
	AuditAutoReplyStage    AuditAction = "autoreply.stage"
	AuditAutoReplyLabels   AuditAction = "autoreply.labels_created"
	AuditAutoReplyReacted  AuditAction = "autoreply.reacted"
)

// AuditEvent is an append-only audit record. Every send leaves one.
type AuditEvent struct {
	ID      *int64         `json:"id,omitempty"`
	TS      int64          `json:"ts"`
	TraceID string         `json:"traceId"`
	Agent   string         `json:"agent"`
	Action  AuditAction    `json:"action"`
	ChatJID *string        `json:"chatJid"`
	Outcome CallStatus     `json:"outcome"`
	Detail  map[string]any `json:"detail"`
}

// MetricsTotals are aggregate counters for the dashboard.
type MetricsTotals struct {
	Calls          int `json:"calls"`
	Errors         int `json:"errors"`
	Sends          int `json:"sends"`
	Cancels        int `json:"cancels"`
	Blocked        int `json:"blocked"`
	MediaProcessed int `json:"mediaProcessed"`
	MessagesRead   int `json:"messagesRead"`
}

// AgentMetrics aggregates calls by agent.
type AgentMetrics struct {
	Agent      string  `json:"agent"`
	Calls      int     `json:"calls"`
	Errors     int     `json:"errors"`
	Sends      int     `json:"sends"`
	P50Ms      float64 `json:"p50Ms"`
	P95Ms      float64 `json:"p95Ms"`
	LastCallAt *int64  `json:"lastCallAt"`
}

// ToolMetrics aggregates calls by tool.
type ToolMetrics struct {
	Tool   string  `json:"tool"`
	Calls  int     `json:"calls"`
	Errors int     `json:"errors"`
	P95Ms  float64 `json:"p95Ms"`
}

// TimelineBucket is one bucket of the metrics timeline.
type TimelineBucket struct {
	BucketTS int64 `json:"bucketTs"`
	Calls    int   `json:"calls"`
	Sends    int   `json:"sends"`
	Errors   int   `json:"errors"`
}

// MetricsSummary feeds the dashboard.
type MetricsSummary struct {
	WindowMs       int64            `json:"windowMs"`
	GeneratedAt    int64            `json:"generatedAt"`
	Totals         MetricsTotals    `json:"totals"`
	PreviousTotals MetricsTotals    `json:"previousTotals"`
	ByAgent        []AgentMetrics   `json:"byAgent"`
	ByTool         []ToolMetrics    `json:"byTool"`
	Timeline       []TimelineBucket `json:"timeline"`
	Session        SessionState     `json:"session"`
}

// PendingDraftView is a pending draft as the dashboard sees it, without the token.
type PendingDraftView struct {
	// ID is an opaque hash of the token: enough to discard, useless to confirm.
	ID           string        `json:"id"`
	Action       DraftAction   `json:"action"`
	ChatJID      string        `json:"chatJid"`
	Name         *string       `json:"name"`
	MaskedNumber string        `json:"maskedNumber"`
	Bubbles      []string      `json:"bubbles"`
	MediaPath    *string       `json:"mediaPath"`
	Warnings     []SendWarning `json:"warnings"`
	Mentions     int           `json:"mentions"`
	Agent        *string       `json:"agent"`
	CreatedAt    int64         `json:"createdAt"`
	ExpiresAt    int64         `json:"expiresAt"`
}

// ActiveSendView is a send whose human delay is running, cancelable by SendID.
type ActiveSendView struct {
	SendID       string  `json:"sendId"`
	ChatJID      string  `json:"chatJid"`
	Name         *string `json:"name"`
	Stage        string  `json:"stage"`
	BubblesTotal int     `json:"bubblesTotal"`
	BubblesSent  int     `json:"bubblesSent"`
	Agent        *string `json:"agent"`
	StartedAt    int64   `json:"startedAt"`
}

// QuietHoursView is the quiet hours state for GET /gate.
type QuietHoursView struct {
	Active bool   `json:"active"`
	Window string `json:"window"`
}

// GateSnapshot is the send gate state for the dashboard (GET /gate).
type GateSnapshot struct {
	SendsLastHour int                `json:"sendsLastHour"`
	SendsPerHour  int                `json:"sendsPerHour"`
	QuietHours    QuietHoursView     `json:"quietHours"`
	DraftTTLMs    int64              `json:"draftTtlMs"`
	Drafts        []PendingDraftView `json:"drafts"`
	Sends         []ActiveSendView   `json:"sends"`
}

// MessageChange is an edit or a delete-for-everyone extracted from an incoming message.
type MessageChange struct {
	// Kind is "edit" or "revoke".
	Kind string
	// ChatJID is the chat where the change arrived; it must match the target's chat.
	ChatJID  string
	TargetID string
	// FromMe and SenderJID identify who made the change.
	FromMe    bool
	SenderJID *string
	At        int64
	// Text and Caption are only set on edits.
	Text    *string
	Caption *string
}

// Ptr returns a pointer to v. Handy for nullable contract fields.
func Ptr[T any](v T) *T { return &v }

// NonNil returns s, or an empty non-nil slice when s is nil, so JSON encodes [] not null.
func NonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// ProfileSnapshot is the account's own profile as WhatsApp shows it to contacts.
type ProfileSnapshot struct {
	Name     *string `json:"name"`
	About    *string `json:"about"`
	HasPhoto bool    `json:"hasPhoto"`
}

// ProfileChangeInput creates a profile draft: at least one field. PhotoPath is an
// absolute path to a JPEG.
type ProfileChangeInput struct {
	Name      *string `json:"name,omitempty"`
	About     *string `json:"about,omitempty"`
	PhotoPath *string `json:"photoPath,omitempty"`
}

// ProfileDraft is the preview of a profile change. Current is null when WhatsApp could not
// be asked.
type ProfileDraft struct {
	ConfirmToken string             `json:"confirmToken"`
	ExpiresAt    int64              `json:"expiresAt"`
	Current      *ProfileSnapshot   `json:"current"`
	Change       ProfileChangeInput `json:"change"`
	Warnings     []string           `json:"warnings"`
}

// ProfileChangeDone is the result of a confirmed profile draft.
type ProfileChangeDone struct {
	Changed []string `json:"changed"`
}

// AutoReplyInput is the body of POST /auto/reply.
type AutoReplyInput struct {
	ChatJID          string  `json:"chatJid"`
	Text             string  `json:"text"`
	ReplyToMessageID *string `json:"replyToMessageId,omitempty"`
	// OwnerApprovalMessageID is the owner's /admin message that releases this reply.
	OwnerApprovalMessageID *string `json:"ownerApprovalMessageId,omitempty"`
	// ConsultForChat, on a message to the owner's chat, is the client it consults about.
	ConsultForChat *string `json:"consultForChat,omitempty"`
}

// FollowUpInput is the body of POST /auto/follow-up (ADR 0014).
type FollowUpInput struct {
	ChatJID string `json:"chatJid"`
	Text    string `json:"text"`
}

// ReactionInput is the body of POST /auto/react (ADR 0018).
type ReactionInput struct {
	ChatJID   string `json:"chatJid"`
	MessageID string `json:"messageId"`
	Emoji     string `json:"emoji"`
}

// ReactionResult is the answer of POST /auto/react.
type ReactionResult struct {
	ChatJID   string `json:"chatJid"`
	MessageID string `json:"messageId"`
	// Emoji is the emoji as written in the list of the mode.
	Emoji string `json:"emoji"`
}

// StageInput is the body of POST /auto/stage (ADR 0016).
type StageInput struct {
	ChatJID string `json:"chatJid"`
	Stage   string `json:"stage"`
}

// StageChange is the answer of POST /auto/stage.
type StageChange struct {
	ChatJID string `json:"chatJid"`
	// Stage is the stage as written in WA_AUTOREPLY_STAGES.
	Stage string `json:"stage"`
	// Removed are the stages the chat was in and left.
	Removed []string `json:"removed"`
	// Changed is false when the chat was already in the stage, and in no other.
	Changed bool `json:"changed"`
}

// AutoReplyStage is a stage of WA_AUTOREPLY_STAGES in GET /auto.
type AutoReplyStage struct {
	Name string `json:"name"`
	// HasLabel is whether the account has a label with this name.
	HasLabel bool `json:"hasLabel"`
}

// FollowUpStatus is the follow-up of the autoreply mode in GET /auto.
type FollowUpStatus struct {
	// Enabled is WA_AUTOREPLY_FOLLOWUP_ENABLED; Active adds the mode being active.
	Enabled         bool  `json:"enabled"`
	Active          bool  `json:"active"`
	PerDay          int   `json:"perDay"`
	ChatIntervalMs  int64 `json:"chatIntervalMs"`
	InboundWindowMs int64 `json:"inboundWindowMs"`
	// MaxUnanswered is how many follow-ups a chat gets in a row without the person writing.
	MaxUnanswered int `json:"maxUnanswered"`
	SentLastHour  int `json:"sentLastHour"`
	SentLastDay   int `json:"sentLastDay"`
	// RefusedLastHour counts the follow-ups refused by a policy in the last hour.
	RefusedLastHour int `json:"refusedLastHour"`
}

// AutoReplyLimits are the autoreply mode's limits, as configured.
type AutoReplyLimits struct {
	PerHour                int   `json:"perHour"`
	PerDay                 int   `json:"perDay"`
	ChatMinIntervalMs      int64 `json:"chatMinIntervalMs"`
	InboundWindowMs        int64 `json:"inboundWindowMs"`
	MaxChars               int   `json:"maxChars"`
	TakeoverPauseMs        int64 `json:"takeoverPauseMs"`
	OwnerPerHour           int   `json:"ownerPerHour"`
	ApprovalWindowMs       int64 `json:"approvalWindowMs"`
	ApprovalConversationMs int64 `json:"approvalConversationMs"`
}

// AutoReplyCounters count the autoreply mode's recent activity.
type AutoReplyCounters struct {
	SentLastHour int `json:"sentLastHour"`
	SentLastDay  int `json:"sentLastDay"`
	// RefusedLastHour counts the replies refused by a policy in the last hour.
	RefusedLastHour int `json:"refusedLastHour"`
	// AttemptsInWindow and FailedInWindow are what the automatic pause looks at.
	AttemptsInWindow int `json:"attemptsInWindow"`
	FailedInWindow   int `json:"failedInWindow"`
	// OwnerSentLastHour counts the messages to the owner's chat in the last hour.
	OwnerSentLastHour int `json:"ownerSentLastHour"`
	// ApprovalsUsedLastHour counts the replies released by the owner in the last hour.
	ApprovalsUsedLastHour int `json:"approvalsUsedLastHour"`
}

// AutoReplyChatView is the autoreply state of one chat.
type AutoReplyChatView struct {
	ChatJID string `json:"chatJid"`
	Paused  bool   `json:"paused"`
	// Reason is "manual" or "takeover" while paused, null otherwise.
	Reason      *string `json:"reason"`
	PausedUntil *int64  `json:"pausedUntil"`
}

// AutoReplyStatus is GET /auto.
type AutoReplyStatus struct {
	// Enabled is WA_AUTOREPLY_ENABLED; Paused is the global switch, kept across restarts.
	Enabled      bool                `json:"enabled"`
	Paused       bool                `json:"paused"`
	PausedReason *string             `json:"pausedReason"`
	ChangedAt    *int64              `json:"changedAt"`
	Active       bool                `json:"active"`
	Limits       AutoReplyLimits     `json:"limits"`
	Counters     AutoReplyCounters   `json:"counters"`
	PausedChats  []AutoReplyChatView `json:"pausedChats"`
	// Owner is the masked owner's chat (WA_AUTOREPLY_OWNER_JID), null when none.
	Owner *string `json:"owner"`
	// FollowUp is the follow-up message (ADR 0014).
	FollowUp FollowUpStatus `json:"followUp"`
	// Stages are the stages a chat may be put in (ADR 0016).
	Stages []AutoReplyStage `json:"stages"`
	// StagesSynced is false while the labels were not read from WhatsApp, when HasLabel is
	// false for every stage without meaning that the label is missing.
	StagesSynced bool `json:"stagesSynced"`
}

// Who wrote a message in GET /auto/chats.
const (
	AutoChatFromPerson = "person"
	AutoChatFromBot    = "bot"
	AutoChatFromYou    = "you"
)

// States of a chat in GET /auto/chats.
const (
	AutoChatOn       = "on"
	AutoChatWaiting  = "waiting"
	AutoChatTakeover = "takeover"
	AutoChatPaused   = "paused"
)

// AutoReplyChatMessage is one of the latest messages of a chat in GET /auto/chats.
type AutoReplyChatMessage struct {
	ID   string      `json:"id"`
	TS   int64       `json:"ts"`
	From string      `json:"from"`
	Type MessageType `json:"type"`
	// Text is the text or the caption, null for media without one and for a deleted message.
	Text    *string `json:"text"`
	Deleted bool    `json:"deleted"`
}

// AutoReplyChatLast is who wrote the latest message of a chat, and when.
type AutoReplyChatLast struct {
	From string `json:"from"`
	TS   int64  `json:"ts"`
}

// AutoReplyConsultView is the open consultation of the owner about a chat.
type AutoReplyConsultView struct {
	AskedAt int64 `json:"askedAt"`
}

// AutoReplyChatItem is a chat the autoreply mode is looking after, in GET /auto/chats.
type AutoReplyChatItem struct {
	ChatJID string `json:"chatJid"`
	// PhoneJID is the real phone behind a LID chat, when known.
	PhoneJID *string `json:"phoneJid"`
	Name     *string `json:"name"`
	// State is on, waiting (an open consultation of the owner), takeover or paused.
	State       string                 `json:"state"`
	PausedUntil *int64                 `json:"pausedUntil"`
	Consult     *AutoReplyConsultView  `json:"consult"`
	Last        *AutoReplyChatLast     `json:"last"`
	Messages    []AutoReplyChatMessage `json:"messages"`
}

// AutoReplyChatCounts counts the chats of GET /auto/chats by state.
type AutoReplyChatCounts struct {
	All      int `json:"all"`
	On       int `json:"on"`
	Waiting  int `json:"waiting"`
	Takeover int `json:"takeover"`
	Paused   int `json:"paused"`
}

// AutoReplyConsultCounts are the consultations of the owner in the window.
type AutoReplyConsultCounts struct {
	LastDay int `json:"lastDay"`
	Open    int `json:"open"`
}

// AutoReplyChats is GET /auto/chats.
type AutoReplyChats struct {
	WindowMs int64 `json:"windowMs"`
	// ConversationsLastDay counts the chats the mode delivered a message to in the window.
	ConversationsLastDay int                    `json:"conversationsLastDay"`
	Consults             AutoReplyConsultCounts `json:"consults"`
	Counts               AutoReplyChatCounts    `json:"counts"`
	Truncated            bool                   `json:"truncated"`
	Chats                []AutoReplyChatItem    `json:"chats"`
}
