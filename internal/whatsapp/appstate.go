package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waServerSync"
	"go.mau.fi/whatsmeow/proto/waSyncAction"
	wastore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	waLog "go.mau.fi/whatsmeow/util/log"

	"github.com/kelvynkrug/whats-bridge/internal/apperr"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/store"
)

// Labels and the archived, pinned and muted chats live in what WhatsApp calls app state:
// collections of settings that every device of the owner keeps in sync. The daemon mirrors
// them (ADR 0016). Changes arrive as events; the state that was there before is read once.

const (
	// appStateReadTimeout bounds the read of one collection.
	appStateReadTimeout = time.Minute
	// appStateSendTimeout bounds a change. It must stay under the 30 seconds an MCP client
	// waits.
	appStateSendTimeout = 20 * time.Second

	// firstLabelID keeps the labels the daemon creates away from the ones WhatsApp Business
	// comes with, which have low ids and are not in the collection until the owner uses them.
	firstLabelID = 100
	// labelColors is how many colors WhatsApp has for labels.
	labelColors = 20
)

// appStateRetries is how long to wait before each new try to read the collections still
// missing.
var appStateRetries = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute}

var errRetiredClient = errors.New("the client is no longer the active one")

// mirroredCollections are the collections the daemon mirrors and the marks each one holds.
var mirroredCollections = []struct {
	name  appstate.WAPatchName
	kinds []domain.MarkKind
}{
	{appstate.WAPatchRegular, []domain.MarkKind{domain.MarkLabel}},
	{appstate.WAPatchRegularLow, []domain.MarkKind{domain.MarkArchived, domain.MarkPinned}},
	{appstate.WAPatchRegularHigh, []domain.MarkKind{domain.MarkMuted}},
}

// labelChange is a label as an app state action describes it.
type labelChange struct {
	domain.Label
	deleted bool
}

// readAppState translates an app state action into the label or the mark it changes. Both
// are nil for the many actions the daemon does not mirror.
func readAppState(index []string, v *waSyncAction.SyncActionValue, now time.Time) (*labelChange, *domain.ChatMark) {
	if len(index) < 2 {
		return nil, nil
	}
	if index[0] == appstate.IndexLabelEdit {
		act := v.GetLabelEditAction()
		if act == nil || !ownLabel(act.GetType()) {
			return nil, nil
		}
		return &labelChange{
			Label:   domain.Label{ID: index[1], Name: strings.TrimSpace(act.GetName())},
			deleted: act.GetDeleted() || strings.TrimSpace(act.GetName()) == "",
		}, nil
	}

	mark := domain.ChatMark{SetAt: min(v.GetTimestamp(), now.UnixMilli())}
	on, target := false, index[1]
	switch index[0] {
	case appstate.IndexArchive:
		mark.Kind, on = domain.MarkArchived, v.GetArchiveChatAction().GetArchived()
	case appstate.IndexPin:
		mark.Kind, on = domain.MarkPinned, v.GetPinAction().GetPinned()
	case appstate.IndexMute:
		mark.Kind, on = domain.MarkMuted, v.GetMuteAction().GetMuted()
	case appstate.IndexLabelAssociationChat:
		if len(index) < 3 {
			return nil, nil
		}
		mark.Kind, mark.LabelID, target = domain.MarkLabel, index[1], index[2]
		on = v.GetLabelAssociationAction().GetLabeled()
	default:
		return nil, nil
	}
	jid, err := types.ParseJID(target)
	if err != nil || jid.User == "" || jid.Server == "" {
		return nil, nil
	}
	mark.ChatJID = jid.ToNonAD().String()
	switch {
	case !on:
	case mark.Kind == domain.MarkMuted:
		if mark.Value = v.GetMuteAction().GetMuteEndTimestamp(); mark.Value < 0 {
			mark.Value = domain.MutedForever
		}
	default:
		mark.Value = 1
	}
	return nil, &mark
}

// ownLabel reports whether a label of this type is one the owner puts on chats by hand. The
// others are lists WhatsApp fills by itself, such as unread, groups or favorites.
func ownLabel(t waSyncAction.LabelEditAction_ListType) bool {
	switch t {
	case waSyncAction.LabelEditAction_NONE, waSyncAction.LabelEditAction_PREDEFINED,
		waSyncAction.LabelEditAction_CUSTOM, waSyncAction.LabelEditAction_LEAD:
		return true
	}
	return false
}

// onAppState mirrors a change the owner, or the daemon itself, just made.
func (c *Conn) onAppState(index []string, v *waSyncAction.SyncActionValue) {
	label, mark := readAppState(index, v, c.now())
	var err error
	switch {
	case label != nil:
		if err = c.store.SaveLabel(label.Label, label.deleted); err == nil {
			c.labelsChanged()
		}
	case mark != nil:
		err = c.store.SaveChatMarks(*mark)
	}
	if err != nil {
		c.log.Error("failed to store a label or chat setting", "error", err)
	}
}

// syncMissingAppState reads the collections that were never read: whatsmeow only reports
// the changes since the pairing, so a session paired before the daemon mirrored them would
// never learn what was already there. It starts after wait and tries a few times. Each
// client has at most one of these running.
func (c *Conn) syncMissingAppState(cl waClient, wait time.Duration) {
	c.mu.Lock()
	running := c.appStateRetrying == cl
	c.appStateRetrying = cl
	c.mu.Unlock()
	if running {
		return
	}
	defer func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.appStateRetrying == cl {
			c.appStateRetrying = nil
		}
	}()
	for try := 0; ; try++ {
		select {
		case <-c.bg.Done():
			return
		case <-time.After(wait):
		}
		if !c.isCurrent(cl) {
			return
		}
		missing := false
		var backoff time.Duration
		for _, col := range mirroredCollections {
			synced, err := c.store.AppStateSynced(string(col.name))
			if err != nil {
				c.log.Error("failed to check the labels and chat settings", "error", err)
				return
			}
			if synced {
				continue
			}
			if err := c.syncAppState(cl, col.name); err != nil {
				missing = true
				backoff = max(backoff, backoffOf(err))
			}
		}
		if !missing || try == len(c.appStateRetries) {
			return
		}
		wait = max(c.appStateRetries[try], backoff)
	}
}

// resyncAppState reads a collection again after whatsmeow read it in full, which it does
// without reporting what it found.
func (c *Conn) resyncAppState(cl waClient, name appstate.WAPatchName) {
	if mirroredKinds(name) == nil || !c.isCurrent(cl) {
		return
	}
	c.forgetAppState(name)
	if err := c.syncAppState(cl, name); err != nil {
		c.syncMissingAppState(cl, max(c.appStateRetries[0], backoffOf(err)))
	}
}

// backoffOf is how long WhatsApp asked to wait after refusing too many requests.
func backoffOf(err error) time.Duration {
	var iq *whatsmeow.IQError
	if !errors.As(err, &iq) || iq.Code != 429 || iq.ErrorNode == nil {
		return 0
	}
	return time.Duration(iq.ErrorNode.AttrGetter().OptionalInt("backoff")) * time.Second
}

// forgetAppState marks collections as never read. Without names it marks them all, for a
// new pairing: the ids of the labels are small numbers that mean something else in another
// account.
func (c *Conn) forgetAppState(names ...appstate.WAPatchName) {
	if len(names) == 0 {
		for _, col := range mirroredCollections {
			names = append(names, col.name)
		}
	}
	for _, name := range names {
		if err := c.store.ForgetAppState(string(name)); err != nil {
			c.log.Error("failed to forget the labels and chat settings", "error", err)
		}
	}
}

func mirroredKinds(name appstate.WAPatchName) []domain.MarkKind {
	for _, col := range mirroredCollections {
		if col.name == name {
			return col.kinds
		}
	}
	return nil
}

// syncAppState reads one mirrored collection in full and makes the database match it.
func (c *Conn) syncAppState(cl waClient, name appstate.WAPatchName) error {
	c.appStateSyncMu.Lock()
	defer c.appStateSyncMu.Unlock()
	if !c.isCurrent(cl) {
		return errRetiredClient
	}
	ctx, cancel := context.WithTimeout(c.bg, appStateReadTimeout)
	defer cancel()
	snap := store.AppStateSnapshot{Name: string(name), Kinds: mirroredKinds(name), StartedAt: c.nowMs()}
	mutations, err := cl.AppStateSnapshot(ctx, name)
	if errors.Is(err, appstate.ErrKeyNotFound) {
		// Right after pairing the phone did not send the keys yet.
		c.log.Debug("labels and chat settings are not readable yet", "collection", string(name))
		return err
	}
	if err != nil {
		c.log.Warn("failed to read labels and chat settings from WhatsApp", "collection", string(name), "error", err)
		return err
	}
	for _, m := range mutations {
		label, mark := readAppState(m.Index, m.Action, c.now())
		switch {
		case label != nil && !label.deleted:
			snap.Labels = append(snap.Labels, label.Label)
		case mark != nil:
			snap.Marks = append(snap.Marks, *mark)
		}
	}
	// The account may have changed while the collection was on its way.
	if !c.isCurrent(cl) {
		return errRetiredClient
	}
	if err := c.store.ReplaceAppState(snap); err != nil {
		c.log.Error("failed to store labels and chat settings", "collection", string(name), "error", err)
		return err
	}
	c.log.Info("labels and chat settings read from WhatsApp", "collection", string(name), "labels", len(snap.Labels), "settings", len(snap.Marks))
	if name == appstate.WAPatchRegular {
		c.labelsChanged()
	}
	return nil
}

// OnLabels registers a callback for when the labels of the account may have changed. It
// runs inside the whatsmeow event handler and must not block.
func (c *Conn) OnLabels(cb func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onLabels = cb
}

func (c *Conn) labelsChanged() {
	c.mu.Lock()
	cb := c.onLabels
	c.mu.Unlock()
	if cb != nil {
		cb()
	}
}

// CreateLabels creates on the account the labels of names it does not have yet, and returns
// them. The labels are read from WhatsApp first: an id used before, even by a label that was
// deleted or by a list WhatsApp fills by itself, is never used again.
func (c *Conn) CreateLabels(ctx context.Context, names []string) ([]domain.Label, error) {
	cl, err := c.requireClient()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, appStateSendTimeout)
	defer cancel()
	release, err := c.lockAppStateSend(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	mutations, err := cl.AppStateSnapshot(ctx, appstate.WAPatchRegular)
	if err != nil {
		return nil, fmt.Errorf("read the labels from WhatsApp: %w", err)
	}
	var existing domain.Labels
	next := firstLabelID
	for _, m := range mutations {
		if len(m.Index) < 2 || !strings.HasPrefix(m.Index[0], "label_") {
			continue
		}
		if id, err := strconv.Atoi(m.Index[1]); err == nil {
			next = max(next, id+1)
		}
		if label, _ := readAppState(m.Index, m.Action, c.now()); label != nil && !label.deleted {
			existing.Labels = append(existing.Labels, label.Label)
		}
	}

	patch := appstate.PatchInfo{Type: appstate.WAPatchRegular}
	var known, created []domain.Label
	for _, name := range names {
		if l := existing.Find(name); l != nil {
			known = append(known, *l)
			continue
		}
		l := domain.Label{ID: strconv.Itoa(next), Name: name}
		patch.Mutations = append(patch.Mutations, appstate.BuildLabelEdit(l.ID, l.Name, int32(next%labelColors), false).Mutations...) //nolint:gosec // G115: under labelColors
		existing.Labels = append(existing.Labels, l)
		created = append(created, l)
		next++
	}
	if len(created) > 0 {
		if err := cl.SendAppState(ctx, patch); err != nil {
			return nil, fmt.Errorf("create the labels on WhatsApp: %w", err)
		}
	}
	for _, l := range append(known, created...) {
		if err := c.store.SaveLabel(l, false); err != nil {
			return created, err
		}
	}
	c.labelsChanged()
	return created, nil
}

// lockAppStateSend waits for the turn to change the app state and returns how to give it
// back.
func (c *Conn) lockAppStateSend(ctx context.Context) (func(), error) {
	select {
	case c.appStateSend <- struct{}{}:
		return func() { <-c.appStateSend }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for another change of a chat: %w", ctx.Err())
	}
}

// LabelChat puts labels on a chat and takes others off, by label id, in one change. It
// returns what was not like that yet.
func (c *Conn) LabelChat(ctx context.Context, chatJID string, add, remove []string) (domain.LabelChange, error) {
	var want []domain.ChatMark
	for _, id := range add {
		want = append(want, domain.ChatMark{Kind: domain.MarkLabel, LabelID: id, Value: 1})
	}
	for _, id := range remove {
		want = append(want, domain.ChatMark{Kind: domain.MarkLabel, LabelID: id})
	}
	chat, changed, err := c.changeChat(ctx, chatJID, appstate.WAPatchRegular, want,
		func(target types.JID, m domain.ChatMark) appstate.PatchInfo {
			return appstate.BuildLabelChat(target, m.LabelID, m.Value != 0)
		})
	out := domain.LabelChange{ChatJID: chat}
	for _, m := range changed {
		list := &out.Added
		if m.Value == 0 {
			list = &out.Removed
		}
		if !slices.Contains(*list, m.LabelID) {
			*list = append(*list, m.LabelID)
		}
	}
	return out, err
}

// OrganizeChat archives, pins or mutes a chat, or undoes it, on every device of the owner.
// mutedUntil is only used by ActionMute; nil mutes for good. It returns the canonical chat.
func (c *Conn) OrganizeChat(ctx context.Context, chatJID string, action domain.ChatAction, mutedUntil *time.Time) (string, error) {
	var want []domain.ChatMark
	collection := appstate.WAPatchRegularLow
	switch action {
	case domain.ActionArchive:
		// Like the phone: an archived chat is not pinned.
		want = []domain.ChatMark{{Kind: domain.MarkArchived, Value: 1}, {Kind: domain.MarkPinned}}
	case domain.ActionUnarchive:
		want = []domain.ChatMark{{Kind: domain.MarkArchived}}
	case domain.ActionPin:
		want = []domain.ChatMark{{Kind: domain.MarkPinned, Value: 1}}
	case domain.ActionUnpin:
		want = []domain.ChatMark{{Kind: domain.MarkPinned}}
	case domain.ActionMute:
		collection = appstate.WAPatchRegularHigh
		want = []domain.ChatMark{{Kind: domain.MarkMuted, Value: domain.MutedForever}}
		if mutedUntil != nil {
			want[0].Value = mutedUntil.UnixMilli()
		}
	case domain.ActionUnmute:
		collection = appstate.WAPatchRegularHigh
		want = []domain.ChatMark{{Kind: domain.MarkMuted}}
	default:
		return "", fmt.Errorf("unknown chat action %q", action)
	}
	chat, _, err := c.changeChat(ctx, chatJID, collection, want, func(target types.JID, m domain.ChatMark) appstate.PatchInfo {
		switch m.Kind {
		case domain.MarkArchived:
			return c.buildArchive(chatJID, target, m.Value != 0)
		case domain.MarkPinned:
			return appstate.BuildPin(target, m.Value != 0)
		default:
			var end *int64
			if m.Value != 0 {
				end = &m.Value
			}
			return appstate.BuildMuteAbs(target, m.Value != 0, end)
		}
	})
	return chat, err
}

// buildArchive is the archive action alone, with the last message of the chat, which tells
// the other devices what it covers.
func (c *Conn) buildArchive(chatJID string, target types.JID, archive bool) appstate.PatchInfo {
	var patch appstate.PatchInfo
	last, err := c.store.ListMessages(c.CanonicalChat(c.bg, chatJID), 1, nil)
	if err == nil && len(last) > 0 {
		patch = appstate.BuildArchive(target, archive, time.UnixMilli(last[0].TS), c.keyFor(last[0].ChatJID, last[0].ID, last[0].FromMe))
	} else {
		patch = appstate.BuildArchive(target, archive, time.Time{}, nil)
	}
	patch.Mutations = patch.Mutations[:1]
	return patch
}

// changeChat sets what want says about a chat on WhatsApp and mirrors it. A setting stored
// under an address is changed under that same one, or the old value would stay there; a new
// one goes to the address the chat is stored under. It returns the canonical chat and what
// was sent.
func (c *Conn) changeChat(ctx context.Context, chatJID string, collection appstate.WAPatchName, want []domain.ChatMark,
	build func(target types.JID, m domain.ChatMark) appstate.PatchInfo) (string, []domain.ChatMark, error) {
	cl, err := c.requireClient()
	if err != nil {
		return "", nil, err
	}
	chat := c.CanonicalChat(ctx, chatJID)
	addresses := []string{chat}
	if other := c.OtherAddress(ctx, chat); other != "" {
		addresses = append(addresses, other)
	}
	known, err := c.store.HasChat(addresses...)
	if err != nil {
		return "", nil, err
	}
	if !known {
		return "", nil, apperr.NotFound("NOT_FOUND", fmt.Sprintf("chat %q not found", chatJID))
	}

	// One change at a time: each is based on the settings as they are now, and WhatsApp
	// refuses a patch built on an old version of the collection. The time in the queue
	// counts in the timeout.
	ctx, cancel := context.WithTimeout(ctx, appStateSendTimeout)
	defer cancel()
	release, err := c.lockAppStateSend(ctx)
	if err != nil {
		return "", nil, err
	}
	defer release()
	startedAt := c.nowMs()
	current, err := c.store.ChatMarks(addresses...)
	if err != nil {
		return "", nil, err
	}
	patch := appstate.PatchInfo{Type: collection}
	var changed []domain.ChatMark
	for _, m := range want {
		for _, address := range changedAddresses(chat, current, m) {
			target, err := parseChat(address)
			if err != nil {
				return "", nil, err
			}
			m.ChatJID = address
			patch.Mutations = append(patch.Mutations, build(target, m).Mutations...)
			changed = append(changed, m)
		}
	}
	if len(changed) == 0 {
		return chat, nil, nil
	}

	if err := cl.SendAppState(ctx, patch); err != nil {
		return "", nil, fmt.Errorf("change the chat on WhatsApp: %w", err)
	}
	now := c.nowMs()
	for i := range changed {
		changed[i].SetAt = now
	}
	// whatsmeow also reports the change as an event, next to any the phone made meanwhile.
	return chat, changed, c.store.SaveSentMarks(startedAt, changed...)
}

// changedAddresses returns the addresses under which want has to be set. Only labels are
// skipped when they are already as wanted: a new message may take a chat out of the archive
// without the other devices being told, so what is stored of the rest is not certain.
func changedAddresses(chat string, current []domain.ChatMark, want domain.ChatMark) []string {
	var out []string
	stored := false
	for _, m := range current {
		if m.Kind != want.Kind || m.LabelID != want.LabelID {
			continue
		}
		stored = true
		if m.Value != want.Value || want.Kind != domain.MarkLabel {
			out = append(out, m.ChatJID)
		}
	}
	if !stored && (want.Kind != domain.MarkLabel || want.Value != 0) {
		return []string{chat}
	}
	return out
}

// AppStateSnapshot reads a whole collection without touching the state whatsmeow keeps of
// it. whatsmeow can only report a full read by turning on events that also cover the
// address book and the read state, which the daemon handles on its own.
func (r *realClient) AppStateSnapshot(ctx context.Context, name appstate.WAPatchName) ([]appstate.Mutation, error) {
	return readCollection(ctx, r.Store.AppStateKeys, r.Log, func(version uint64, snapshot bool) (*appstate.PatchList, error) {
		return r.DangerousInternals().FetchAppStatePatches(ctx, name, version, snapshot) //nolint:staticcheck // no public API reads a collection without changing the stored state
	})
}

// readCollection fetches and decodes a collection from its snapshot to its last patch, and
// returns the actions in effect.
func readCollection(ctx context.Context, keys wastore.AppStateSyncKeyStore, log waLog.Logger,
	fetch func(version uint64, snapshot bool) (*appstate.PatchList, error)) ([]appstate.Mutation, error) {
	proc := appstate.NewProcessor(&wastore.Device{AppStateKeys: keys, AppState: memoryAppState{}}, log)
	var state appstate.HashState
	inEffect := map[string]appstate.Mutation{}
	var order []string
	for first := true; ; first = false {
		list, err := fetch(state.Version, first)
		if err != nil {
			return nil, err
		}
		mutations, next, err := proc.DecodePatches(ctx, list, state, true)
		if err != nil {
			return nil, err
		}
		for _, m := range mutations {
			key := strings.Join(m.Index, "\x00")
			if m.Operation != waServerSync.SyncdMutation_SET {
				delete(inEffect, key)
				continue
			}
			if _, seen := inEffect[key]; !seen {
				order = append(order, key)
			}
			inEffect[key] = m
		}
		if !list.HasMorePatches {
			break
		}
		if next.Version <= state.Version {
			return nil, errors.New("WhatsApp announced more changes and sent none")
		}
		state = next
	}
	out := make([]appstate.Mutation, 0, len(inEffect))
	for _, key := range order {
		if m, ok := inEffect[key]; ok {
			out = append(out, m)
			delete(inEffect, key)
		}
	}
	return out, nil
}

// memoryAppState is the state of one read: the value MAC of each index, which the next
// patch is checked against.
type memoryAppState map[string][]byte

func (memoryAppState) PutAppStateVersion(context.Context, string, uint64, [128]byte) error {
	return nil
}

func (memoryAppState) GetAppStateVersion(context.Context, string) (uint64, [128]byte, error) {
	return 0, [128]byte{}, nil
}

func (memoryAppState) DeleteAppStateVersion(context.Context, string) error { return nil }

func (m memoryAppState) PutAppStateMutationMACs(_ context.Context, _ string, _ uint64, macs []wastore.AppStateMutationMAC) error {
	for _, mac := range macs {
		m[string(mac.IndexMAC)] = mac.ValueMAC
	}
	return nil
}

func (m memoryAppState) DeleteAppStateMutationMACs(_ context.Context, _ string, indexMACs [][]byte) error {
	for _, mac := range indexMACs {
		delete(m, string(mac))
	}
	return nil
}

func (m memoryAppState) GetAppStateMutationMAC(_ context.Context, _ string, indexMAC []byte) ([]byte, error) {
	return m[string(indexMAC)], nil
}
