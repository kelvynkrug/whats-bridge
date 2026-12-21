package whatsapp

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/appstate/lthash"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/proto/waServerSync"
	"go.mau.fi/whatsmeow/proto/waSyncAction"
	wastore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types/events"
	"go.mau.fi/whatsmeow/util/hkdfutil"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"

	"github.com/kelvynkrug/whats-bridge/internal/apperr"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

const (
	anaPhone = "5511900000001@s.whatsapp.net"
	anaLID   = "900000000000001@lid"
)

// mutation turns a patch the library builds into what the other devices read.
func mutation(p appstate.PatchInfo) appstate.Mutation {
	m := p.Mutations[0]
	m.Value.Timestamp = proto.Int64(1000)
	return appstate.Mutation{Operation: waServerSync.SyncdMutation_SET, Index: m.Index, Action: m.Value}
}

func liveChange(p appstate.PatchInfo) *events.AppState {
	m := mutation(p)
	return &events.AppState{Index: m.Index, SyncActionValue: m.Action}
}

func describe(p appstate.PatchInfo) string {
	var out []string
	for _, m := range p.Mutations {
		v := m.Value
		out = append(out, fmt.Sprintf("%s=%v", strings.Join(m.Index, ","), v.GetArchiveChatAction().GetArchived() ||
			v.GetPinAction().GetPinned() || v.GetMuteAction().GetMuted() || v.GetLabelAssociationAction().GetLabeled()))
	}
	return string(p.Type) + ": " + strings.Join(out, " ")
}

func (f *fakeClient) sentPatches() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, p := range f.patches {
		out = append(out, describe(p))
	}
	f.patches = nil
	return out
}

func TestReadAppState(t *testing.T) {
	now := time.UnixMilli(5000)
	listType := func(p appstate.PatchInfo, lt waSyncAction.LabelEditAction_ListType) appstate.PatchInfo {
		p.Mutations[0].Value.LabelEditAction.Type = lt.Enum()
		return p
	}
	cases := []struct {
		name  string
		patch appstate.PatchInfo
		label string
		mark  string
	}{
		{"label", appstate.BuildLabelEdit("7", " Novo ", 1, false), "7 Novo false", ""},
		{"deleted label", appstate.BuildLabelEdit("7", "Novo", 1, true), "7 Novo true", ""},
		{"custom list", listType(appstate.BuildLabelEdit("7", "Novo", 1, false), waSyncAction.LabelEditAction_CUSTOM), "7 Novo false", ""},
		{"list WhatsApp fills", listType(appstate.BuildLabelEdit("7", "Grupos", 1, false), waSyncAction.LabelEditAction_GROUPS), "", ""},
		{"labeled", appstate.BuildLabelChat(jid(anaLID), "7", true), "", anaLID + " label 7 1"},
		{"unlabeled", appstate.BuildLabelChat(jid(anaLID), "7", false), "", anaLID + " label 7 0"},
		{"archived", appstate.BuildArchive(jid(anaPhone), true, now, nil), "", anaPhone + " archived  1"},
		{"pinned", appstate.BuildPin(jid("1@g.us"), true), "", "1@g.us pinned  1"},
		{"muted for good", appstate.BuildMute(jid(anaLID), true, 0), "", anaLID + " muted  -1"},
		{"muted until", appstate.BuildMuteAbs(jid(anaLID), true, proto.Int64(9000)), "", anaLID + " muted  9000"},
		{"unmuted", appstate.BuildMute(jid(anaLID), false, 0), "", anaLID + " muted  0"},
		{"not mirrored", appstate.BuildMarkChatAsRead(jid(anaLID), true, now, nil), "", ""},
	}
	for _, c := range cases {
		m := mutation(c.patch)
		label, mark := readAppState(m.Index, m.Action, now)
		var gotLabel, gotMark string
		if label != nil {
			gotLabel = fmt.Sprintf("%s %s %v", label.ID, label.Name, label.deleted)
		}
		if mark != nil {
			gotMark = fmt.Sprintf("%s %s %s %d", mark.ChatJID, mark.Kind, mark.LabelID, mark.Value)
			if mark.SetAt != 1000 {
				t.Errorf("%s: set at %d", c.name, mark.SetAt)
			}
		}
		if gotLabel != c.label || gotMark != c.mark {
			t.Errorf("%s: label %q mark %q, want %q %q", c.name, gotLabel, gotMark, c.label, c.mark)
		}
	}
	future := mutation(appstate.BuildPin(jid(anaLID), true))
	future.Action.Timestamp = proto.Int64(99_000)
	if _, mark := readAppState(future.Index, future.Action, now); mark.SetAt != 5000 {
		t.Errorf("a date in the future must become now, got %d", mark.SetAt)
	}
	for _, index := range [][]string{nil, {"label_jid"}, {"label_jid", "7"}, {"archive", "not a jid@"}, {"archive", ""}} {
		if label, mark := readAppState(index, &waSyncAction.SyncActionValue{}, now); label != nil || mark != nil {
			t.Errorf("%q was read", index)
		}
	}
}

func TestConnectedReadsWhatWasAlreadyThere(t *testing.T) {
	h := newHarness(t, 0)
	called := make(chan struct{}, 10)
	h.c.OnLabels(func() { called <- struct{}{} })
	h.client.collections = map[appstate.WAPatchName][]appstate.Mutation{
		appstate.WAPatchRegular: {
			mutation(appstate.BuildLabelEdit("7", "Novo", 1, false)),
			mutation(appstate.BuildLabelEdit("8", "Velho", 1, true)),
			mutation(appstate.BuildLabelChat(jid(anaLID), "7", true)),
		},
		appstate.WAPatchRegularLow:  {mutation(appstate.BuildPin(jid(anaLID), true))},
		appstate.WAPatchRegularHigh: {mutation(appstate.BuildMute(jid(anaLID), true, 0))},
	}
	h.client.emit(&events.Connected{})
	waitFor(t, "the three collections", func() bool {
		h.store.mu.Lock()
		defer h.store.mu.Unlock()
		return len(h.store.synced) == 3
	})
	if l := h.store.labels; len(l) != 1 || l["7"] != "Novo" {
		t.Errorf("labels %v", l)
	}
	if h.store.mark(anaLID, domain.MarkLabel, "7") != 1 || h.store.mark(anaLID, domain.MarkPinned, "") != 1 ||
		h.store.mark(anaLID, domain.MarkMuted, "") != domain.MutedForever {
		t.Errorf("marks %v", h.store.marks)
	}
	select {
	case <-called:
	case <-time.After(5 * time.Second):
		t.Error("nobody was told about the labels")
	}
}

func TestFullSyncOfTheLibraryIsReadAgain(t *testing.T) {
	h := newHarness(t, 0)
	h.store.synced[string(appstate.WAPatchRegular)] = true
	h.client.collections = map[appstate.WAPatchName][]appstate.Mutation{
		appstate.WAPatchRegular: {mutation(appstate.BuildLabelEdit("7", "Novo", 1, false))},
	}
	h.client.emit(&events.AppStateSyncComplete{Name: appstate.WAPatchRegular})
	waitFor(t, "the labels", func() bool {
		h.store.mu.Lock()
		defer h.store.mu.Unlock()
		return h.store.labels["7"] == "Novo"
	})
}

func TestPairingForgetsTheOtherAccount(t *testing.T) {
	h := newHarness(t, 0)
	h.store.synced[string(appstate.WAPatchRegular)] = true
	h.client.emit(&events.PairSuccess{})
	if synced, _ := h.store.AppStateSynced(string(appstate.WAPatchRegular)); synced {
		t.Error("labels of the previous account still count as read")
	}
}

func TestFailedReadStaysMissing(t *testing.T) {
	h := newHarness(t, 0)
	for _, err := range []error{appstate.ErrKeyNotFound, errors.New("rate limited")} {
		h.client.collectionErr = err
		if got := h.c.syncAppState(h.client, appstate.WAPatchRegular); !errors.Is(got, err) || len(h.store.synced) != 0 {
			t.Errorf("%v: counted as read", err)
		}
	}
}

func (s *fakeStore) syncedCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.synced)
}

func TestNewClientDoesNotWaitForTheRetryOfTheOldOne(t *testing.T) {
	h := newHarness(t, 0)
	h.c.appStateRetries = []time.Duration{time.Hour}
	tried := make(chan struct{}, 10)
	h.client.onSnapshot = func() error {
		tried <- struct{}{}
		return appstate.ErrKeyNotFound
	}
	h.client.emit(&events.Connected{})
	for range mirroredCollections {
		<-tried
	}
	fresh := newFakeClient("new")
	if !h.c.install(fresh) {
		t.Fatal("install failed")
	}
	fresh.emit(&events.Connected{})
	waitFor(t, "the collections of the new client", func() bool { return h.store.syncedCount() == 3 })
}

func TestFailedReadIsTriedAgain(t *testing.T) {
	h := newHarness(t, 0)
	h.c.appStateRetries = []time.Duration{time.Millisecond, time.Millisecond}
	var tries atomic.Int32
	h.client.onSnapshot = func() error {
		if tries.Add(1) == 1 {
			return errors.New("timeout")
		}
		return nil
	}
	h.client.emit(&events.AppStateSyncComplete{Name: appstate.WAPatchRegular})
	waitFor(t, "a second try", func() bool { return h.store.syncedCount() == 3 })
}

func TestReadOfARetiredClientIsDropped(t *testing.T) {
	h := newHarness(t, 0)
	h.client.collections = map[appstate.WAPatchName][]appstate.Mutation{
		appstate.WAPatchRegular: {mutation(appstate.BuildLabelEdit("7", "Outra conta", 1, false))},
	}
	h.client.onSnapshot = func() error {
		h.c.install(newFakeClient("new"))
		return nil
	}
	if err := h.c.syncAppState(h.client, appstate.WAPatchRegular); !errors.Is(err, errRetiredClient) {
		t.Fatalf("error %v", err)
	}
	if h.store.syncedCount() != 0 || len(h.store.labels) != 0 {
		t.Fatalf("labels of the other account were stored: %v", h.store.labels)
	}
}

func TestBackoffOf(t *testing.T) {
	limited := &whatsmeow.IQError{Code: 429, ErrorNode: &waBinary.Node{Attrs: waBinary.Attrs{"backoff": "90"}}}
	if got := backoffOf(fmt.Errorf("read: %w", limited)); got != 90*time.Second {
		t.Errorf("backoff %v", got)
	}
	for _, err := range []error{errors.New("x"), whatsmeow.ErrIQRateOverLimit, whatsmeow.ErrIQNotFound} {
		if got := backoffOf(err); got != 0 {
			t.Errorf("%v: backoff %v", err, got)
		}
	}
}

func TestLiveLabelsAndMarks(t *testing.T) {
	h := newHarness(t, 0)
	calls := 0
	h.c.OnLabels(func() { calls++ })
	h.client.emit(liveChange(appstate.BuildLabelEdit("7", "Novo", 1, false)))
	h.client.emit(liveChange(appstate.BuildLabelChat(jid(anaLID), "7", true)))
	h.client.emit(liveChange(appstate.BuildPin(jid(anaLID), true)))
	h.client.emit(liveChange(appstate.BuildPin(jid(anaLID), false)))
	if h.store.labels["7"] != "Novo" || h.store.mark(anaLID, domain.MarkLabel, "7") != 1 || h.store.mark(anaLID, domain.MarkPinned, "") != 0 {
		t.Errorf("labels %v marks %v", h.store.labels, h.store.marks)
	}
	h.client.emit(liveChange(appstate.BuildLabelEdit("7", "Novo", 1, true)))
	if len(h.store.labels) != 0 || calls != 2 {
		t.Errorf("labels %v after the deletion, %d calls", h.store.labels, calls)
	}
}

func TestLabelChat(t *testing.T) {
	h := newHarness(t, 0)
	ctx := context.Background()
	h.client.lids[jid(anaLID)] = jid(anaPhone)
	label := func(add, remove []string) string {
		t.Helper()
		change, err := h.c.LabelChat(ctx, anaPhone, add, remove)
		if err != nil || change.ChatJID != anaLID {
			t.Fatalf("%+v %v", change, err)
		}
		return fmt.Sprint(change.Added, change.Removed)
	}
	want := func(patches ...string) {
		t.Helper()
		if got := h.client.sentPatches(); strings.Join(got, "\n") != strings.Join(patches, "\n") {
			t.Fatalf("sent %q, want %q", got, patches)
		}
	}

	_, err := h.c.LabelChat(ctx, anaPhone, []string{"7"}, nil)
	if ae, ok := apperr.As(err); !ok || ae.Code != "NOT_FOUND" {
		t.Fatalf("unknown chat: %v", err)
	}
	if err := h.store.UpsertChat(domain.ChatSummary{JID: anaLID}); err != nil {
		t.Fatal(err)
	}

	if got := label([]string{"7"}, []string{"8"}); got != "[7] []" {
		t.Fatalf("changed %s", got)
	}
	want("regular: label_jid,7," + anaLID + "=true")
	if h.store.mark(anaLID, domain.MarkLabel, "7") != 1 {
		t.Fatal("not mirrored")
	}
	if got := label([]string{"7"}, []string{"8"}); got != "[] []" {
		t.Fatalf("changed twice: %s", got)
	}
	want()

	// The phone labeled the chat under its other address: that is the one to take off.
	h.client.emit(liveChange(appstate.BuildLabelChat(jid(anaPhone), "8", true)))
	if got := label([]string{"9"}, []string{"7", "8"}); got != "[9] [7 8]" {
		t.Fatalf("changed %s", got)
	}
	want("regular: label_jid,9," + anaLID + "=true label_jid,7," + anaLID + "=false label_jid,8," + anaPhone + "=false")

	h.client.patchErr = errors.New("refused")
	if _, err := h.c.LabelChat(ctx, anaLID, []string{"7"}, nil); err == nil || h.store.mark(anaLID, domain.MarkLabel, "7") != 0 {
		t.Fatalf("a refused change was mirrored: %v", err)
	}
}

func TestCreateLabels(t *testing.T) {
	h := newHarness(t, 0)
	ctx := context.Background()
	told := 0
	h.c.OnLabels(func() { told++ })
	sent := func() (out []string) {
		h.client.mu.Lock()
		defer h.client.mu.Unlock()
		for _, p := range h.client.patches {
			for _, m := range p.Mutations {
				act := m.Value.GetLabelEditAction()
				out = append(out, fmt.Sprintf("%s %s %s %v", p.Type, strings.Join(m.Index, ","), act.GetName(), act.GetDeleted()))
			}
		}
		h.client.patches = nil
		return out
	}
	names := func(labels []domain.Label) (out []string) {
		for _, l := range labels {
			out = append(out, l.ID+" "+l.Name)
		}
		return out
	}

	created, err := h.c.CreateLabels(ctx, []string{"Novo", "Com o Kelvyn"})
	if err != nil || strings.Join(names(created), "|") != "100 Novo|101 Com o Kelvyn" {
		t.Fatalf("created %v %v", created, err)
	}
	if got := strings.Join(sent(), "|"); got != "regular label_edit,100 Novo false|regular label_edit,101 Com o Kelvyn false" {
		t.Fatalf("sent %q", got)
	}
	if h.store.labels["100"] != "Novo" || told != 1 {
		t.Fatalf("labels %v, told %d", h.store.labels, told)
	}

	// The ids of a deleted label, of a list of WhatsApp and of a label only seen on a chat
	// are taken, and a label the daemon had not heard of is used instead of a second one.
	list := mutation(appstate.BuildLabelEdit("140", "Unread", 0, false))
	list.Action.LabelEditAction.Type = waSyncAction.LabelEditAction_UNREAD.Enum()
	h.client.collections = map[appstate.WAPatchName][]appstate.Mutation{appstate.WAPatchRegular: {
		mutation(appstate.BuildLabelEdit("5", "novo", 1, false)),
		mutation(appstate.BuildLabelEdit("120", "Velho", 1, true)),
		list,
		mutation(appstate.BuildLabelChat(jid(anaLID), "150", true)),
	}}
	created, err = h.c.CreateLabels(ctx, []string{"Novo", "Velho", "Unread"})
	if err != nil || strings.Join(names(created), "|") != "151 Velho|152 Unread" {
		t.Fatalf("created %v %v", created, err)
	}
	sent()
	if h.store.labels["5"] != "novo" {
		t.Fatalf("the label found on WhatsApp was not stored: %v", h.store.labels)
	}

	if created, err = h.c.CreateLabels(ctx, []string{"NOVO"}); err != nil || len(created) != 0 || len(sent()) != 0 {
		t.Fatalf("an existing label was created again: %v %v", created, err)
	}

	h.client.patchErr = errors.New("refused")
	if created, err = h.c.CreateLabels(ctx, []string{"Outra"}); err == nil || len(created) != 0 || h.store.labels["151"] != "Velho" || len(h.store.labels) != 5 {
		t.Fatalf("a refused label was mirrored: %v %v %v", created, err, h.store.labels)
	}
	h.client.patchErr = nil
	h.client.collectionErr = errors.New("no answer")
	if _, err = h.c.CreateLabels(ctx, []string{"Outra"}); err == nil || len(sent()) != 0 {
		t.Fatalf("created without knowing the ids in use: %v", err)
	}
}

func TestOrganizeChat(t *testing.T) {
	h := newHarness(t, 0)
	ctx := context.Background()
	if err := h.store.UpsertChat(domain.ChatSummary{JID: anaLID}); err != nil {
		t.Fatal(err)
	}
	h.live(t, textEvent("m1", anaLID, anaLID, "oi", time.UnixMilli(7000)))
	until := time.UnixMilli(time.Now().Add(time.Hour).UnixMilli())
	cases := []struct {
		action domain.ChatAction
		until  *time.Time
		want   string
		kind   domain.MarkKind
		value  int64
	}{
		{domain.ActionPin, nil, "regular_low: pin_v1," + anaLID + "=true", domain.MarkPinned, 1},
		{domain.ActionArchive, nil, "regular_low: archive," + anaLID + "=true pin_v1," + anaLID + "=false", domain.MarkArchived, 1},
		{domain.ActionArchive, nil, "regular_low: archive," + anaLID + "=true pin_v1," + anaLID + "=false", domain.MarkPinned, 0},
		{domain.ActionUnarchive, nil, "regular_low: archive," + anaLID + "=false", domain.MarkArchived, 0},
		{domain.ActionUnpin, nil, "regular_low: pin_v1," + anaLID + "=false", domain.MarkPinned, 0},
		{domain.ActionMute, &until, "regular_high: mute," + anaLID + "=true", domain.MarkMuted, until.UnixMilli()},
		{domain.ActionMute, nil, "regular_high: mute," + anaLID + "=true", domain.MarkMuted, domain.MutedForever},
		{domain.ActionUnmute, nil, "regular_high: mute," + anaLID + "=false", domain.MarkMuted, 0},
	}
	for _, c := range cases {
		if chat, err := h.c.OrganizeChat(ctx, anaLID, c.action, c.until); err != nil || chat != anaLID {
			t.Fatalf("%s: %s %v", c.action, chat, err)
		}
		h.client.mu.Lock()
		patch := h.client.patches[len(h.client.patches)-1]
		h.client.mu.Unlock()
		if got := describe(patch); got != c.want {
			t.Errorf("%s sent %q, want %q", c.action, got, c.want)
		}
		if a := patch.Mutations[0].Value.GetArchiveChatAction(); a != nil {
			if r := a.GetMessageRange(); r.GetLastMessageTimestamp() != 7 || r.GetMessages()[0].GetKey().GetID() != "m1" {
				t.Errorf("%s covers %v", c.action, r)
			}
		}
		if m := patch.Mutations[0].Value.GetMuteAction(); m.GetMuted() && m.GetMuteEndTimestamp() != c.value {
			t.Errorf("muted until %d, want %d", m.GetMuteEndTimestamp(), c.value)
		}
		if got := h.store.mark(anaLID, c.kind, ""); got != c.value {
			t.Errorf("%s: %s is %d, want %d", c.action, c.kind, got, c.value)
		}
	}
	if _, err := h.c.OrganizeChat(ctx, anaLID, "explode", nil); err == nil {
		t.Error("an unknown action was accepted")
	}
}

func TestChangeOfThePhoneDuringASendWins(t *testing.T) {
	h := newHarness(t, 0)
	if err := h.store.UpsertChat(domain.ChatSummary{JID: anaLID}); err != nil {
		t.Fatal(err)
	}
	h.client.onPatch = func() {
		time.Sleep(3 * time.Millisecond)
		h.client.emit(liveChange(appstate.BuildPin(jid(anaLID), true)))
		h.client.emit(liveChange(appstate.BuildPin(jid(anaLID), false)))
	}
	if _, err := h.c.OrganizeChat(context.Background(), anaLID, domain.ActionPin, nil); err != nil {
		t.Fatal(err)
	}
	if got := h.store.mark(anaLID, domain.MarkPinned, ""); got != 0 {
		t.Fatalf("pinned is %d after the phone unpinned the chat", got)
	}
}

func TestChangesGoOneAtATime(t *testing.T) {
	h := newHarness(t, 0)
	if err := h.store.UpsertChat(domain.ChatSummary{JID: anaLID}); err != nil {
		t.Fatal(err)
	}
	var running, most atomic.Int32
	h.client.onPatch = func() {
		if n := running.Add(1); n > 1 {
			most.Store(n)
		}
		time.Sleep(5 * time.Millisecond)
		running.Add(-1)
	}
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			if _, err := h.c.LabelChat(context.Background(), anaLID, []string{fmt.Sprint(i)}, nil); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if most.Load() != 0 {
		t.Fatalf("%d changes at the same time", most.Load())
	}

	h.c.appStateSend <- struct{}{}
	defer func() { <-h.c.appStateSend }()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, err := h.c.LabelChat(ctx, anaLID, []string{"9"}, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a change stuck in the queue: %v", err)
	}
}

type oneKey struct{ wastore.AppStateSyncKeyStore }

func (oneKey) GetAppStateSyncKey(_ context.Context, id []byte) (*wastore.AppStateSyncKey, error) {
	if string(id) != "key" {
		return nil, nil
	}
	return &wastore.AppStateSyncKey{Data: bytes.Repeat([]byte{7}, 32)}, nil
}

// fakeCollection is the server side of a collection, with the encryption of the library.
type fakeCollection struct {
	t     *testing.T
	proc  *appstate.Processor
	state appstate.HashState
	// last is the record of the last change.
	last *waServerSync.SyncdRecord
}

func newFakeCollection(t *testing.T) *fakeCollection {
	return &fakeCollection{t: t, proc: appstate.NewProcessor(&wastore.Device{AppStateKeys: oneKey{}, AppState: memoryAppState{}}, waLog.Noop)}
}

func (c *fakeCollection) set(p appstate.PatchInfo) *waServerSync.SyncdPatch {
	c.t.Helper()
	raw, err := c.proc.EncodePatch(context.Background(), []byte("key"), c.state, p)
	if err != nil {
		c.t.Fatal(err)
	}
	var patch waServerSync.SyncdPatch
	if err := proto.Unmarshal(raw, &patch); err != nil {
		c.t.Fatal(err)
	}
	return c.accept(&patch)
}

func (c *fakeCollection) accept(patch *waServerSync.SyncdPatch) *waServerSync.SyncdPatch {
	c.t.Helper()
	patch.Version = &waServerSync.SyncdVersion{Version: proto.Uint64(c.state.Version + 1)}
	list := &appstate.PatchList{Name: appstate.WAPatchRegular, Patches: []*waServerSync.SyncdPatch{patch}}
	var err error
	if _, c.state, err = c.proc.DecodePatches(context.Background(), list, c.state, true); err != nil {
		c.t.Fatal(err)
	}
	c.last = patch.GetMutations()[0].GetRecord()
	return patch
}

func hmacOf(alg func() hash.Hash, key []byte, data ...[]byte) []byte {
	h := hmac.New(alg, key)
	for _, d := range data {
		h.Write(d)
	}
	return h.Sum(nil)
}

func (c *fakeCollection) snapshotMAC() []byte {
	return hmacOf(sha256.New, testKeys()[96:128], c.state.Hash[:], binary.BigEndian.AppendUint64(nil, c.state.Version), []byte("regular"))
}

func testKeys() []byte {
	return hkdfutil.SHA256(bytes.Repeat([]byte{7}, 32), nil, []byte("WhatsApp Mutation Keys"), 160)
}

// snapshot is the collection as it is, when it holds only the last change.
func (c *fakeCollection) snapshot() *waServerSync.SyncdSnapshot {
	return &waServerSync.SyncdSnapshot{
		Version: &waServerSync.SyncdVersion{Version: proto.Uint64(c.state.Version)},
		Records: []*waServerSync.SyncdRecord{c.last},
		Mac:     c.snapshotMAC(),
		KeyID:   &waServerSync.KeyId{ID: []byte("key")},
	}
}

// remove takes the last change out of the collection, which the library cannot encode.
func (c *fakeCollection) remove() *waServerSync.SyncdPatch {
	c.t.Helper()
	version := binary.BigEndian.AppendUint64(nil, c.state.Version+1)
	keys, id, value := testKeys(), []byte("key"), c.last.GetValue().GetBlob()
	content, oldMAC := value[:len(value)-32], value[len(value)-32:]
	mac := hmacOf(sha512.New, keys[64:96], []byte{byte(waServerSync.SyncdMutation_REMOVE) + 1}, id, content,
		binary.BigEndian.AppendUint64(nil, uint64(len(id)+1)))[:32]
	next := c.state
	lthash.WAPatchIntegrity.SubtractThenAddInPlace(next.Hash[:], [][]byte{oldMAC}, nil)
	snapshotMAC := hmacOf(sha256.New, keys[96:128], next.Hash[:], version, []byte("regular"))
	return c.accept(&waServerSync.SyncdPatch{
		KeyID:       &waServerSync.KeyId{ID: id},
		SnapshotMAC: snapshotMAC,
		PatchMAC:    hmacOf(sha256.New, keys[128:160], snapshotMAC, mac, version, []byte("regular")),
		Mutations: []*waServerSync.SyncdMutation{{
			Operation: waServerSync.SyncdMutation_REMOVE.Enum(),
			Record: &waServerSync.SyncdRecord{Index: c.last.GetIndex(), KeyID: &waServerSync.KeyId{ID: id},
				Value: &waServerSync.SyncdValue{Blob: slices.Concat(content, mac)}},
		}},
	})
}

// TestReadCollection reads a collection the way WhatsApp serves it: a snapshot, and then
// patches over more than one page.
func TestReadCollection(t *testing.T) {
	c := newFakeCollection(t)
	c.set(appstate.BuildLabelEdit("7", "Novo", 1, false))
	patches := func(p ...*waServerSync.SyncdPatch) []*waServerSync.SyncdPatch { return p }
	pages := []*appstate.PatchList{
		{Snapshot: c.snapshot(), Patches: patches(c.set(appstate.BuildLabelChat(jid(anaLID), "7", true))), HasMorePatches: true},
		{Patches: patches(c.set(appstate.BuildLabelChat(jid(anaLID), "7", false)), c.set(appstate.BuildLabelChat(jid(anaPhone), "7", true))), HasMorePatches: true},
		{Patches: patches(c.remove())},
	}
	versions := []uint64{0, 2, 4}
	next := 0
	got, err := readCollection(context.Background(), oneKey{}, waLog.Noop, func(version uint64, snapshot bool) (*appstate.PatchList, error) {
		if version != versions[next] || snapshot != (next == 0) {
			t.Fatalf("page %d asked with version %d and snapshot %v", next, version, snapshot)
		}
		next++
		pages[next-1].Name = appstate.WAPatchRegular
		return pages[next-1], nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Action.GetLabelEditAction().GetName() != "Novo" ||
		got[1].Index[2] != anaLID || got[1].Action.GetLabelAssociationAction().GetLabeled() {
		t.Fatalf("got %+v", got)
	}

	stuck := func(uint64, bool) (*appstate.PatchList, error) {
		return &appstate.PatchList{Name: appstate.WAPatchRegular, HasMorePatches: true}, nil
	}
	if _, err := readCollection(context.Background(), oneKey{}, waLog.Noop, stuck); err == nil {
		t.Fatal("an endless collection must fail")
	}
}
