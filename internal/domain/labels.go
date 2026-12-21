package domain

import (
	"strings"

	"golang.org/x/text/unicode/norm"
)

// Label is a label the owner created on the phone (a list, on a personal account).
type Label struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Labels is GET /labels.
type Labels struct {
	// Synced is false while the labels were never read from WhatsApp, so an empty list then
	// does not mean that the account has none.
	Synced bool    `json:"synced"`
	Labels []Label `json:"labels"`
}

// Find returns the label with this name, ignoring case and spacing, or nil. The exact name
// wins over another that only differs in case.
func (l Labels) Find(name string) *Label {
	var found *Label
	for i := range l.Labels {
		if l.Labels[i].Name == name {
			return &l.Labels[i]
		}
		if found == nil && LabelKey(l.Labels[i].Name) == LabelKey(name) {
			found = &l.Labels[i]
		}
	}
	return found
}

// LabelKey is the name of a label as compared: without case or extra spaces.
func LabelKey(name string) string {
	return strings.ToLower(norm.NFC.String(strings.Join(strings.Fields(name), " ")))
}

// MarkKind is what a ChatMark says about a chat.
type MarkKind string

// Kinds of a chat mark.
const (
	MarkArchived MarkKind = "archived"
	MarkPinned   MarkKind = "pinned"
	MarkMuted    MarkKind = "muted"
	MarkLabel    MarkKind = "label"
)

// MutedForever is the value of a MarkMuted without an end.
const MutedForever = int64(-1)

// ChatMark is one setting of a chat that WhatsApp syncs between the owner's devices. It is
// internal: the API shows it as fields of ChatSummary.
type ChatMark struct {
	// ChatJID is the address WhatsApp used, which for a person may be the phone or the LID.
	ChatJID string
	Kind    MarkKind
	// LabelID is set only on a MarkLabel.
	LabelID string
	// Value is 0 when off. A MarkMuted holds when it ends (epoch ms) or MutedForever; the
	// others hold 1.
	Value int64
	// SetAt is when the owner made the change (epoch ms).
	SetAt int64
}

// LatestMarks keeps the newest mark of each kind and label. A person has two addresses, and
// the same setting may have been changed under both.
func LatestMarks(marks []ChatMark) []ChatMark {
	type key struct {
		kind  MarkKind
		label string
	}
	at := map[key]int{}
	out := make([]ChatMark, 0, len(marks))
	for _, m := range marks {
		k := key{m.Kind, m.LabelID}
		i, seen := at[k]
		switch {
		case !seen:
			at[k] = len(out)
			out = append(out, m)
		case m.SetAt >= out[i].SetAt:
			out[i] = m
		}
	}
	return out
}

// LabelChange is what a change of labels did to a chat, by label id.
type LabelChange struct {
	// ChatJID is the canonical chat.
	ChatJID        string
	Added, Removed []string
}

// Changed reports whether the chat was not already as asked.
func (l LabelChange) Changed() bool { return len(l.Added)+len(l.Removed) > 0 }

// ChatAction is a change of POST /chats/:jid/organize.
type ChatAction string

// Actions that organize a chat.
const (
	ActionArchive   ChatAction = "archive"
	ActionUnarchive ChatAction = "unarchive"
	ActionPin       ChatAction = "pin"
	ActionUnpin     ChatAction = "unpin"
	ActionMute      ChatAction = "mute"
	ActionUnmute    ChatAction = "unmute"
)
