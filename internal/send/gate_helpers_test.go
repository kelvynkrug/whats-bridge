package send

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"

	"github.com/kelvynkrug/whats-bridge/internal/apperr"
	"github.com/kelvynkrug/whats-bridge/internal/audit"
	"github.com/kelvynkrug/whats-bridge/internal/config"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/media/outbound"
	"github.com/kelvynkrug/whats-bridge/internal/store"
	"github.com/kelvynkrug/whats-bridge/internal/whatsapp"
)

// fakeConn is a WhatsApp connection that records calls and never touches the network.
type fakeConn struct {
	mu           sync.Mutex
	calls        []string
	texts        []string
	textMentions [][]string
	textQuoted   []bool
	quota        *domain.NewChatQuota
	quotaErr     error
	reachout     bool
	participants []domain.GroupParticipant
	quotes       map[string]*whatsapp.QuoteRef
	lids         map[string]string
	// pnForLID, when set, answers OtherAddress for a LID before the reverse of lids, to
	// build a mapping that is not symmetric.
	pnForLID   map[string]string
	sendErr    error
	profileErr error
	// lookups answers LookupPhone by JID; a number left out is registered as it is.
	lookups   map[string]domain.PhoneLookup
	lookupErr error
	// onLookup, when set, runs before LookupPhone answers.
	onLookup    func(ctx context.Context)
	lookedUp    []string
	profileFail string
	// labels are the ids on the only chat LabelChat is used with, labelled its calls.
	labels   map[string]bool
	labelErr error
	labelled []string
	// reactions are the calls of React.
	reactErr  error
	reactions []string
	// createdLabels are the names CreateLabels was asked for.
	createdLabels []string
	// sendStarted, when set, receives each text right before SendText returns.
	sendStarted chan string
	forgetErr   error
	// record, when set, stores each sent text like the real connection does.
	record func(chatJID, id, text string)
}

func (f *fakeConn) BuildQuoted(messageID string) (*whatsapp.QuoteRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.quotes[messageID], nil
}

func (f *fakeConn) ContextInfo(_ *whatsapp.QuoteRef, _ string, _ []string) *waE2E.ContextInfo {
	return &waE2E.ContextInfo{}
}

func (f *fakeConn) SendText(_ context.Context, chatJID string, text string, quoted *whatsapp.QuoteRef, mentions []string) (string, error) {
	f.mu.Lock()
	if f.sendErr != nil {
		err := f.sendErr
		f.mu.Unlock()
		return "", err
	}
	f.calls = append(f.calls, "text "+text)
	f.texts = append(f.texts, text)
	f.textMentions = append(f.textMentions, mentions)
	f.textQuoted = append(f.textQuoted, quoted != nil)
	id := fmt.Sprintf("id-%d", len(f.texts))
	ch, record := f.sendStarted, f.record
	f.mu.Unlock()
	if record != nil {
		record(chatJID, id, text)
	}
	if ch != nil {
		ch <- text
	}
	return id, nil
}

func (f *fakeConn) SendMessage(_ context.Context, _ string, _ *waE2E.Message) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "media")
	return "id-media", nil
}

func (f *fakeConn) MarkOffline(context.Context) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "offline")
}

func (f *fakeConn) EditMessage(_ context.Context, chatJID, messageID, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf("edit %s %s %s", chatJID, messageID, text))
	return nil
}

func (f *fakeConn) DeleteMessage(_ context.Context, chatJID, messageID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf("delete %s %s", chatJID, messageID))
	return nil
}

func (f *fakeConn) GetGroupParticipants(context.Context, string, bool, time.Duration) ([]domain.GroupParticipant, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.participants, nil
}

func (f *fakeConn) NewChatQuota(context.Context) (*domain.NewChatQuota, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.quota, f.quotaErr
}

func (f *fakeConn) SetTyping(_ context.Context, chatJID string, typing bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf("typing:%s:%v", chatJID, typing))
	return nil
}

func (f *fakeConn) OtherAddress(_ context.Context, jid string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if pn, ok := f.pnForLID[jid]; ok {
		return pn
	}
	if lid, ok := f.lids[jid]; ok {
		return lid
	}
	for pn, lid := range f.lids {
		if lid == jid {
			return pn
		}
	}
	return ""
}

func (f *fakeConn) CanonicalChat(_ context.Context, jid string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if lid, ok := f.lids[jid]; ok {
		return lid
	}
	return jid
}

func (f *fakeConn) LookupPhone(ctx context.Context, jid string) (domain.PhoneLookup, error) {
	if f.onLookup != nil {
		f.onLookup(ctx)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookedUp = append(f.lookedUp, jid)
	if f.lookupErr != nil {
		return domain.PhoneLookup{}, f.lookupErr
	}
	if l, ok := f.lookups[jid]; ok {
		return l, nil
	}
	return domain.PhoneLookup{Registered: true, JID: jid}, nil
}

func (f *fakeConn) CreateLabels(_ context.Context, names []string) ([]domain.Label, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.labelErr != nil {
		return nil, f.labelErr
	}
	f.createdLabels = append(f.createdLabels, names...)
	var out []domain.Label
	for i, name := range names {
		out = append(out, domain.Label{ID: fmt.Sprint(100 + i), Name: name})
	}
	return out, nil
}

func (f *fakeConn) React(ctx context.Context, chatJID, messageID, emoji string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.reactErr != nil {
		return f.reactErr
	}
	f.reactions = append(f.reactions, chatJID+" "+messageID+" "+emoji)
	return nil
}

func (f *fakeConn) LabelChat(_ context.Context, chatJID string, add, remove []string) (domain.LabelChange, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.labelled = append(f.labelled, fmt.Sprintf("%s +%s -%s", chatJID, strings.Join(add, ","), strings.Join(remove, ",")))
	change := domain.LabelChange{ChatJID: chatJID}
	if f.labelErr != nil {
		return change, f.labelErr
	}
	if f.labels == nil {
		f.labels = map[string]bool{}
	}
	for _, id := range add {
		if !f.labels[id] {
			f.labels[id] = true
			change.Added = append(change.Added, id)
		}
	}
	for _, id := range remove {
		if f.labels[id] {
			delete(f.labels, id)
			change.Removed = append(change.Removed, id)
		}
	}
	return change, nil
}

func (f *fakeConn) ForgetContact(_ context.Context, addresses ...string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.forgetErr != nil {
		return f.forgetErr
	}
	f.calls = append(f.calls, "forget "+strings.Join(addresses, " "))
	return nil
}

func (f *fakeConn) ReachoutBlocked() (bool, *int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reachout, nil
}

func (f *fakeConn) Profile(context.Context) (domain.ProfileSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.profileErr != nil {
		return domain.ProfileSnapshot{}, f.profileErr
	}
	return domain.ProfileSnapshot{Name: domain.Ptr("Atual"), About: domain.Ptr("Recado atual"), HasPhoto: true}, nil
}

func (f *fakeConn) SetProfileName(_ context.Context, name string) error {
	return f.profileCall("name " + name)
}

func (f *fakeConn) SetProfileAbout(_ context.Context, about string) error {
	return f.profileCall("about " + about)
}

func (f *fakeConn) SetProfilePhoto(_ context.Context, jpeg []byte) error {
	return f.profileCall(fmt.Sprintf("photo %d", len(jpeg)))
}

func (f *fakeConn) profileCall(call string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	field, _, _ := strings.Cut(call, " ")
	if f.profileFail == field {
		return fmt.Errorf("refused")
	}
	f.calls = append(f.calls, "profile "+call)
	return nil
}

func (f *fakeConn) set(fn func(f *fakeConn)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeConn) snapshotCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeConn) sentTexts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.texts...)
}

// fakeMedia builds an empty image message without touching the disk content.
type fakeMedia struct{}

func (fakeMedia) Build(_ context.Context, _ string, _ outbound.Options) (*outbound.Media, error) {
	return &outbound.Media{Message: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}}, nil
}

// gateEnv is a gate on a real temporary store with a fake connection.
type gateEnv struct {
	t     *testing.T
	dir   string
	store *store.Store
	conn  *fakeConn
	cfg   *config.Config
	gate  *Gate
}

func testConfig(t *testing.T, dir string) *config.Config {
	t.Helper()
	// An empty window (00:00-00:00) is never quiet hours: tests do not depend on the clock.
	qh, err := config.ParseQuietHours("00:00-00:00")
	if err != nil {
		t.Fatal(err)
	}
	return &config.Config{
		Home:              dir,
		BlocklistPath:     filepath.Join(dir, "blocklist.json"),
		QuietHours:        qh,
		SendMaxDelay:      200 * time.Millisecond,
		DraftTTL:          time.Minute,
		SendsPerHour:      100,
		SendsPerDay:       100,
		NewContactsPerDay: 10,
		ChatMinInterval:   0,
	}
}

// newGateEnv builds a gate; adjust tweaks the config before the gate is created.
func newGateEnv(t *testing.T, adjust func(c *config.Config)) *gateEnv {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "wa.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig(t, dir)
	if adjust != nil {
		adjust(cfg)
	}
	conn := &fakeConn{quotes: map[string]*whatsapp.QuoteRef{}}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	g := NewGate(Deps{
		Conn:   conn,
		Store:  st,
		Audit:  audit.New(st, log),
		Config: cfg,
		Media:  fakeMedia{},
		Log:    log,
	})
	// Registered after the store: runs first, so no send writes to a closed database.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = g.Shutdown(ctx)
	})
	return &gateEnv{t: t, dir: dir, store: st, conn: conn, cfg: cfg, gate: g}
}

// knownContact records a contact the user talked to a second ago.
func (e *gateEnv) knownContact(jid, name string) {
	e.t.Helper()
	at := time.Now().UnixMilli() - 1000
	if err := e.store.UpsertContact(domain.ContactRecord{JID: jid, PushName: domain.Ptr(name), LastInboundAt: &at}); err != nil {
		e.t.Fatal(err)
	}
}

// pastSend records a finished send, to fill the counters.
func (e *gateEnv) pastSend(chatJID string, startedAt int64, firstContact bool) {
	e.t.Helper()
	err := e.store.InsertSend(store.SendRecord{
		SendID: fmt.Sprintf("s-%d-%s", time.Now().UnixNano(), chatJID), ChatJID: chatJID, Agent: domain.Ptr("test"),
		StartedAt: startedAt, FinishedAt: domain.Ptr(startedAt + 1000), Stage: "done",
		BubblesTotal: domain.Ptr(1), BubblesSent: domain.Ptr(1), MessageIDsJSON: domain.Ptr("[]"), FirstContact: firstContact,
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

// message stores a message sent minutesAgo.
func (e *gateEnv) message(id, chat string, minutesAgo float64, adjust func(m *domain.StoredMessage)) {
	e.t.Helper()
	m := domain.StoredMessage{
		ID: id, ChatJID: chat, FromMe: true, TS: time.Now().UnixMilli() - int64(minutesAgo*60_000),
		Type: domain.TypeText, Text: domain.Ptr("text of " + id), MediaState: domain.MediaNone,
	}
	if adjust != nil {
		adjust(&m)
	}
	if err := e.store.UpsertMessage(m, `{"key":{"id":"`+id+`"}}`); err != nil {
		e.t.Fatal(err)
	}
}

func (e *gateEnv) draft(to, text string) domain.SendDraft {
	e.t.Helper()
	d, err := e.gate.Draft(context.Background(), domain.DraftInput{To: to, Text: domain.Ptr(text)}, "test")
	if err != nil {
		e.t.Fatalf("draft: %v", err)
	}
	return d
}

func (e *gateEnv) draftStatus(token string) store.DraftStatus {
	e.t.Helper()
	d, err := e.store.GetDraft(token)
	if err != nil || d == nil {
		e.t.Fatalf("draft not found: %v", err)
	}
	return d.Status
}

func (e *gateEnv) send(id string) *store.SendRecord {
	e.t.Helper()
	s, err := e.store.GetSend(id)
	if err != nil || s == nil {
		e.t.Fatalf("send %s not found: %v", id, err)
	}
	return s
}

// waitSend waits for a background send to reach a final stage and returns it.
func (e *gateEnv) waitSend(id string) string {
	e.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		switch st := e.send(id).Stage; st {
		case "done", "failed", "cancelled":
			return st
		}
		time.Sleep(20 * time.Millisecond)
	}
	e.t.Fatalf("send %s did not finish", id)
	return ""
}

// wantCode asserts err is an *apperr.Error with code and returns it.
func wantCode(t *testing.T, err error, code string) *apperr.Error {
	t.Helper()
	ae, ok := apperr.As(err)
	if !ok {
		t.Fatalf("want %s, got %v", code, err)
	}
	if ae.Code != code {
		t.Fatalf("want %s, got %s (%s)", code, ae.Code, ae.Message)
	}
	return ae
}

// wantRateLimited asserts a RATE_LIMITED with the given scope and returns the detail.
func wantRateLimited(t *testing.T, err error, scope string) map[string]any {
	t.Helper()
	ae := wantCode(t, err, "RATE_LIMITED")
	if ae.Status != 429 {
		t.Fatalf("status %d", ae.Status)
	}
	detail := ae.Detail.(map[string]any)
	if detail["scope"] != scope {
		t.Fatalf("want scope %s, got %v", scope, detail["scope"])
	}
	return detail
}
