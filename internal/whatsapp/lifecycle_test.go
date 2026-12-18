package whatsapp

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

var (
	connectedEvent = events.Connected{}
	reachoutEnded  = events.NotifyAccountReachoutTimelock{IsActive: false}
)

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// waitFor polls cond until it holds or two seconds pass.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// pairHarness is a connection with a factory of fake clients and the old client installed.
func pairHarness(t *testing.T, old *fakeClient, fresh ...*fakeClient) (*Conn, *fakeFactory) {
	t.Helper()
	factory := &fakeFactory{fresh: fresh}
	c := New(Deps{Store: newFakeStore(), MediaDir: t.TempDir()})
	c.factory = factory
	if !c.install(old) {
		t.Fatal("install failed")
	}
	t.Cleanup(c.Close)
	return c, factory
}

func TestForcePairUnlinksBeforeNewQR(t *testing.T) {
	old := newFakeClient("old")
	fresh := newFakeClient("new")
	fresh.session = false
	c, _ := pairHarness(t, old, fresh)
	if err := c.ForcePair(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := old.Calls(); !slices.Equal(got, []string{"old:logout"}) {
		t.Errorf("old client calls %v (logout disconnects and deletes by itself)", got)
	}
	if got := fresh.Calls(); !slices.Equal(got, []string{"new:qr", "new:connect"}) {
		t.Errorf("new client calls %v", got)
	}
	if c.SessionState().State != domain.SessionConnecting {
		t.Errorf("state %s", c.SessionState().State)
	}
	if !c.isCurrent(fresh) {
		t.Error("the new client must be current")
	}
}

func TestForcePairContinuesWhenLogoutFails(t *testing.T) {
	old := newFakeClient("old")
	old.logoutErr = errors.New("connection closed")
	fresh := newFakeClient("new")
	fresh.session = false
	c, _ := pairHarness(t, old, fresh)
	if err := c.ForcePair(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := old.Calls(); !slices.Equal(got, []string{"old:logout", "old:disconnect", "old:delete"}) {
		t.Errorf("old client calls %v", got)
	}
	if got := fresh.Calls(); !slices.Equal(got, []string{"new:qr", "new:connect"}) {
		t.Errorf("new client calls %v", got)
	}
}

func TestEventsOfRetiredClientAreIgnored(t *testing.T) {
	old := newFakeClient("old")
	fresh := newFakeClient("new")
	c, _ := pairHarness(t, old, fresh)
	if err := c.ForcePair(context.Background()); err != nil {
		t.Fatal(err)
	}
	old.emit(&events.Disconnected{})
	c.mu.Lock()
	pending := c.reconnectTimer != nil
	c.mu.Unlock()
	if pending {
		t.Error("a retired client's disconnect must not schedule a reconnection")
	}
	if !old.emit(textEvent("x", ana, ana, "oi", time.Now())) {
		t.Error("ignored events still report success")
	}
	if m, _ := c.store.GetMessage("x"); m != nil {
		t.Error("a retired client's message must be ignored")
	}
}

func TestQRPairingFlow(t *testing.T) {
	old := newFakeClient("old")
	c, _ := pairHarness(t, old)
	cl := newFakeClient("qr")
	cl.session = false
	cl.qr = make(chan whatsmeow.QRChannelItem, 4)
	c.install(cl)
	if err := c.connectClient(cl); err != nil {
		t.Fatal(err)
	}
	cl.qr <- whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventCode, Code: "2@abc,def"}
	waitFor(t, "pairing state", func() bool { return c.SessionState().State == domain.SessionPairing })
	s := c.SessionState()
	if s.QRDataURL == nil || !strings.HasPrefix(*s.QRDataURL, "data:image/png;base64,") {
		t.Errorf("QR not published: %+v", s)
	}

	cl.qr <- whatsmeow.QRChannelTimeout
	waitFor(t, "close after QR timeout", func() bool { return c.SessionState().State == domain.SessionClose })
	if c.SessionState().QRDataURL != nil {
		t.Error("the dead QR must go away")
	}
	c.mu.Lock()
	pending := c.reconnectTimer != nil
	c.mu.Unlock()
	if !pending {
		t.Error("a QR timeout schedules a new round")
	}
	close(cl.qr)
}

func TestPairCodeNeedsAPairingRound(t *testing.T) {
	old := newFakeClient("old")
	c, _ := pairHarness(t, old)
	if _, err := c.PairCode(context.Background(), "5511999998888"); !errors.Is(err, ErrNotPairing) {
		t.Fatalf("err = %v, want ErrNotPairing", err)
	}
	if slices.ContainsFunc(old.Calls(), func(s string) bool { return strings.Contains(s, "pairphone") }) {
		t.Error("asked WhatsApp for a code with no pairing round")
	}
}

func TestPairCodeLivesUntilTheRoundEnds(t *testing.T) {
	old := newFakeClient("old")
	c, _ := pairHarness(t, old)
	cl := newFakeClient("qr")
	cl.session = false
	cl.qr = make(chan whatsmeow.QRChannelItem, 4)
	cl.pairCode = "ABCD-EFGH"
	c.install(cl)
	if err := c.connectClient(cl); err != nil {
		t.Fatal(err)
	}
	cl.qr <- whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventCode, Code: "2@abc,def"}
	waitFor(t, "pairing state", func() bool { return c.SessionState().QRDataURL != nil })

	code, err := c.PairCode(context.Background(), "5511999998888")
	if err != nil || code != "ABCD-EFGH" {
		t.Fatalf("code %q err %v", code, err)
	}
	cl.mu.Lock()
	phone := cl.pairedPhone
	cl.mu.Unlock()
	if phone != "5511999998888" || !slices.Contains(cl.Calls(), "qr:pairphone:"+pairCodeClientName) {
		t.Errorf("phone %q calls %v", phone, cl.Calls())
	}
	if s := c.SessionState(); str(s.PairingCode) != "ABCD-EFGH" {
		t.Errorf("code not in the session state: %+v", s)
	}

	cl.qr <- whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventCode, Code: "2@ghi,jkl"}
	waitFor(t, "new QR", func() bool { s := c.SessionState(); return s.QRDataURL != nil && str(s.PairingCode) != "" })

	cl.qr <- whatsmeow.QRChannelTimeout
	waitFor(t, "close after QR timeout", func() bool { return c.SessionState().State == domain.SessionClose })
	if c.SessionState().PairingCode != nil {
		t.Error("the code of a dead round must go away")
	}
	close(cl.qr)
}

func TestPairCodeReportsWhatsAppError(t *testing.T) {
	old := newFakeClient("old")
	c, _ := pairHarness(t, old)
	c.mu.Lock()
	c.state = domain.SessionState{State: domain.SessionPairing, QRDataURL: domain.Ptr("data:")}
	c.mu.Unlock()
	old.pairErr = errors.New("400 bad request")
	if _, err := c.PairCode(context.Background(), "5511999998888"); err == nil || errors.Is(err, ErrNotPairing) {
		t.Fatalf("err = %v", err)
	}
	if c.SessionState().PairingCode != nil {
		t.Error("a failed request must not store a code")
	}
}

func TestConnectedOpensSession(t *testing.T) {
	old := newFakeClient("old")
	c, _ := pairHarness(t, old)
	c.setClosed("boom")
	old.emit(&connectedEvent)
	s := c.SessionState()
	if s.State != domain.SessionOpen || s.Me == nil || s.Me.JID != "5551900000000@s.whatsapp.net" || str(s.Me.Name) != "Eu" || s.LastError != nil {
		t.Errorf("state %+v", s)
	}
	waitFor(t, "offline presence on connect", func() bool { return slices.Contains(old.Calls(), "unavailable") })
}

func TestDisconnectedSchedulesReconnect(t *testing.T) {
	old := newFakeClient("old")
	c, _ := pairHarness(t, old)
	old.emit(&events.Disconnected{})
	s := c.SessionState()
	if s.State != domain.SessionClose || str(s.LastError) != "connection closed" {
		t.Errorf("state %+v", s)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reconnectTimer == nil || c.reconnectAttempt != 1 {
		t.Error("reconnection must be scheduled")
	}
}

func TestStreamReplacedIsFatal(t *testing.T) {
	old := newFakeClient("old")
	c, _ := pairHarness(t, old)
	old.emit(&events.StreamReplaced{})
	old.emit(&events.Disconnected{})
	s := c.SessionState()
	if s.State != domain.SessionClose || str(s.LastError) != errStreamReplaced {
		t.Errorf("state %+v", s)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reconnectTimer != nil {
		t.Error("no reconnection after the stream was replaced")
	}
}

func TestClientOutdatedIsFatal(t *testing.T) {
	old := newFakeClient("old")
	c, _ := pairHarness(t, old)
	old.emit(&events.ClientOutdated{})
	old.emit(&events.Disconnected{})
	s := c.SessionState()
	if s.State != domain.SessionClose || str(s.LastError) != errClientOutdated {
		t.Errorf("state %+v", s)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reconnectTimer != nil {
		t.Error("no reconnection loop after WhatsApp rejects the client version")
	}
}

func TestKeepAliveTimeoutResetsStaleConnection(t *testing.T) {
	old := newFakeClient("old")
	c, _ := pairHarness(t, old)
	old.emit(&connectedEvent)
	old.reset()

	old.emit(&events.KeepAliveTimeout{ErrorCount: 1, LastSuccess: time.Now().Add(-time.Minute)})
	if slices.Contains(old.Calls(), "old:reset") {
		t.Fatal("a recent keepalive success must not reset the connection")
	}

	old.emit(&events.KeepAliveTimeout{ErrorCount: 8, LastSuccess: time.Now().Add(-keepAliveMaxFailTime - time.Second)})
	if !slices.Contains(old.Calls(), "old:reset") {
		t.Fatal("keepalives failing past the limit must reset the connection")
	}
	// whatsmeow follows ResetConnection with Disconnected.
	old.emit(&events.Disconnected{})
	if c.SessionState().State != domain.SessionClose {
		t.Errorf("state %+v", c.SessionState())
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reconnectTimer == nil {
		t.Error("the reset must lead to a scheduled reconnection")
	}
}

func TestWALogLevel(t *testing.T) {
	cases := []struct {
		logLevel      string
		protocolDebug bool
		want          slog.Level
	}{
		{"info", false, slog.LevelWarn},
		{"debug", false, slog.LevelInfo},
		{"info", true, slog.LevelDebug},
		{"debug", true, slog.LevelDebug},
	}
	for _, tc := range cases {
		if got := waLogLevel(tc.logLevel, tc.protocolDebug); got != tc.want {
			t.Errorf("waLogLevel(%q, %v) = %v, want %v", tc.logLevel, tc.protocolDebug, got, tc.want)
		}
	}
}

func TestLoggedOutStartsNewPairing(t *testing.T) {
	old := newFakeClient("old")
	fresh := newFakeClient("new")
	fresh.session = false
	c, _ := pairHarness(t, old, fresh)
	old.emit(&events.LoggedOut{Reason: events.ConnectFailureLoggedOut})
	s := c.SessionState()
	if s.State != domain.SessionPairing || str(s.LastError) != errLoggedOut {
		t.Errorf("state %+v", s)
	}
	waitFor(t, "fresh client connect", func() bool { return slices.Contains(fresh.Calls(), "new:connect") })
	if !slices.Contains(old.Calls(), "old:disconnect") {
		t.Error("old client must be disconnected")
	}
}

func TestReconnectBackoffIsCapped(t *testing.T) {
	old := newFakeClient("old")
	c, _ := pairHarness(t, old)
	c.mu.Lock()
	c.reconnectAttempt = 40
	c.mu.Unlock()
	c.scheduleReconnect()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reconnectTimer == nil {
		t.Fatal("timer not scheduled")
	}
	c.stopReconnectLocked()
}

func TestSessionStoreOpensWithModernc(t *testing.T) {
	// "%" and "#" break a "file:" URI DSN; the path must be used as is.
	dir := filepath.Join(t.TempDir(), "state %41 #1")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "session.db")
	container, err := openSessionStore(context.Background(), path, newWALogger(slog.New(slog.DiscardHandler), slog.LevelWarn))
	if err != nil {
		t.Fatal(err)
	}
	defer container.Close()
	device, err := container.GetFirstDevice(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if device.ID != nil {
		t.Error("a new session store has no paired device")
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("session store not created at the configured path: %v", err)
	}
	db, err := sql.Open("sqlite", sessionDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var fk int
	var mode string
	if err := db.QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		t.Errorf("foreign keys %d %v", fk, err)
	}
	if err := db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Errorf("journal mode %q %v", mode, err)
	}
}

func TestProfileReadsAndChangesTheOwnAccount(t *testing.T) {
	cl := newFakeClient("me")
	cl.about, cl.pictureID = "Recado", "123"
	c, _ := pairHarness(t, cl)
	ctx := context.Background()
	p, err := c.Profile(ctx)
	if err != nil || str(p.Name) != "Eu" || str(p.About) != "Recado" || !p.HasPhoto {
		t.Fatalf("profile %+v err %v", p, err)
	}
	if err := c.SetProfileName(ctx, "Ocho"); err != nil {
		t.Fatal(err)
	}
	if err := c.SetProfileAbout(ctx, "Oi"); err != nil {
		t.Fatal(err)
	}
	if err := c.SetProfilePhoto(ctx, []byte{1, 2, 3}); err != nil {
		t.Fatal(err)
	}
	want := []string{"me:userinfo", "me:name:Ocho", "me:about:Oi", "me:photo::3"}
	if got := cl.Calls(); !slices.Equal(got, want) {
		t.Errorf("calls %v, want %v (an empty target sets the account's own photo)", got, want)
	}
}
