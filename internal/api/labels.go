package api

import (
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/apperr"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

// The routes that organize chats (ADR 0016). They change what the owner sees on their own
// devices and nothing the other person sees, so they do not go through the gate.

// maxMuteHours caps a mute with an end (a year); without hours the chat is muted for good.
const maxMuteHours = 8760

func (s *Server) labels(_ http.ResponseWriter, _ *http.Request) (any, error) {
	l, err := s.deps.Store.Labels()
	if err != nil {
		return nil, err
	}
	if l.Labels == nil {
		l.Labels = []domain.Label{}
	}
	return l, nil
}

// labelChat puts labels on a chat and takes others off, by name. Every name must be a label
// of the account: the daemon never creates one.
func (s *Server) labelChat(_ http.ResponseWriter, r *http.Request) (any, error) {
	obj, err := bodyRecord(r)
	if err != nil {
		return nil, err
	}
	if err := onlyFields(obj, "a change of labels", "add", "remove"); err != nil {
		return nil, err
	}
	add, err := labelNames(obj, "add")
	if err != nil {
		return nil, err
	}
	remove, err := labelNames(obj, "remove")
	if err != nil {
		return nil, err
	}
	if len(add)+len(remove) == 0 {
		return nil, validation(`"add" or "remove" must have at least one label`)
	}
	labels, err := s.deps.Store.Labels()
	if err != nil {
		return nil, err
	}
	if !labels.Synced {
		return nil, apperr.Conflict("LABELS_NOT_SYNCED", "the labels of the account were not read from WhatsApp yet; try again later")
	}
	missing := []string{}
	resolve := func(names []string) (ids []string) {
		for _, name := range names {
			if l := labels.Find(name); l != nil {
				ids = append(ids, l.ID)
			} else {
				missing = append(missing, name)
			}
		}
		return ids
	}
	addIDs, removeIDs := resolve(add), resolve(remove)
	if len(missing) > 0 {
		return nil, apperr.NotFound("LABEL_NOT_FOUND", "the account has no label called "+strings.Join(missing, ", ")+
			"; labels are created on the phone").WithDetail(map[string]any{"missing": missing})
	}
	if slices.ContainsFunc(addIDs, func(id string) bool { return slices.Contains(removeIDs, id) }) {
		return nil, validation(`the same label is in "add" and "remove"`)
	}
	change, err := s.deps.WhatsApp.LabelChat(r.Context(), r.PathValue("jid"), addIDs, removeIDs)
	if err != nil {
		return nil, err
	}
	if change.Changed() {
		s.recordChange(r, domain.AuditChatLabeled, change.ChatJID, map[string]any{
			"added": namesOf(labels, change.Added), "removed": namesOf(labels, change.Removed),
		})
	}
	return map[string]bool{"changed": change.Changed()}, nil
}

func namesOf(labels domain.Labels, ids []string) []string {
	out := []string{}
	for _, l := range labels.Labels {
		if slices.Contains(ids, l.ID) {
			out = append(out, l.Name)
		}
	}
	return out
}

// onlyFields refuses a body with a field that the route does not know.
func onlyFields(obj map[string]any, what string, fields ...string) error {
	for key := range obj {
		if !slices.Contains(fields, key) {
			return validation(`unknown field "` + key + `": ` + what + ` only takes "` + strings.Join(fields, `" and "`) + `"`)
		}
	}
	return nil
}

// labelNames reads a list of label names from a body, without repetitions.
func labelNames(obj map[string]any, field string) ([]string, error) {
	raw, ok := obj[field]
	if !ok || raw == nil {
		return nil, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, validation(`"` + field + `" must be a list of label names`)
	}
	var out []string
	seen := map[string]bool{}
	for _, item := range list {
		name, ok := item.(string)
		if !ok || strings.TrimSpace(name) == "" {
			return nil, validation(`"` + field + `" must be a list of label names`)
		}
		if key := domain.LabelKey(name); !seen[key] {
			seen[key] = true
			out = append(out, name)
		}
	}
	return out, nil
}

// organizeChat archives, pins or mutes a chat, or undoes it.
func (s *Server) organizeChat(_ http.ResponseWriter, r *http.Request) (any, error) {
	obj, err := bodyRecord(r)
	if err != nil {
		return nil, err
	}
	if err := onlyFields(obj, "this route", "action", "hours"); err != nil {
		return nil, err
	}
	name, err := requireString(obj, "action")
	if err != nil {
		return nil, err
	}
	action := domain.ChatAction(name)
	switch action {
	case domain.ActionArchive, domain.ActionUnarchive, domain.ActionPin, domain.ActionUnpin, domain.ActionMute, domain.ActionUnmute:
	default:
		return nil, validation(`"action" must be archive, unarchive, pin, unpin, mute or unmute`)
	}
	detail := map[string]any{"action": action}
	var until *time.Time
	if raw, ok := obj["hours"]; ok && raw != nil {
		n, ok := raw.(float64)
		if !ok || n != math.Trunc(n) || n < 1 || n > maxMuteHours {
			return nil, validation(`"hours" must be a whole number from 1 to 8760`)
		}
		if action != domain.ActionMute {
			return nil, validation(`"hours" is only accepted with the action mute`)
		}
		until = domain.Ptr(s.deps.Now().Add(time.Duration(n) * time.Hour))
		detail["hours"] = int64(n)
	}
	jid, err := s.deps.WhatsApp.OrganizeChat(r.Context(), r.PathValue("jid"), action, until)
	if err != nil {
		return nil, err
	}
	s.recordChange(r, domain.AuditChatOrganized, jid, detail)
	return map[string]bool{"ok": true}, nil
}
