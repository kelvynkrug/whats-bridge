// Package whatsapp is the single WhatsApp connection of the daemon, on top of whatsmeow.
// It owns the session (session.db), pairing, ingestion of live, offline and history
// messages, edits and revokes, the LID to phone mapping, and the raw send primitives the
// gate and the media layer use. The rest of the daemon talks to WhatsApp only through
// Conn.
//
// Store access goes through the consumer-side Store interface; the raw_json codec (rawmsg
// by default) and the media file removal can be replaced through Deps.
package whatsapp

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"golang.org/x/sync/singleflight"

	"github.com/kelvynkrug/whats-bridge/internal/apperr"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/rawmsg"
	"github.com/kelvynkrug/whats-bridge/internal/store"
)

// ErrNotConnected is returned by actions that need a WhatsApp client when there is none.
var ErrNotConnected = errors.New("whatsapp not connected")

// ErrNotPairing is returned by PairCode when no pairing round is waiting for the phone.
var ErrNotPairing = apperr.Conflict("NOT_PAIRING", "no pairing in progress: start one with POST /session/pair or wait for the QR code")

// ErrRawUnavailable is returned by Download and IsViewOnce when the message has no usable
// raw_json (unknown id, deleted message or unreadable JSON).
var ErrRawUnavailable = errors.New("raw message unavailable")

// ErrNoMedia is returned by Download when the message has no downloadable media.
var ErrNoMedia = errors.New("message has no downloadable media")

// Store is what the connection needs from the database. *store.Store implements it.
type Store interface {
	InsertMessageIfNew(m domain.StoredMessage, rawJSON string) (bool, error)
	UpsertMessage(m domain.StoredMessage, rawJSON string) error
	GetMessage(id string) (*domain.StoredMessage, error)
	GetRawJSON(id string) (string, error)
	ListMessages(chatJID string, limit int, since *int64) ([]domain.StoredMessage, error)
	ApplyMessageChange(c domain.MessageChange) (store.MessageChangeResult, error)
	ListStoredMessageChanges() ([]store.StoredMessageChange, error)
	DropMessage(id string) error
	UpsertChat(c domain.ChatSummary) error
	ClearUnread(chatJID string) error
	ReadUpTo(chatJID string, readAt int64) error
	MarkUnread(chatJID string) error
	UpsertContact(c domain.ContactRecord) error
	UpsertContacts(contacts []domain.ContactRecord) error
	ClearSavedName(jids ...string) error
	KeepSavedNames(keep []string) (int, error)
	FillMissingSenderNames() (int, error)
	ListDirectPhoneChats() ([]string, error)
	MergeChat(from, to string) (int, error)
	ReplaceGroupParticipants(groupJID string, participants []domain.GroupParticipant, now int64) error
	ListGroupParticipants(groupJID string) ([]domain.GroupParticipant, error)
	GroupParticipantsSyncedAt(groupJID string) (*int64, error)
	SaveReceipt(messageIDs []string, read bool, at int64) error
	SetChatTimer(chatJID string, seconds uint32, setAt int64) error
	ChatTimer(chatJID, other string) (seconds uint32, setAt int64, err error)
	OldestMessage(chatJID string) (*domain.StoredMessage, error)
	HasChat(jids ...string) (bool, error)
	KnowsContact(jids ...string) (bool, error)
	SaveLabel(l domain.Label, deleted bool) error
	SaveChatMarks(marks ...domain.ChatMark) error
	SaveSentMarks(sentAt int64, marks ...domain.ChatMark) error
	ChatMarks(jids ...string) ([]domain.ChatMark, error)
	ReplaceAppState(snap store.AppStateSnapshot) error
	AppStateSynced(name string) (bool, error)
	ForgetAppState(name string) error
}

// Deps are the dependencies of a Conn.
type Deps struct {
	Store Store
	Log   *slog.Logger
	// SessionDBPath is the whatsmeow sqlstore file (config.SessionDBPath). It is a secret.
	SessionDBPath string
	// MediaDir is where downloaded media lives, to remove the files of a deleted message.
	MediaDir string
	// HistoryDays is how many days of history are imported at pairing; 0 disables it.
	HistoryDays int
	// DeviceName is the name shown in "Linked devices" on the phone, read only at pairing.
	DeviceName string
	// LogLevel is config.LogLevel. whatsmeow logs at warn, or info when it is "debug".
	LogLevel string
	// ProtocolDebug is config.ProtocolDebug (WA_PROTOCOL_DEBUG): whatsmeow logs at debug.
	ProtocolDebug bool
	// EncodeRaw builds the raw_json of a message (protojson WebMessageInfo). Nil uses
	// rawmsg.Encode.
	EncodeRaw func(info *types.MessageInfo, msg *waE2E.Message) (string, error)
	// DecodeRaw parses a raw_json. Nil uses rawmsg.Decode.
	DecodeRaw func(raw string) (*waWeb.WebMessageInfo, error)
	// RemoveMediaFiles removes a deleted message's media from disk. Nil uses a built-in
	// version that never deletes outside mediaDir.
	RemoveMediaFiles func(files domain.MediaFiles, mediaDir string) error
}

// Conn is the WhatsApp connection, unique for the whole daemon.
type Conn struct {
	store       Store
	log         *slog.Logger
	baseLog     *slog.Logger
	sessionPath string
	mediaDir    string
	historyDays int
	deviceName  string
	waLogLevel  slog.Level
	encodeRaw   func(info *types.MessageInfo, msg *waE2E.Message) (string, error)
	decodeRaw   func(raw string) (*waWeb.WebMessageInfo, error)
	removeMedia func(files domain.MediaFiles, mediaDir string) error
	now         func() time.Time

	bg     context.Context
	cancel context.CancelFunc

	// namesMu serializes the contact name sync with live address book changes, so a
	// snapshot taken before a change is never written after it.
	namesMu sync.Mutex
	// appStateSyncMu serializes the full reads of labels and chat settings, and appStateSend,
	// which holds one item, the changes to them.
	appStateSyncMu   sync.Mutex
	appStateSend     chan struct{}
	appStateRetries  []time.Duration
	photoReads       singleflight.Group
	mu               sync.Mutex
	client           waClient
	factory          clientFactory
	container        *sqlstore.Container
	state            domain.SessionState
	closed           bool
	fatal            bool
	reconnectAttempt int
	reconnectTimer   *time.Timer
	listeners        []func(domain.StoredMessage)
	onLabels         func()
	// appStateRetrying is the client whose missing collections are being read, or nil.
	appStateRetrying waClient
	quota            *domain.NewChatQuota
	quotaKnown       bool
	reachoutActive   bool
	reachoutEnds     time.Time
	// mediaRetries are the media waiting for the phone to upload them again, by message id.
	mediaRetries map[types.MessageID]chan *events.MediaRetry
	// historyWait is the history request waiting for the phone's answer, or nil.
	historyWait *historyWait
	// missing are the messages that arrived without content, by id, until the phone sends
	// them or the timer reports them.
	missing   map[types.MessageID]*time.Timer
	onMissing func(domain.MissingMessage)

	mediaRetryTimeout time.Duration
	historyTimeout    time.Duration
	missingTimeout    time.Duration
}

// New builds a connection. Nothing touches the session or the network until Connect.
func New(deps Deps) *Conn {
	log := deps.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	remove := deps.RemoveMediaFiles
	if remove == nil {
		remove = removeMediaFiles
	}
	encode, decode := deps.EncodeRaw, deps.DecodeRaw
	if encode == nil {
		encode = rawmsg.Encode
	}
	if decode == nil {
		decode = rawmsg.Decode
	}
	bg, cancel := context.WithCancel(context.Background())
	c := &Conn{
		store:       deps.Store,
		log:         log.With("module", "whatsapp"),
		baseLog:     log,
		sessionPath: deps.SessionDBPath,
		mediaDir:    deps.MediaDir,
		historyDays: deps.HistoryDays,
		deviceName:  deps.DeviceName,
		waLogLevel:  waLogLevel(deps.LogLevel, deps.ProtocolDebug),
		encodeRaw:   encode,
		decodeRaw:   decode,
		removeMedia: remove,
		now:         time.Now,
		bg:          bg,
		cancel:      cancel,

		mediaRetries:      map[types.MessageID]chan *events.MediaRetry{},
		mediaRetryTimeout: mediaRetryTimeout,
		historyTimeout:    historyTimeout,
		missing:           map[types.MessageID]*time.Timer{},
		missingTimeout:    missingTimeout,

		appStateSend:    make(chan struct{}, 1),
		appStateRetries: appStateRetries,
	}
	c.state = domain.SessionState{State: domain.SessionConnecting, Since: c.nowMs()}
	return c
}

func (c *Conn) nowMs() int64 { return c.now().UnixMilli() }

// SessionState is the current session state, for GET /session and the dashboard.
func (c *Conn) SessionState() domain.SessionState {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.state
	if s.Me != nil {
		me := *s.Me
		s.Me = &me
	}
	return s
}

// OnMessage registers a callback for each new incoming message (live or offline queue,
// never history or a redelivery). Several callbacks are supported. Callbacks run inside
// the whatsmeow event handler and must not block.
func (c *Conn) OnMessage(cb func(domain.StoredMessage)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.listeners = append(c.listeners, cb)
}

// current returns the active client, or nil.
func (c *Conn) current() waClient {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.client
}

// isCurrent reports whether cl is the active client. Events of a retired client are
// ignored, so its disconnect never schedules a reconnect next to the new client.
func (c *Conn) isCurrent(cl waClient) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return cl != nil && c.client == cl
}

// requireClient returns the active client or ErrNotConnected.
func (c *Conn) requireClient() (waClient, error) {
	cl := c.current()
	if cl == nil {
		return nil, ErrNotConnected
	}
	return cl, nil
}

// encode builds the raw_json of a message.
func (c *Conn) encode(info *types.MessageInfo, msg *waE2E.Message) (string, error) {
	return c.encodeRaw(info, msg)
}

// decode parses a raw_json; "" or an unreadable value gives nil.
func (c *Conn) decode(raw string) *waWeb.WebMessageInfo {
	if raw == "" {
		return nil
	}
	wm, err := c.decodeRaw(raw)
	if err != nil {
		return nil
	}
	return wm
}
