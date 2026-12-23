package whatsapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/proto/waCompanionReg"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"

	// SQLite driver for the session store, registered as "sqlite".
	_ "modernc.org/sqlite"

	wbstore "github.com/kelvynkrug/whats-bridge/internal/store"
)

const (
	// mediaResponseHeaderTimeout bounds the wait for the CDN to start answering a media
	// request. The body is bounded by the request context (mediaDownloadTimeout).
	mediaResponseHeaderTimeout = time.Minute
	// mediaDownloadTimeout bounds a whole media download, so a body that stalls midway
	// does not hold the media job forever.
	mediaDownloadTimeout = 5 * time.Minute
)

// waClient is the part of a whatsmeow client the connection uses. *realClient wraps a
// *whatsmeow.Client; tests use a fake.
type waClient interface {
	Connect() error
	Disconnect()
	// ResetConnection drops the socket so that a Disconnected event follows.
	ResetConnection()
	Logout(ctx context.Context) error
	GetQRChannel(ctx context.Context) (<-chan whatsmeow.QRChannelItem, error)
	GetUserInfo(ctx context.Context, jids []types.JID) (map[types.JID]types.UserInfo, error)
	// GetBusinessProfile fails for an account that is not a business.
	GetBusinessProfile(ctx context.Context, jid types.JID) (*types.BusinessProfile, error)
	// GetProfilePictureInfo returns nil when the photo is still params.ExistingID.
	GetProfilePictureInfo(ctx context.Context, jid types.JID, params *whatsmeow.GetProfilePictureParams) (*types.ProfilePictureInfo, error)
	// DownloadPhoto downloads the URL of a profile photo.
	DownloadPhoto(ctx context.Context, url string) ([]byte, error)
	// SetAbout changes the account's about text.
	SetAbout(ctx context.Context, text string) error
	SetGroupPhoto(ctx context.Context, jid types.JID, avatar []byte) (string, error)
	// SetPushName changes the account's own name and keeps it in the device store.
	SetPushName(ctx context.Context, name string) error
	PairPhone(ctx context.Context, phone string, showPushNotification bool, clientType whatsmeow.PairClientType, clientDisplayName string) (string, error)
	AddEventHandlerWithSuccessStatus(handler whatsmeow.EventHandlerWithSuccessStatus) uint32
	SendMessage(ctx context.Context, to types.JID, message *waE2E.Message, extra ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error)
	SendPresence(ctx context.Context, state types.Presence) error
	SendChatPresence(ctx context.Context, jid types.JID, state types.ChatPresence, media types.ChatPresenceMedia) error
	MarkRead(ctx context.Context, ids []types.MessageID, timestamp time.Time, chat, sender types.JID, receiptTypeExtra ...types.ReceiptType) error
	Upload(ctx context.Context, plaintext []byte, appInfo whatsmeow.MediaType) (whatsmeow.UploadResponse, error)
	Download(ctx context.Context, msg whatsmeow.DownloadableMessage) ([]byte, error)
	GetGroupInfo(ctx context.Context, jid types.JID) (*types.GroupInfo, error)
	GetJoinedGroups(ctx context.Context) ([]*types.GroupInfo, error)
	// SendMediaRetryReceipt asks the phone to upload the media of a message again.
	SendMediaRetryReceipt(ctx context.Context, message *types.MessageInfo, mediaKey []byte) error
	IsOnWhatsApp(ctx context.Context, phones []string) ([]types.IsOnWhatsAppResponse, error)
	GenerateMessageID() types.MessageID
	// RequestHistory asks the phone, in a message with the given id, for up to count
	// messages older than oldest, which come back in an ON_DEMAND HistorySync event.
	RequestHistory(ctx context.Context, id types.MessageID, oldest *types.MessageInfo, count int) error
	// SendAppState changes settings the owner's devices share, such as labels.
	SendAppState(ctx context.Context, patch appstate.PatchInfo) error
	// AppStateSnapshot reads the actions in effect of a whole app state collection.
	AppStateSnapshot(ctx context.Context, name appstate.WAPatchName) ([]appstate.Mutation, error)

	// HasSession reports whether the device store holds a paired account.
	HasSession() bool
	// OwnJID is the account's phone JID without device, or an empty JID.
	OwnJID() types.JID
	// PushName is the account's own push name, "" until app state sync delivers it.
	PushName() string
	// DeleteSession removes the device from the session store.
	DeleteSession(ctx context.Context) error
	// PNForLID returns the phone JID behind a LID, or an empty JID.
	PNForLID(ctx context.Context, lid types.JID) (types.JID, error)
	// LIDForPN returns the LID of a phone JID, or an empty JID.
	LIDForPN(ctx context.Context, pn types.JID) (types.JID, error)
	// ContactNames returns the contact names whatsmeow keeps in the session store.
	ContactNames(ctx context.Context) (map[types.JID]contactNames, error)
	// ForgetContactNames clears the names whatsmeow keeps for the JIDs.
	ForgetContactNames(ctx context.Context, jids []types.JID) error
	// SendMexIQ runs a MEX (GraphQL) query.
	SendMexIQ(ctx context.Context, queryID string, variables any) (json.RawMessage, error)
}

// realClient adapts *whatsmeow.Client to waClient.
type realClient struct {
	*whatsmeow.Client
}

func (r *realClient) HasSession() bool { return r.Store.ID != nil }

// SetAbout tries the MEX mutation whatsmeow uses and falls back to the older status query,
// which WhatsApp still answers when the mutation is refused.
func (r *realClient) SetAbout(ctx context.Context, text string) error {
	mexErr := r.SetStatusMessage(ctx, types.SetStatusInput{Text: &text})
	if mexErr == nil {
		return nil
	}
	_, err := r.DangerousInternals().SendIQ( //nolint:staticcheck // the status IQ is the only fallback when the mutation is refused
		ctx, whatsmeow.DangerousInfoQuery{
			Namespace: "status",
			Type:      "set",
			To:        types.ServerJID,
			Content:   []waBinary.Node{{Tag: "status", Content: []byte(text)}},
		})
	if err != nil {
		return fmt.Errorf("set about: %w (status query: %w)", mexErr, err)
	}
	return nil
}

func (r *realClient) SetPushName(ctx context.Context, name string) error {
	if err := r.SendAppState(ctx, appstate.BuildSettingPushName(name)); err != nil {
		return err
	}
	r.Store.PushName = name
	return r.Store.Save(ctx)
}

func (r *realClient) RequestHistory(ctx context.Context, id types.MessageID, oldest *types.MessageInfo, count int) error {
	own := r.OwnJID()
	if own.IsEmpty() {
		return whatsmeow.ErrNotLoggedIn
	}
	_, err := r.SendMessage(ctx, own.ToNonAD(), r.BuildHistorySyncRequest(oldest, count),
		whatsmeow.SendRequestExtra{ID: id, Peer: true})
	return err
}

func (r *realClient) OwnJID() types.JID {
	if r.Store.ID == nil {
		return types.EmptyJID
	}
	return r.Store.ID.ToNonAD()
}

func (r *realClient) PushName() string { return r.Store.PushName }

// contactNames are the two names of a contact: Push is the one the contact chose for their
// profile, Saved is the one the account owner saved in the address book.
type contactNames struct {
	Push  string
	Saved string
}

func (r *realClient) ContactNames(ctx context.Context) (map[types.JID]contactNames, error) {
	all, err := r.Store.Contacts.GetAllContacts(ctx)
	if err != nil {
		return nil, err
	}
	names := make(map[types.JID]contactNames, len(all))
	for jid, info := range all {
		n := contactNames{Push: info.PushName, Saved: savedName(info.FullName, info.FirstName)}
		if n.Push != "" || n.Saved != "" {
			names[jid] = n
		}
	}
	return names, nil
}

// ForgetContactNames leaves the contact without names: whatsmeow has no way to delete one. It
// writes nothing for a contact it does not know.
func (r *realClient) ForgetContactNames(ctx context.Context, jids []types.JID) error {
	var failed error
	for _, jid := range jids {
		_, _, pushErr := r.Store.Contacts.PutPushName(ctx, jid, "")
		_, _, businessErr := r.Store.Contacts.PutBusinessName(ctx, jid, "")
		failed = errors.Join(failed, pushErr, businessErr, r.Store.Contacts.PutContactName(ctx, jid, "", ""))
	}
	return failed
}

// savedName is the address book name: the full name, or the first name alone.
func savedName(full, first string) string {
	if s := strings.TrimSpace(full); s != "" {
		return s
	}
	return strings.TrimSpace(first)
}

func (r *realClient) DeleteSession(ctx context.Context) error { return r.Store.Delete(ctx) }

func (r *realClient) PNForLID(ctx context.Context, lid types.JID) (types.JID, error) {
	return r.Store.LIDs.GetPNForLID(ctx, lid)
}

func (r *realClient) LIDForPN(ctx context.Context, pn types.JID) (types.JID, error) {
	return r.Store.LIDs.GetLIDForPN(ctx, pn)
}

func (r *realClient) SendMexIQ(ctx context.Context, queryID string, variables any) (json.RawMessage, error) {
	// The new-chat quota is only reachable through a MEX query (ADR 0008).
	return r.DangerousInternals().SendMexIQ(ctx, queryID, variables) //nolint:staticcheck // no public API for MEX queries
}

// clientFactory creates clients over the session store: the saved device, or a new one
// for a fresh pairing.
type clientFactory interface {
	Existing(ctx context.Context) (waClient, error)
	Fresh(ctx context.Context) (waClient, error)
}

// sqlFactory is the real clientFactory, over the whatsmeow sqlstore container.
type sqlFactory struct {
	container *sqlstore.Container
	log       waLog.Logger
	conn      *Conn
}

func (f *sqlFactory) Existing(ctx context.Context) (waClient, error) {
	device, err := f.container.GetFirstDevice(ctx)
	if err != nil {
		return nil, fmt.Errorf("load device from session store: %w", err)
	}
	return f.wrap(device), nil
}

func (f *sqlFactory) Fresh(_ context.Context) (waClient, error) {
	return f.wrap(f.container.NewDevice()), nil
}

func (f *sqlFactory) wrap(device *store.Device) waClient {
	cli := whatsmeow.NewClient(device, f.log.Sub("Client"))
	// The ack only goes out after the message is in the database: a crash in between
	// makes the server deliver it again instead of losing it.
	cli.SynchronousAck = true
	// Outgoing messages are kept by whatsmeow for retry receipts across restarts.
	// GetMessageForRetry is only a fallback.
	cli.UseRetryMessageStore = true
	cli.GetMessageForRetry = f.conn.getMessageForRetry
	// A message WhatsApp delivered only to the phone arrives here without content; the
	// phone is asked for it (see expectMessage).
	cli.AutomaticMessageRerequestFromPhone = true
	// Reconnection is ours, with exponential backoff (see scheduleReconnect).
	cli.EnableAutoReconnect = false
	cli.SetMediaHTTPClient(mediaHTTPClient())
	return &realClient{Client: cli}
}

// mediaHTTPClient is whatsmeow's default media client plus a response header timeout, so
// a CDN that accepts the connection and never answers does not hold a download forever.
func mediaHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = mediaResponseHeaderTimeout
	return &http.Client{Transport: transport}
}

// sessionDSN is the modernc SQLite DSN of the session store, built like the app database
// one. The _foreign_keys=on of the whatsmeow docs is for the mattn driver; modernc needs
// _pragma.
func sessionDSN(path string) string { return wbstore.DSN(path) }

// configureDeviceProps sets the name shown in "Linked devices" and limits the history
// the phone sends at pairing. The user agent platform stays WEB: SendMexIQ refuses MACOS.
func configureDeviceProps(deviceName string, historyDays int) {
	if deviceName != "" {
		store.DeviceProps.Os = proto.String(deviceName)
	}
	// Shown as "Google Chrome (<name>)" on the phone.
	store.DeviceProps.PlatformType = waCompanionReg.DeviceProps_CHROME.Enum()
	if historyDays > 0 {
		store.DeviceProps.HistorySyncConfig.RecentSyncDaysLimit = proto.Uint32(uint32(historyDays))
	}
}

// slogBridge sends whatsmeow logs to slog. Below min nothing is formatted.
type slogBridge struct {
	log    *slog.Logger
	min    slog.Level
	module string
}

// waLogLevel is the minimum level of the whatsmeow logger: warn by default, info with
// LOG_LEVEL=debug, and debug only with WA_PROTOCOL_DEBUG. whatsmeow debug logs dump
// protocol nodes and can contain session material, so they are opt-in on their own.
func waLogLevel(logLevel string, protocolDebug bool) slog.Level {
	switch {
	case protocolDebug:
		return slog.LevelDebug
	case logLevel == "debug" || logLevel == "trace":
		return slog.LevelInfo
	default:
		return slog.LevelWarn
	}
}

// newWALogger returns the whatsmeow logger, dropping everything below min.
func newWALogger(log *slog.Logger, min slog.Level) waLog.Logger {
	return slogBridge{log: log, min: min, module: "whatsmeow"}
}

func (b slogBridge) emit(level slog.Level, msg string, args []any) {
	if level < b.min {
		return
	}
	b.log.Log(context.Background(), level, fmt.Sprintf(msg, args...), "module", b.module)
}

func (b slogBridge) Warnf(msg string, args ...any)  { b.emit(slog.LevelWarn, msg, args) }
func (b slogBridge) Errorf(msg string, args ...any) { b.emit(slog.LevelError, msg, args) }
func (b slogBridge) Infof(msg string, args ...any)  { b.emit(slog.LevelInfo, msg, args) }
func (b slogBridge) Debugf(msg string, args ...any) { b.emit(slog.LevelDebug, msg, args) }
func (b slogBridge) Sub(module string) waLog.Logger {
	return slogBridge{log: b.log, min: b.min, module: b.module + "/" + module}
}
