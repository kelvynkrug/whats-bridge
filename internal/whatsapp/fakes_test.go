package whatsapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/store"
)

// fakeStore is an in-memory Store with the semantics of the SQLite store that the
// connection relies on: insert-if-new, unread as a delta, authorship rules for changes.
type fakeStore struct {
	mu           sync.Mutex
	messages     map[string]*domain.StoredMessage
	raw          map[string]string
	order        []string
	chats        map[string]*domain.ChatSummary
	contacts     map[string]*domain.ContactRecord
	participants map[string][]domain.GroupParticipant
	syncedAt     map[string]int64
	media        map[string]domain.MediaFiles
	failInsert   error
	receipts     []savedReceipt
	timers       map[string]chatTimer
	labels       map[string]string
	marks        map[string]domain.ChatMark
	markedAt     map[string]int64
	synced       map[string]bool
}

type savedReceipt struct {
	ids  []string
	read bool
	at   int64
}

type chatTimer struct {
	seconds uint32
	setAt   int64
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		messages:     map[string]*domain.StoredMessage{},
		raw:          map[string]string{},
		chats:        map[string]*domain.ChatSummary{},
		contacts:     map[string]*domain.ContactRecord{},
		participants: map[string][]domain.GroupParticipant{},
		syncedAt:     map[string]int64{},
		media:        map[string]domain.MediaFiles{},
		timers:       map[string]chatTimer{},
		labels:       map[string]string{},
		marks:        map[string]domain.ChatMark{},
		markedAt:     map[string]int64{},
		synced:       map[string]bool{},
	}
}

func markKey(m domain.ChatMark) string { return m.ChatJID + "|" + string(m.Kind) + "|" + m.LabelID }

func (s *fakeStore) HasChat(jids ...string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(jids, func(jid string) bool { return s.chats[jid] != nil }), nil
}

func (s *fakeStore) KnowsContact(jids ...string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(jids, func(jid string) bool { return s.chats[jid] != nil || s.contacts[jid] != nil }), nil
}

func (s *fakeStore) SaveLabel(l domain.Label, deleted bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.labels[l.ID] = l.Name
	if deleted {
		delete(s.labels, l.ID)
	}
	return nil
}

func (s *fakeStore) SaveChatMarks(marks ...domain.ChatMark) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range marks {
		s.marks[markKey(m)] = m
		s.markedAt[markKey(m)] = time.Now().UnixMilli()
	}
	return nil
}

func (s *fakeStore) SaveSentMarks(sentAt int64, marks ...domain.ChatMark) error {
	s.mu.Lock()
	marks = slices.DeleteFunc(slices.Clone(marks), func(m domain.ChatMark) bool { return s.markedAt[markKey(m)] > sentAt })
	s.mu.Unlock()
	return s.SaveChatMarks(marks...)
}

func (s *fakeStore) ChatMarks(jids ...string) ([]domain.ChatMark, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.ChatMark
	for _, m := range s.marks {
		if slices.Contains(jids, m.ChatJID) {
			out = append(out, m)
		}
	}
	return out, nil
}

func (s *fakeStore) ReplaceAppState(snap store.AppStateSnapshot) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, m := range s.marks {
		if slices.Contains(snap.Kinds, m.Kind) {
			delete(s.marks, k)
		}
	}
	for _, m := range snap.Marks {
		s.marks[markKey(m)] = m
	}
	for _, l := range snap.Labels {
		s.labels[l.ID] = l.Name
	}
	s.synced[snap.Name] = true
	return nil
}

func (s *fakeStore) AppStateSynced(name string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.synced[name], nil
}

func (s *fakeStore) ForgetAppState(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.synced, name)
	return nil
}

// mark returns the value of a mark, or -99 when there is none.
func (s *fakeStore) mark(jid string, kind domain.MarkKind, label string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m, ok := s.marks[markKey(domain.ChatMark{ChatJID: jid, Kind: kind, LabelID: label})]; ok {
		return m.Value
	}
	return -99
}

func (s *fakeStore) SaveReceipt(ids []string, read bool, at int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.receipts = append(s.receipts, savedReceipt{ids: ids, read: read, at: at})
	return nil
}

func (s *fakeStore) SetChatTimer(chatJID string, seconds uint32, setAt int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.timers[chatJID].setAt <= setAt {
		s.timers[chatJID] = chatTimer{seconds: seconds, setAt: setAt}
	}
	return nil
}

func (s *fakeStore) ChatTimer(chatJID, other string) (uint32, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.timers[chatJID]
	if o := s.timers[other]; o.setAt > t.setAt {
		t = o
	}
	return t.seconds, t.setAt, nil
}

func (s *fakeStore) OldestMessage(chatJID string) (*domain.StoredMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var oldest *domain.StoredMessage
	for _, m := range s.messages {
		if m.ChatJID == chatJID && (oldest == nil || m.TS < oldest.TS) {
			cp := *m
			oldest = &cp
		}
	}
	return oldest, nil
}

func (s *fakeStore) InsertMessageIfNew(m domain.StoredMessage, rawJSON string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failInsert != nil {
		return false, s.failInsert
	}
	if _, ok := s.messages[m.ID]; ok {
		return false, nil
	}
	s.messages[m.ID] = &m
	s.raw[m.ID] = rawJSON
	s.order = append(s.order, m.ID)
	return true, nil
}

func (s *fakeStore) UpsertMessage(m domain.StoredMessage, rawJSON string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.messages[m.ID]; ok {
		if old.DeletedAt != nil {
			return nil
		}
		if old.EditedAt != nil {
			m.Text, m.Caption, m.EditedAt = old.Text, old.Caption, old.EditedAt
		}
	} else {
		s.order = append(s.order, m.ID)
	}
	s.messages[m.ID] = &m
	s.raw[m.ID] = rawJSON
	return nil
}

func (s *fakeStore) GetMessage(id string) (*domain.StoredMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.messages[id]
	if !ok {
		return nil, nil
	}
	cp := *m
	return &cp, nil
}

func (s *fakeStore) GetRawJSON(id string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.raw[id], nil
}

func (s *fakeStore) ListMessages(chatJID string, limit int, since *int64) ([]domain.StoredMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.StoredMessage
	for _, id := range s.order {
		if m, ok := s.messages[id]; ok && m.ChatJID == chatJID {
			out = append(out, *m)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].TS > out[j].TS })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *fakeStore) phoneFor(jid string) string {
	if c, ok := s.contacts[jid]; ok && c.PhoneJID != nil {
		return *c.PhoneJID
	}
	return jid
}

func (s *fakeStore) ApplyMessageChange(c domain.MessageChange) (store.MessageChangeResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.messages[c.TargetID]
	if !ok {
		return store.MessageChangeResult{Outcome: store.ChangeMissing}, nil
	}
	ignored := store.MessageChangeResult{Outcome: store.ChangeIgnored}
	if m.ChatJID != c.ChatJID || m.DeletedAt != nil {
		return ignored, nil
	}
	same := false
	if m.FromMe {
		same = c.FromMe
	} else if !c.FromMe && c.SenderJID != nil && m.SenderJID != nil {
		same = *m.SenderJID == *c.SenderJID || s.phoneFor(*m.SenderJID) == s.phoneFor(*c.SenderJID)
	}
	if !same {
		if c.Kind != "revoke" || !strings.HasSuffix(m.ChatJID, "@g.us") {
			return ignored, nil
		}
		if !c.FromMe {
			if c.SenderJID == nil {
				return ignored, nil
			}
			admin := false
			for _, p := range s.participants[m.ChatJID] {
				if p.IsAdmin && (p.JID == *c.SenderJID || (p.PhoneJID != nil && *p.PhoneJID == s.phoneFor(*c.SenderJID))) {
					admin = true
				}
			}
			if !admin {
				return ignored, nil
			}
		}
	}
	at := c.At
	if c.Kind == "edit" {
		if c.Text == nil {
			return ignored, nil
		}
		m.Text = c.Text
		if m.HasMedia {
			m.Caption = c.Caption
		}
		m.EditedAt = &at
		return store.MessageChangeResult{Outcome: store.ChangeApplied}, nil
	}
	result := store.MessageChangeResult{Outcome: store.ChangeApplied}
	if f, ok := s.media[c.TargetID]; ok {
		result.MediaFiles = &f
		delete(s.media, c.TargetID)
	}
	m.Text, m.Caption, m.QuotedText = nil, nil, nil
	m.HasMedia, m.MediaState, m.DeletedAt = false, domain.MediaNone, &at
	return result, nil
}

func (s *fakeStore) ListStoredMessageChanges() ([]store.StoredMessageChange, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []store.StoredMessageChange
	for _, id := range s.order {
		m, ok := s.messages[id]
		if !ok || m.Type != domain.TypeUnknown {
			continue
		}
		var probe struct {
			Message struct {
				ProtocolMessage *struct {
					Type any `json:"type"`
				} `json:"protocolMessage"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(s.raw[id]), &probe) != nil || probe.Message.ProtocolMessage == nil {
			continue
		}
		switch probe.Message.ProtocolMessage.Type {
		case "REVOKE", "MESSAGE_EDIT", float64(0), float64(14):
			out = append(out, store.StoredMessageChange{ID: id, RawJSON: s.raw[id]})
		}
	}
	return out, nil
}

func (s *fakeStore) DropMessage(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.messages, id)
	delete(s.raw, id)
	s.order = slices.DeleteFunc(s.order, func(x string) bool { return x == id })
	return nil
}

func (s *fakeStore) UpsertChat(c domain.ChatSummary) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, ok := s.chats[c.JID]
	if !ok {
		cp := c
		s.chats[c.JID] = &cp
		return nil
	}
	if c.Name != nil {
		old.Name = c.Name
	}
	old.IsGroup = c.IsGroup
	if c.LastMessageAt != nil && (old.LastMessageAt == nil || *c.LastMessageAt > *old.LastMessageAt) {
		old.LastMessageAt = c.LastMessageAt
	}
	old.UnreadCount += c.UnreadCount
	return nil
}

func (s *fakeStore) ClearUnread(chatJID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.chats[chatJID]; ok {
		c.UnreadCount = 0
	}
	return nil
}

func (s *fakeStore) ReadUpTo(chatJID string, readAt int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.chats[chatJID]
	if !ok {
		return nil
	}
	after := 0
	for _, m := range s.messages {
		if m.ChatJID == chatJID && !m.FromMe && m.TS > readAt && m.Type != domain.TypeReaction && m.Type != domain.TypeUnknown {
			after++
		}
	}
	c.UnreadCount = min(c.UnreadCount, after)
	return nil
}

func (s *fakeStore) MarkUnread(chatJID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.chats[chatJID]; ok && c.UnreadCount == 0 {
		c.UnreadCount = 1
	}
	return nil
}

func (s *fakeStore) ListDirectPhoneChats() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for jid, ch := range s.chats {
		if !ch.IsGroup && strings.HasSuffix(jid, "@s.whatsapp.net") {
			out = append(out, jid)
		}
	}
	return out, nil
}

func (s *fakeStore) MergeChat(from, to string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, m := range s.messages {
		if m.ChatJID == from {
			m.ChatJID = to
			n++
		}
	}
	if old, ok := s.chats[from]; ok {
		if cur, ok := s.chats[to]; ok {
			cur.UnreadCount += old.UnreadCount
			if cur.Name == nil {
				cur.Name = old.Name
			}
		} else {
			cp := *old
			cp.JID = to
			s.chats[to] = &cp
		}
		delete(s.chats, from)
	}
	return n, nil
}

func (s *fakeStore) FillMissingSenderNames() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, m := range s.messages {
		if m.FromMe || m.SenderName != nil || m.SenderJID == nil {
			continue
		}
		if c, ok := s.contacts[*m.SenderJID]; ok && c.PushName != nil {
			name := *c.PushName
			m.SenderName = &name
			n++
		}
	}
	return n, nil
}

func (s *fakeStore) UpsertContact(c domain.ContactRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, ok := s.contacts[c.JID]
	if !ok {
		cp := c
		s.contacts[c.JID] = &cp
		return nil
	}
	if c.PushName != nil {
		old.PushName = c.PushName
	}
	if c.SavedName != nil {
		old.SavedName = c.SavedName
	}
	if c.PhoneJID != nil {
		old.PhoneJID = c.PhoneJID
	}
	if c.LastInboundAt != nil {
		old.LastInboundAt = c.LastInboundAt
	}
	if c.LastOutboundAt != nil {
		old.LastOutboundAt = c.LastOutboundAt
	}
	return nil
}

func (s *fakeStore) UpsertContacts(contacts []domain.ContactRecord) error {
	for _, c := range contacts {
		if err := s.UpsertContact(c); err != nil {
			return err
		}
	}
	return nil
}

func (s *fakeStore) ClearSavedName(jids ...string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, jid := range jids {
		if c := s.contacts[jid]; c != nil {
			c.SavedName = nil
		}
	}
	return nil
}

func (s *fakeStore) KeepSavedNames(keep []string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := map[string]bool{}
	for _, jid := range keep {
		kept[jid] = true
	}
	n := 0
	for jid, c := range s.contacts {
		if c.SavedName != nil && !kept[jid] && (c.PhoneJID == nil || !kept[*c.PhoneJID]) {
			c.SavedName = nil
			n++
		}
	}
	return n, nil
}

func (s *fakeStore) ReplaceGroupParticipants(groupJID string, participants []domain.GroupParticipant, now int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.participants[groupJID] = participants
	s.syncedAt[groupJID] = now
	return nil
}

func (s *fakeStore) ListGroupParticipants(groupJID string) ([]domain.GroupParticipant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]domain.GroupParticipant(nil), s.participants[groupJID]...), nil
}

func (s *fakeStore) GroupParticipantsSyncedAt(groupJID string) (*int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if at, ok := s.syncedAt[groupJID]; ok {
		return &at, nil
	}
	return nil, nil
}

func (s *fakeStore) chat(jid string) domain.ChatSummary {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.chats[jid]; ok {
		return *c
	}
	return domain.ChatSummary{}
}

func (s *fakeStore) contact(jid string) *domain.ContactRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.contacts[jid]; ok {
		cp := *c
		return &cp
	}
	return nil
}

// fakeClient is a waClient that records calls and never touches the network.
type fakeClient struct {
	mu          sync.Mutex
	name        string
	calls       []string
	own         types.JID
	pushName    string
	session     bool
	lids        map[types.JID]types.JID
	names       map[types.JID]string
	savedNames  map[types.JID]string
	sent        []*waE2E.Message
	logoutErr   error
	connectErr  error
	presenceErr error
	qr          chan whatsmeow.QRChannelItem
	about       string
	pictureID   string
	pairCode    string
	pairErr     error
	pairedPhone string
	groupInfo   *types.GroupInfo
	groupErr    error
	groups      []*types.GroupInfo
	mex         map[string]json.RawMessage
	mexErr      error
	downloaded  whatsmeow.DownloadableMessage
	downloadDL  time.Time
	handler     whatsmeow.EventHandlerWithSuccessStatus
	// expiredPath is a direct path whose download answers 410.
	expiredPath string
	// onRetry and onHistory answer the requests made to the phone, when set.
	onRetry   func(info *types.MessageInfo, mediaKey []byte)
	onHistory func(oldest *types.MessageInfo, count int)
	onWhats   []types.IsOnWhatsAppResponse
	// The profile of any contact.
	infoErr     error
	verified    *types.VerifiedName
	business    *types.BusinessProfile
	pictureErr  error
	downloadErr error
	onInfo      func()
	onPicture   func(ctx context.Context, params *whatsmeow.GetProfilePictureParams) error
	// collections is what AppStateSnapshot reads, and patches what SendAppState received.
	collections   map[appstate.WAPatchName][]appstate.Mutation
	collectionErr error
	patches       []appstate.PatchInfo
	patchErr      error
	// onSnapshot and onPatch run before each of those calls answers, when set.
	onSnapshot func() error
	onPatch    func()
}

func (f *fakeClient) AppStateSnapshot(_ context.Context, name appstate.WAPatchName) ([]appstate.Mutation, error) {
	if f.onSnapshot != nil {
		if err := f.onSnapshot(); err != nil {
			return nil, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.collections[name], f.collectionErr
}

func (f *fakeClient) SendAppState(_ context.Context, patch appstate.PatchInfo) error {
	if f.onPatch != nil {
		f.onPatch()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.patchErr != nil {
		return f.patchErr
	}
	f.patches = append(f.patches, patch)
	return nil
}

func (f *fakeClient) SendMediaRetryReceipt(_ context.Context, info *types.MessageInfo, mediaKey []byte) error {
	f.record("retry " + info.ID + " " + info.Chat.String())
	if f.onRetry != nil {
		f.onRetry(info, mediaKey)
	}
	return nil
}

func (f *fakeClient) GenerateMessageID() types.MessageID { return "request" }

func (f *fakeClient) RequestHistory(_ context.Context, _ types.MessageID, oldest *types.MessageInfo, count int) error {
	f.record(fmt.Sprintf("history %s %s %d", oldest.ID, oldest.Chat, count))
	if f.onHistory != nil {
		f.onHistory(oldest, count)
	}
	return nil
}

func (f *fakeClient) IsOnWhatsApp(_ context.Context, phones []string) ([]types.IsOnWhatsAppResponse, error) {
	f.record("onwhatsapp " + strings.Join(phones, ","))
	return f.onWhats, nil
}

func newFakeClient(name string) *fakeClient {
	return &fakeClient{
		name:     name,
		own:      types.NewJID("5551900000000", types.DefaultUserServer),
		pushName: "Eu",
		session:  true,
		lids:     map[types.JID]types.JID{},
		mex:      map[string]json.RawMessage{},
	}
}

func (f *fakeClient) record(call string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
}

func (f *fakeClient) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeClient) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = nil
	f.sent = nil
}

func (f *fakeClient) Connect() error {
	f.record(f.name + ":connect")
	return f.connectErr
}

func (f *fakeClient) Disconnect() { f.record(f.name + ":disconnect") }

func (f *fakeClient) ResetConnection() { f.record(f.name + ":reset") }

func (f *fakeClient) Logout(context.Context) error {
	f.record(f.name + ":logout")
	return f.logoutErr
}

func (f *fakeClient) GetQRChannel(context.Context) (<-chan whatsmeow.QRChannelItem, error) {
	f.record(f.name + ":qr")
	if f.qr == nil {
		return nil, errors.New("no qr channel in this fake")
	}
	return f.qr, nil
}

func (f *fakeClient) GetUserInfo(_ context.Context, jids []types.JID) (map[types.JID]types.UserInfo, error) {
	f.record(f.name + ":userinfo")
	if f.onInfo != nil {
		f.onInfo()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[types.JID]types.UserInfo{}
	for _, j := range jids {
		out[j] = types.UserInfo{Status: f.about, PictureID: f.pictureID, VerifiedName: f.verified}
	}
	return out, f.infoErr
}

func (f *fakeClient) GetBusinessProfile(_ context.Context, jid types.JID) (*types.BusinessProfile, error) {
	f.record(f.name + ":business:" + jid.String())
	if f.business == nil {
		return nil, errors.New("missing jid in business profile")
	}
	return f.business, nil
}

func (f *fakeClient) GetProfilePictureInfo(ctx context.Context, jid types.JID, params *whatsmeow.GetProfilePictureParams) (*types.ProfilePictureInfo, error) {
	f.record(f.name + ":picture:" + jid.String() + ":" + params.ExistingID)
	if f.onPicture != nil {
		if err := f.onPicture(ctx, params); err != nil {
			return nil, err
		}
	}
	if f.pictureErr != nil {
		return nil, f.pictureErr
	}
	if f.pictureID == params.ExistingID {
		return nil, nil
	}
	return &types.ProfilePictureInfo{ID: f.pictureID, URL: "photo of " + f.pictureID}, nil
}

func (f *fakeClient) DownloadPhoto(_ context.Context, url string) ([]byte, error) {
	f.record(f.name + ":download:" + url)
	return []byte(url), f.downloadErr
}

func (f *fakeClient) SetAbout(_ context.Context, text string) error {
	f.record(f.name + ":about:" + text)
	return nil
}

func (f *fakeClient) SetGroupPhoto(_ context.Context, jid types.JID, avatar []byte) (string, error) {
	f.record(fmt.Sprintf("%s:photo:%s:%d", f.name, jid, len(avatar)))
	return "pic", nil
}

func (f *fakeClient) SetPushName(_ context.Context, name string) error {
	f.record(f.name + ":name:" + name)
	f.mu.Lock()
	f.pushName = name
	f.mu.Unlock()
	return nil
}

func (f *fakeClient) PairPhone(_ context.Context, phone string, _ bool, _ whatsmeow.PairClientType, display string) (string, error) {
	f.record(f.name + ":pairphone:" + display)
	f.mu.Lock()
	f.pairedPhone = phone
	f.mu.Unlock()
	return f.pairCode, f.pairErr
}

func (f *fakeClient) AddEventHandlerWithSuccessStatus(h whatsmeow.EventHandlerWithSuccessStatus) uint32 {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handler = h
	return 1
}

// emit delivers an event through the handler the connection registered.
func (f *fakeClient) emit(evt any) bool {
	f.mu.Lock()
	h := f.handler
	f.mu.Unlock()
	return h(evt)
}

func (f *fakeClient) SendMessage(_ context.Context, to types.JID, msg *waE2E.Message, _ ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error) {
	f.mu.Lock()
	f.sent = append(f.sent, msg)
	f.mu.Unlock()
	kind := "message"
	switch {
	case msg.ReactionMessage != nil:
		kind += " react"
	case msg.EditedMessage != nil:
		kind += " edit"
	case msg.ProtocolMessage != nil && msg.ProtocolMessage.GetType() == waE2E.ProtocolMessage_REVOKE:
		kind += " delete"
	case msg.Conversation != nil || msg.ExtendedTextMessage != nil:
		kind += " text"
	default:
		kind += " other"
	}
	f.record(kind)
	return whatsmeow.SendResponse{ID: "novo", Timestamp: time.Now()}, nil
}

func (f *fakeClient) SendChatPresence(_ context.Context, jid types.JID, state types.ChatPresence, _ types.ChatPresenceMedia) error {
	f.record(f.name + ":chat-presence:" + string(state) + ":" + jid.String())
	return nil
}

func (f *fakeClient) SendPresence(_ context.Context, state types.Presence) error {
	f.record(string(state))
	return f.presenceErr
}

func (f *fakeClient) MarkRead(_ context.Context, ids []types.MessageID, _ time.Time, chat, sender types.JID, _ ...types.ReceiptType) error {
	f.record(fmt.Sprintf("read %s %s %s", strings.Join(ids, ","), chat, sender))
	return nil
}

func (f *fakeClient) Upload(context.Context, []byte, whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
	f.record("upload")
	return whatsmeow.UploadResponse{URL: "u"}, nil
}

func (f *fakeClient) Download(ctx context.Context, msg whatsmeow.DownloadableMessage) ([]byte, error) {
	f.mu.Lock()
	f.downloaded = msg
	f.downloadDL, _ = ctx.Deadline()
	f.mu.Unlock()
	f.record("download")
	if f.expiredPath != "" && msg.GetDirectPath() == f.expiredPath {
		return nil, fmt.Errorf("download: %w", whatsmeow.ErrMediaDownloadFailedWith410)
	}
	return []byte("bytes"), nil
}

func (f *fakeClient) GetGroupInfo(context.Context, types.JID) (*types.GroupInfo, error) {
	f.record("groupinfo")
	return f.groupInfo, f.groupErr
}

func (f *fakeClient) GetJoinedGroups(context.Context) ([]*types.GroupInfo, error) {
	f.record("groups")
	return f.groups, nil
}

func (f *fakeClient) HasSession() bool { return f.session }

func (f *fakeClient) OwnJID() types.JID { return f.own }

func (f *fakeClient) PushName() string { return f.pushName }

func (f *fakeClient) ForgetContactNames(_ context.Context, jids []types.JID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, jid := range jids {
		delete(f.names, jid)
		delete(f.savedNames, jid)
	}
	return nil
}

func (f *fakeClient) ContactNames(context.Context) (map[types.JID]contactNames, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[types.JID]contactNames, len(f.names)+len(f.savedNames))
	for k, v := range f.names {
		out[k] = contactNames{Push: v}
	}
	for k, v := range f.savedNames {
		n := out[k]
		n.Saved = v
		out[k] = n
	}
	return out, nil
}

func (f *fakeClient) DeleteSession(context.Context) error {
	f.record(f.name + ":delete")
	return nil
}

func (f *fakeClient) PNForLID(_ context.Context, lid types.JID) (types.JID, error) {
	return f.lids[lid], nil
}

func (f *fakeClient) LIDForPN(_ context.Context, pn types.JID) (types.JID, error) {
	for lid, p := range f.lids {
		if p == pn {
			return lid, nil
		}
	}
	return types.EmptyJID, nil
}

func (f *fakeClient) SendMexIQ(_ context.Context, queryID string, _ any) (json.RawMessage, error) {
	f.record("mex " + queryID)
	if f.mexErr != nil {
		return nil, f.mexErr
	}
	return f.mex[queryID], nil
}

// fakeFactory hands out pre-built fake clients.
type fakeFactory struct {
	mu    sync.Mutex
	fresh []*fakeClient
	made  []*fakeClient
}

func (f *fakeFactory) Existing(context.Context) (waClient, error) { return f.next() }
func (f *fakeFactory) Fresh(context.Context) (waClient, error)    { return f.next() }

func (f *fakeFactory) next() (waClient, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.fresh) == 0 {
		return nil, errors.New("no more fake clients")
	}
	cl := f.fresh[0]
	f.fresh = f.fresh[1:]
	f.made = append(f.made, cl)
	return cl, nil
}

// harness is a Conn over a fake store and an installed fake client.
type harness struct {
	c        *Conn
	store    *fakeStore
	client   *fakeClient
	received []domain.StoredMessage
	mu       sync.Mutex
}

func newHarness(t *testing.T, historyDays int) *harness {
	t.Helper()
	h := &harness{store: newFakeStore(), client: newFakeClient("old")}
	h.c = New(Deps{Store: h.store, HistoryDays: historyDays, MediaDir: t.TempDir(), DeviceName: "whats-bridge"})
	h.c.OnMessage(func(m domain.StoredMessage) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.received = append(h.received, m)
	})
	if !h.c.install(h.client) {
		t.Fatal("install failed")
	}
	t.Cleanup(h.c.Close)
	return h
}

func (h *harness) receivedIDs() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var ids []string
	for _, m := range h.received {
		ids = append(ids, m.ID)
	}
	return ids
}

// live delivers a message event through the client's handler and reports whether it was
// inserted.
func (h *harness) live(t *testing.T, evt *events.Message) bool {
	t.Helper()
	before, _ := h.store.GetMessage(evt.Info.ID)
	if ok := h.client.emit(evt); !ok {
		t.Fatalf("handler failed for %s", evt.Info.ID)
	}
	after, _ := h.store.GetMessage(evt.Info.ID)
	return before == nil && after != nil
}

func jid(s string) types.JID {
	j, err := types.ParseJID(s)
	if err != nil {
		panic(err)
	}
	return j
}

// msgEvent builds a whatsmeow message event. sender "" means a message from the user.
func msgEvent(id, chat string, sender string, ts time.Time, raw *waE2E.Message) *events.Message {
	c := jid(chat)
	info := types.MessageInfo{
		MessageSource: types.MessageSource{Chat: c, IsGroup: c.Server == types.GroupServer, IsFromMe: sender == ""},
		ID:            id,
		Timestamp:     ts,
		PushName:      "Ana",
		StanzaTag:     "message",
	}
	if sender != "" {
		info.Sender = jid(sender)
	} else {
		info.Sender = jid("5551900000000@s.whatsapp.net")
	}
	evt := &events.Message{Info: info, RawMessage: raw}
	return evt.UnwrapRaw()
}

func textEvent(id, chat, sender, text string, ts time.Time) *events.Message {
	return msgEvent(id, chat, sender, ts, &waE2E.Message{Conversation: proto.String(text)})
}

func str(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

// The SQLite store satisfies the consumer interface.
var _ Store = (*store.Store)(nil)
