package whatsapp

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"time"

	"github.com/skip2/go-qrcode"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/waproto"
)

const (
	// reconnectMaxDelay caps the reconnection backoff.
	reconnectMaxDelay = 30 * time.Second
	// logoutTimeout is how long a new pairing waits for WhatsApp to confirm the logout of
	// the old device.
	logoutTimeout = 5 * time.Second
	// keepAliveMaxFailTime is how long keepalives may fail before the connection is
	// recycled, the same limit whatsmeow uses when it reconnects by itself.
	keepAliveMaxFailTime = 3 * time.Minute
	// pairCodeClientName is the "Browser (OS)" name the phone shows while linking by code.
	// WhatsApp only accepts common browsers and systems here.
	pairCodeClientName = "Chrome (Linux)"
)

// lastError texts shown in the dashboard, whose UI is in Portuguese.
const (
	errLoggedOut      = "session logged out: pairing again is required"
	errStreamReplaced = "session replaced by another connection with the same credentials; not reconnecting automatically"
	errClientOutdated = "WhatsApp rejected this client version as outdated; update whats-bridge and restart it"
)

// Connect opens the session store and connects to WhatsApp, restoring the saved device
// when there is one or starting a QR pairing otherwise. A network failure is not an
// error: it is recorded in the session state and retried with backoff. Only a session
// store failure is returned.
func (c *Conn) Connect(ctx context.Context) error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return errors.New("connection closed")
	}
	if c.factory == nil {
		waLogger := newWALogger(c.baseLog, c.waLogLevel)
		container, err := openSessionStore(ctx, c.sessionPath, waLogger)
		if err != nil {
			c.mu.Unlock()
			return err
		}
		configureDeviceProps(c.deviceName, c.historyDays)
		c.container = container
		c.factory = &sqlFactory{container: container, log: waLogger, conn: c}
	}
	factory := c.factory
	c.mu.Unlock()

	cl, err := factory.Existing(ctx)
	if err != nil {
		return err
	}
	if !c.install(cl) {
		return errors.New("connection closed")
	}
	c.log.Info("connecting to WhatsApp", "paired", cl.HasSession())
	_ = c.connectClient(cl)
	return nil
}

// openSessionStore opens (and migrates) the whatsmeow session store.
func openSessionStore(ctx context.Context, path string, log waLog.Logger) (*sqlstore.Container, error) {
	container, err := sqlstore.New(ctx, "sqlite", sessionDSN(path), log.Sub("Database"))
	if err != nil {
		return nil, fmt.Errorf("open session store: %w", err)
	}
	return container, nil
}

// install makes cl the active client and subscribes to its events. It retires any
// previous client: two live clients on the same account make WhatsApp drop one of them.
func (c *Conn) install(cl waClient) bool {
	cl.AddEventHandlerWithSuccessStatus(func(evt any) bool { return c.handleEvent(cl, evt) })
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		cl.Disconnect()
		return false
	}
	c.stopReconnectLocked()
	previous := c.client
	c.client = cl
	c.mu.Unlock()
	if previous != nil && previous != cl {
		previous.Disconnect()
	}
	return true
}

// connectClient connects cl, asking for a QR channel first when it has no session. On
// failure the error goes to the session state and a reconnection is scheduled.
func (c *Conn) connectClient(cl waClient) error {
	if !c.isCurrent(cl) {
		return nil
	}
	if !cl.HasSession() {
		ch, err := cl.GetQRChannel(c.bg)
		if err != nil {
			if !errors.Is(err, whatsmeow.ErrQRAlreadyConnected) {
				c.log.Warn("failed to start QR pairing", "error", err)
			}
		} else {
			go c.consumeQR(cl, ch)
		}
	}
	err := cl.Connect()
	if err == nil || errors.Is(err, whatsmeow.ErrAlreadyConnected) {
		return nil
	}
	c.log.Warn("failed to connect to WhatsApp", "error", err)
	c.setClosed(err.Error())
	c.scheduleReconnect()
	return err
}

// consumeQR follows a pairing QR channel: each code becomes the QR of the session state;
// a timeout or a pairing error ends this round and schedules a new one.
func (c *Conn) consumeQR(cl waClient, ch <-chan whatsmeow.QRChannelItem) {
	for item := range ch {
		if !c.isCurrent(cl) {
			continue
		}
		switch item.Event {
		case whatsmeow.QRChannelEventCode:
			c.setQR(item.Code)
		case whatsmeow.QRChannelSuccess.Event:
			c.log.Info("pairing accepted on the phone")
		case whatsmeow.QRChannelEventPasskeyRequest, whatsmeow.QRChannelEventPasskeyResponse:
			c.log.Debug("ignoring passkey pairing event", "event", item.Event)
		default:
			reason := item.Event
			if item.Error != nil {
				reason = item.Error.Error()
			}
			c.log.Info("pairing QR round ended", "reason", reason)
			c.setClosed(reason)
			c.scheduleReconnect()
		}
	}
}

// setQR publishes a new pairing code. Getting a code proves the server answered, so the
// backoff resets and the next round comes quickly.
func (c *Conn) setQR(code string) {
	url, err := qrDataURL(code)
	if err != nil {
		c.log.Error("failed to render QR as data URL", "error", err)
	}
	c.mu.Lock()
	c.reconnectAttempt = 0
	c.state.State = domain.SessionPairing
	c.state.QRDataURL = url
	c.mu.Unlock()
	c.log.Info("QR code generated, pair WhatsApp to continue")
	if isTerminal(os.Stdout) {
		if qr, err := qrcode.New(code, qrcode.Low); err == nil {
			fmt.Fprintln(os.Stdout, qr.ToSmallString(false))
		}
	}
}

// PairCode asks WhatsApp for the code that links this device when typed on the phone, in
// place of the QR scan. phone is the account number with country code, digits only. It
// needs a pairing round already showing a QR, which proves the login socket is up; the
// code stays valid until that round ends.
func (c *Conn) PairCode(ctx context.Context, phone string) (string, error) {
	c.mu.Lock()
	cl := c.client
	ready := c.state.State == domain.SessionPairing && c.state.QRDataURL != nil
	c.mu.Unlock()
	if cl == nil || !ready {
		return "", ErrNotPairing
	}
	code, err := cl.PairPhone(ctx, phone, true, whatsmeow.PairClientChrome, pairCodeClientName)
	if err != nil {
		return "", fmt.Errorf("request pairing code: %w", err)
	}
	c.mu.Lock()
	if c.client == cl && c.state.State == domain.SessionPairing {
		c.state.PairingCode = &code
	}
	c.mu.Unlock()
	c.log.Info("pairing code generated, type it on the phone to continue")
	return code, nil
}

// qrDataURL renders a QR code as a PNG data URL.
func qrDataURL(code string) (*string, error) {
	png, err := qrcode.Encode(code, qrcode.Medium, 256)
	if err != nil {
		return nil, err
	}
	url := "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
	return &url, nil
}

func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// setClosed records a closed connection. The QR and the pairing code of the dead
// connection go away with it: nobody must be shown a code that no longer pairs. After a
// stream replacement the fatal reason stays.
func (c *Conn) setClosed(reason string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fatal {
		return
	}
	c.state.State = domain.SessionClose
	c.state.QRDataURL = nil
	c.state.PairingCode = nil
	c.state.LastError = domain.Ptr(reason)
}

// handleEvent receives every whatsmeow event of cl. Returning false keeps whatsmeow from
// acking the message (SynchronousAck), so the server delivers it again.
func (c *Conn) handleEvent(cl waClient, evt any) bool {
	if !c.isCurrent(cl) {
		return true
	}
	ctx := c.bg
	switch e := evt.(type) {
	case *events.Message:
		if _, err := c.ingest(ctx, cl, e, sourceLive); err != nil {
			c.log.Error("failed to store incoming message", "id", e.Info.ID, "error", err)
			return false
		}
		// The phone may answer without the content either.
		if waproto.HasContent(e.Message) {
			c.messageArrived(e.Info.ID)
		}
	case *events.UndecryptableMessage:
		c.expectMessage(cl, e)
	case *events.HistorySync:
		return c.importHistory(ctx, cl, e)
	case *events.PushName:
		// Live messages carry their own name; this only keeps the contact current.
		c.savePushName(ctx, cl, e.JID.ToNonAD(), e.JIDAlt.ToNonAD(), e.NewPushName)
	case *events.Contact:
		// The owner saved, renamed or removed (nil action) a contact on the phone.
		jid, alt := e.JID.ToNonAD(), contactAltJID(e)
		if name := savedName(e.Action.GetFullName(), e.Action.GetFirstName()); name != "" {
			c.namesMu.Lock()
			c.saveContactNames(ctx, cl, jid, alt, "", name)
			c.namesMu.Unlock()
		} else {
			c.forgetSavedName(ctx, cl, jid, alt)
		}
	case *events.Receipt:
		// The owner read the chat on another device: the phone, WhatsApp Web, the desktop app.
		if e.IsFromMe && (e.Type == types.ReceiptTypeRead || e.Type == types.ReceiptTypeReadSelf) {
			c.log.Debug("read receipt from another device", "chat", e.Chat.String(), "device", e.Sender.Device, "type", string(e.Type), "messages", len(e.MessageIDs))
			c.mirrorRead(ctx, cl, e.Chat, e.Timestamp)
		}
		c.saveReceipt(e)
	case *events.MediaRetry:
		c.onMediaRetry(e)
	case *events.MarkChatAsRead:
		// The chat list action carries the last message it covers; a replayed action from a
		// full sync must not read what arrived after it.
		if !e.Action.GetRead() {
			c.mirrorUnread(ctx, cl, e.JID)
			break
		}
		readAt := e.Timestamp
		if last := e.Action.GetMessageRange().GetLastMessageTimestamp(); last > 0 {
			readAt = time.Unix(last, 0)
		}
		c.mirrorRead(ctx, cl, e.JID, readAt)
	case *events.AppStateSyncComplete:
		// The whole address book just landed in the session store, without Contact events.
		if e.Name == appstate.WAPatchCriticalUnblockLow {
			go c.syncContactNames(cl)
		}
		go c.resyncAppState(cl, e.Name)
	case *events.AppState:
		c.onAppState(e.Index, e.SyncActionValue)
	case *events.Connected:
		c.onConnected(cl)
	case *events.PairSuccess:
		c.log.Info("device paired", "platform", e.Platform)
		c.forgetAppState()
	case *events.Disconnected:
		c.log.Info("WhatsApp connection closed")
		c.setClosed("connection closed")
		c.scheduleReconnect()
	case *events.LoggedOut:
		c.onLoggedOut(cl, e)
	case *events.StreamReplaced:
		c.onStreamReplaced()
	case *events.TemporaryBan:
		c.log.Warn("account temporarily banned by WhatsApp", "reason", e.Code.String(), "expire", e.Expire)
		c.setClosed(e.String())
		c.scheduleReconnectAfter(e.Expire)
	case *events.ClientOutdated:
		c.setFatal("WhatsApp says this client version is outdated; not reconnecting", errClientOutdated)
	case *events.ConnectFailure:
		c.log.Warn("WhatsApp refused the connection", "reason", int(e.Reason), "message", e.Message)
		c.setClosed(fmt.Sprintf("connect failure %d %s", int(e.Reason), e.Message))
		c.scheduleReconnect()
	case *events.KeepAliveTimeout:
		c.onKeepAliveTimeout(cl, e)
	case *events.StreamError:
		c.log.Warn("WhatsApp stream error", "code", e.Code)
	case *events.GroupInfo:
		if e.Name != nil {
			c.nameGroup(e.JID.ToNonAD().String(), e.Name.Name)
		}
		if e.Ephemeral != nil {
			c.setTimer(e.JID.ToNonAD().String(), e.Ephemeral.DisappearingTimer, e.Timestamp)
		}
	case *events.JoinedGroup:
		c.nameGroup(e.JID.ToNonAD().String(), e.Name)
		c.setTimer(e.JID.ToNonAD().String(), e.DisappearingTimer, c.now())
	case *events.NotifyAccountReachoutTimelock:
		c.setReachout(e.IsActive, e.TimeEnforcementEnds.Time)
	}
	return true
}

// onConnected marks the session open. Group sync, the offline presence and the reachout
// check are slow network calls and run in their own goroutines, never in the handler.
func (c *Conn) onConnected(cl waClient) {
	var me *domain.SessionMe
	if jid := cl.OwnJID(); !jid.IsEmpty() {
		me = &domain.SessionMe{JID: jid.String()}
		if name := cl.PushName(); name != "" {
			me.Name = domain.Ptr(name)
		}
	}
	c.mu.Lock()
	c.reconnectAttempt = 0
	c.state = domain.SessionState{State: domain.SessionOpen, Me: me, Since: c.nowMs()}
	c.mu.Unlock()
	c.log.Info("WhatsApp connection open")
	go c.syncGroups(cl)
	go func() {
		c.syncContactNames(cl)
		c.mergeSplitChats(cl)
	}()
	go c.MarkOffline(c.bg)
	go c.refreshReachout(cl)
	go c.syncMissingAppState(cl, 0)
}

// onLoggedOut handles a logout from the phone or from WhatsApp. whatsmeow already deleted
// the device; a fresh one starts a new QR pairing.
func (c *Conn) onLoggedOut(cl waClient, e *events.LoggedOut) {
	c.log.Warn("session logged out by WhatsApp; a new pairing is needed", "reason", e.Reason.String())
	c.mu.Lock()
	c.stopReconnectLocked()
	c.state = domain.SessionState{State: domain.SessionPairing, Since: c.nowMs(), LastError: domain.Ptr(errLoggedOut)}
	c.mu.Unlock()
	go func() {
		cl.Disconnect()
		if err := c.startFresh(c.bg); err != nil {
			c.log.Error("failed to start a new pairing after logout", "error", err)
		}
	}()
}

// onStreamReplaced handles another connection taking over the same credentials. It is
// fatal: reconnecting would fight the other connection and get the device removed.
func (c *Conn) onStreamReplaced() {
	c.setFatal("WhatsApp stream replaced by another connection with the same session; not reconnecting", errStreamReplaced)
}

// setFatal closes the session for good: no reconnection until a restart or a new pairing.
func (c *Conn) setFatal(logMsg, lastError string) {
	c.log.Error(logMsg)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fatal = true
	c.stopReconnectLocked()
	c.state.State = domain.SessionClose
	c.state.QRDataURL = nil
	c.state.PairingCode = nil
	c.state.LastError = domain.Ptr(lastError)
}

// onKeepAliveTimeout recycles a connection whose keepalives keep failing, which whatsmeow
// only does by itself with EnableAutoReconnect. The reset produces a Disconnected event,
// and scheduleReconnect takes it from there.
func (c *Conn) onKeepAliveTimeout(cl waClient, e *events.KeepAliveTimeout) {
	since := time.Since(e.LastSuccess)
	if since <= keepAliveMaxFailTime {
		c.log.Warn("WhatsApp keepalive failed", "errors", e.ErrorCount)
		return
	}
	c.log.Warn("WhatsApp keepalive failing for too long; resetting the connection",
		"errors", e.ErrorCount, "sinceLastSuccess", since.Round(time.Second).String())
	cl.ResetConnection()
}

// startFresh installs a client over a new device and connects it, which starts a QR
// pairing.
func (c *Conn) startFresh(ctx context.Context) error {
	c.mu.Lock()
	factory := c.factory
	c.mu.Unlock()
	if factory == nil {
		return errors.New("session store not open")
	}
	cl, err := factory.Fresh(ctx)
	if err != nil {
		return err
	}
	if !c.install(cl) {
		return errors.New("connection closed")
	}
	return c.connectClient(cl)
}

// ForcePair unlinks the current device, deletes the saved session and connects again to
// get a new QR. The logout is best effort: without an open connection it fails and the
// old device stays in "Linked devices" until removed on the phone.
func (c *Conn) ForcePair(ctx context.Context) error {
	c.log.Warn("forcePair: unlinking the current device and forcing a new pairing")
	c.mu.Lock()
	c.stopReconnectLocked()
	previous := c.client
	// Retired before the logout: the disconnect it triggers is ignored.
	c.client = nil
	c.fatal = false
	c.state = domain.SessionState{State: domain.SessionConnecting, Since: c.nowMs()}
	c.mu.Unlock()

	if previous != nil {
		lctx, cancel := context.WithTimeout(ctx, logoutTimeout)
		err := previous.Logout(lctx)
		cancel()
		if err != nil {
			c.log.Warn("could not unlink the old device; remove it on the phone in Linked devices", "error", err)
			previous.Disconnect()
			if err := previous.DeleteSession(ctx); err != nil {
				c.log.Error("failed to delete the old session", "error", err)
			}
		}
	}
	return c.startFresh(ctx)
}

// Close ends the connection for good, at daemon shutdown: no reconnection and no logout,
// so the credentials stay valid for the next boot.
func (c *Conn) Close() {
	c.mu.Lock()
	c.closed = true
	c.stopReconnectLocked()
	cl := c.client
	c.client = nil
	container := c.container
	c.container = nil
	for _, timer := range c.missing {
		timer.Stop()
	}
	c.mu.Unlock()
	c.cancel()
	if cl != nil {
		cl.Disconnect()
	}
	if container != nil {
		if err := container.Close(); err != nil {
			c.log.Warn("failed to close session store", "error", err)
		}
	}
}

// scheduleReconnect schedules a reconnection with exponential backoff (cap 30s) and
// jitter. Nothing is scheduled after Close, after a fatal error, or when one
// is already pending.
func (c *Conn) scheduleReconnect() { c.scheduleReconnectAfter(0) }

// scheduleReconnectAfter is scheduleReconnect with a minimum delay.
func (c *Conn) scheduleReconnectAfter(minDelay time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.fatal || c.reconnectTimer != nil {
		return
	}
	c.reconnectAttempt++
	exp := min(c.reconnectAttempt, 5)
	base := min(reconnectMaxDelay, time.Second*time.Duration(1<<exp))
	jitter := time.Duration(rand.Int64N(int64(time.Second)))
	delay := max(min(reconnectMaxDelay, base+jitter), minDelay)
	c.log.Info("scheduling WhatsApp reconnection", "delay", delay.String(), "attempt", c.reconnectAttempt)
	c.reconnectTimer = time.AfterFunc(delay, func() {
		c.mu.Lock()
		c.reconnectTimer = nil
		cl := c.client
		c.mu.Unlock()
		if cl != nil {
			_ = c.connectClient(cl)
		}
	})
}

// stopReconnectLocked cancels a pending reconnection. Caller holds c.mu.
func (c *Conn) stopReconnectLocked() {
	if c.reconnectTimer != nil {
		c.reconnectTimer.Stop()
		c.reconnectTimer = nil
	}
}

// contactAltJID is the other address of an address book entry (LID for a phone, phone for
// a LID) when the entry carries it, or an empty JID.
func contactAltJID(e *events.Contact) types.JID {
	raw := e.Action.GetLidJID()
	if e.JID.Server == types.HiddenUserServer {
		raw = e.Action.GetPnJID()
	}
	if raw == "" {
		return types.EmptyJID
	}
	alt, err := types.ParseJID(raw)
	if err != nil || alt.Server == e.JID.Server {
		return types.EmptyJID
	}
	return alt.ToNonAD()
}
