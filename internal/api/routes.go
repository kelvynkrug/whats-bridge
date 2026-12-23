package api

import (
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/apperr"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/events"
	"github.com/kelvynkrug/whats-bridge/internal/logx"
	"github.com/kelvynkrug/whats-bridge/internal/media"
	"github.com/kelvynkrug/whats-bridge/internal/store"
	"github.com/kelvynkrug/whats-bridge/internal/whatsapp"
)

// handlerFunc is a route handler: it returns the JSON body or an error.
type handlerFunc func(w http.ResponseWriter, r *http.Request) (any, error)

// routes registers every route. Paths are written in the original style (":param") and
// that string is the route name recorded in metrics. The catch-all answers unknown
// routes and methods with 404, like the original server.
func (s *Server) routes() (*http.ServeMux, map[string]string) {
	mux := http.NewServeMux()
	names := map[string]string{}
	handle := func(method, path string, h handlerFunc) {
		pattern := method + " " + toPattern(path)
		names[pattern] = path
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			v, err := h(w, r)
			if err != nil {
				s.writeError(w, r, err)
				return
			}
			if v != nil {
				writeJSON(w, http.StatusOK, v)
			}
		})
	}

	handle("GET", "/health", s.health)
	handle("GET", "/session", s.session)
	handle("POST", "/session/pair", s.sessionPair)
	handle("POST", "/session/pair-code", s.sessionPairCode)
	handle("GET", "/chats", s.listChats)
	handle("GET", "/contacts/resolve", s.resolveContact)
	handle("POST", "/contacts/alias", s.setAlias)
	handle("GET", "/contacts/:jid/profile", s.contactProfile)
	handle("GET", "/groups/:jid/participants", s.groupParticipants)
	handle("GET", "/messages", s.listMessages)
	handle("GET", "/search", s.search)
	handle("GET", "/events", s.events)
	handle("POST", "/media/:messageId", s.materialize)
	handle("POST", "/send/draft", s.sendDraft)
	handle("POST", "/send/confirm", s.sendConfirm)
	handle("POST", "/send/edit/draft", s.editDraft)
	handle("POST", "/send/edit/confirm", s.changeConfirm(domain.ActionEdit))
	handle("POST", "/send/delete/draft", s.deleteDraft)
	handle("POST", "/send/delete/confirm", s.changeConfirm(domain.ActionDelete))
	handle("POST", "/send/discard", s.discard)
	handle("POST", "/profile/draft", s.profileDraft)
	handle("POST", "/profile/confirm", s.profileConfirm)
	handle("GET", "/gate", s.gate)
	handle("POST", "/gate/drafts/:id/discard", s.discardByID)
	handle("POST", "/gate/drafts/:id/confirm", s.confirmByID)
	handle("GET", "/status", s.status)
	handle("GET", "/instances", s.instances)
	handle("POST", "/send/cancel", s.cancelSend)
	handle("POST", "/chats/:jid/read", s.markRead)
	handle("POST", "/chats/:jid/history", s.fetchHistory)
	handle("GET", "/labels", s.labels)
	handle("POST", "/chats/:jid/labels", s.labelChat)
	handle("POST", "/chats/:jid/organize", s.organizeChat)
	handle("POST", "/chats/:jid/forget", s.forgetChat)
	handle("POST", "/messages/:id/react", s.react)
	handle("GET", "/metrics/summary", s.metricsSummary)
	handle("GET", "/metrics/calls", s.metricsCalls)
	handle("GET", "/metrics/audit", s.metricsAudit)
	handle("POST", autoReplyPath, s.autoReply)
	handle("POST", followUpPath, s.autoFollowUp)
	handle("POST", stagePath, s.autoStage)
	handle("POST", reactPath, s.autoReact)
	handle("POST", "/auto/stages/labels", s.autoStageLabels)
	handle("GET", "/auto", s.autoStatus)
	handle("POST", "/auto/pause", s.autoSwitch(true))
	handle("POST", "/auto/resume", s.autoSwitch(false))
	handle("GET", "/auto/chats", s.autoChats)
	handle("POST", "/auto/chats/:jid/pause", s.autoChatPause)
	handle("POST", "/auto/chats/:jid/resume", s.autoChatResume)

	// The dashboard: /dashboard redirects to /dashboard/ (the URL a human types), the
	// rest are static files.
	names["GET /dashboard"] = "/dashboard"
	mux.HandleFunc("GET /dashboard", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "/dashboard/")
		w.WriteHeader(http.StatusPermanentRedirect)
	})
	names["GET /dashboard/{path...}"] = "/dashboard/*"
	mux.HandleFunc("GET /dashboard/{path...}", func(w http.ResponseWriter, r *http.Request) {
		if !s.static.serve(w, r, r.PathValue("path")) {
			s.notFound(w, r)
		}
	})
	mux.HandleFunc("/", s.notFound)
	return mux, names
}

// toPattern turns "/groups/:jid/participants" into "/groups/{jid}/participants".
func toPattern(path string) string {
	parts := strings.Split(path, "/")
	for i, p := range parts {
		if strings.HasPrefix(p, ":") {
			parts[i] = "{" + p[1:] + "}"
		}
	}
	return strings.Join(parts, "/")
}

func (s *Server) agent(r *http.Request) string { return AgentFrom(r.Context()) }

// ------------------------------------------------------------------ session

type healthSession struct {
	State domain.SessionStatus `json:"state"`
	Since int64                `json:"since"`
}

// health is the only route without auth; any local process reads it, so it carries the
// minimum: the session state without the account number, the QR or the last error.
func (s *Server) health(_ http.ResponseWriter, _ *http.Request) (any, error) {
	session := s.deps.WhatsApp.SessionState()
	return map[string]any{
		"ok":      true,
		"version": s.deps.Version,
		"session": healthSession{State: session.State, Since: session.Since},
		// Without token on purpose: the dashboard needs to know which number it is
		// before login. Label, color and the token path only, never the token.
		"account": s.deps.Account,
	}, nil
}

func (s *Server) session(_ http.ResponseWriter, _ *http.Request) (any, error) {
	return s.deps.WhatsApp.SessionState(), nil
}

// sessionPair drops the session and starts pairing without blocking the response.
func (s *Server) sessionPair(_ http.ResponseWriter, r *http.Request) (any, error) {
	if _, err := readBody(r); err != nil {
		return nil, err
	}
	go func() {
		if err := s.deps.WhatsApp.ForcePair(s.ctx); err != nil {
			s.deps.Log.Error("failed to force pairing", "err", err)
		}
	}()
	return map[string]bool{"started": true}, nil
}

// sessionPairCode asks for the code that links the device by phone number, during a
// pairing round already started.
func (s *Server) sessionPairCode(_ http.ResponseWriter, r *http.Request) (any, error) {
	obj, err := bodyRecord(r)
	if err != nil {
		return nil, err
	}
	raw, err := requireString(obj, "phone")
	if err != nil {
		return nil, err
	}
	digits := pairPhoneDigits(raw)
	if digits == "" {
		return nil, validation(`"phone" must be the account number with country code, such as +55 11 99999-8888`)
	}
	code, err := s.deps.WhatsApp.PairCode(r.Context(), digits)
	if err != nil {
		return nil, err
	}
	return map[string]string{"code": code}, nil
}

// pairPhoneDigits keeps the digits of a phone number written with +, spaces, dashes,
// dots or parentheses, or returns "" when it is anything else or not 8 to 15 digits long
// (E.164).
func pairPhoneDigits(raw string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case strings.ContainsRune("+ -.()", r):
		default:
			return ""
		}
	}
	if n := b.Len(); n < 8 || n > 15 {
		return ""
	}
	return b.String()
}

// ------------------------------------------------------------------ reading

// chatView always carries phoneJid (null when unknown); only GET /chats exposes it.
type chatView struct {
	domain.ChatSummary
	PhoneJID *string `json:"phoneJid"`
}

// messageView always carries senderPhoneJid; only GET /messages exposes it.
type messageView struct {
	domain.StoredMessage
	SenderPhoneJID *string `json:"senderPhoneJid"`
}

func (s *Server) listChats(_ http.ResponseWriter, r *http.Request) (any, error) {
	q := r.URL.Query()
	limit, err := queryInt(q, "limit", 30)
	if err != nil {
		return nil, err
	}
	onlyUnread := queryBool(q, "only_unread", false)
	chats, err := s.deps.Store.ListChats(clampInt(limit), onlyUnread)
	if err != nil {
		return nil, err
	}
	out := make([]chatView, 0, len(chats))
	for _, c := range chats {
		out = append(out, chatView{ChatSummary: c, PhoneJID: c.PhoneJID})
	}
	return map[string]any{"chats": out}, nil
}

func (s *Server) resolveContact(_ http.ResponseWriter, r *http.Request) (any, error) {
	q := queryString(r.URL.Query(), "q")
	if q == nil || *q == "" {
		return nil, validation(`"q" is required`)
	}
	matches, err := s.deps.Store.ResolveContact(*q)
	if err != nil {
		return nil, err
	}
	return map[string]any{"matches": matches}, nil
}

func (s *Server) setAlias(_ http.ResponseWriter, r *http.Request) (any, error) {
	b, err := readBody(r)
	if err != nil {
		return nil, err
	}
	obj, err := asRecord(b, "body")
	if err != nil {
		return nil, err
	}
	alias, err := requireString(obj, "alias")
	if err != nil {
		return nil, err
	}
	jid, err := requireString(obj, "jid")
	if err != nil {
		return nil, err
	}
	if err := s.deps.Store.SetAlias(alias, jid); err != nil {
		return nil, err
	}
	s.recordChange(r, domain.AuditAliasSet, jid, map[string]any{"alias": alias})
	return map[string]bool{"ok": true}, nil
}

// recordChange leaves an audit event of a change that does not go through the gate.
func (s *Server) recordChange(r *http.Request, action domain.AuditAction, jid string, detail map[string]any) {
	if err := s.deps.Audit.Record(domain.AuditEvent{
		TS:      s.deps.Now().UnixMilli(),
		TraceID: logx.TraceID(r.Context()),
		Agent:   s.agent(r),
		Action:  action,
		ChatJID: &jid,
		Outcome: domain.CallOK,
		Detail:  detail,
	}); err != nil {
		s.deps.Log.ErrorContext(r.Context(), "failed to record audit event", "err", err)
	}
}

func (s *Server) contactProfile(_ http.ResponseWriter, r *http.Request) (any, error) {
	return s.deps.WhatsApp.ContactProfile(r.Context(), r.PathValue("jid"))
}

// groupParticipants syncs the members first (refresh=true forces a WhatsApp query),
// then answers from the store, where names are resolved and numbers masked.
func (s *Server) groupParticipants(_ http.ResponseWriter, r *http.Request) (any, error) {
	refresh := queryBool(r.URL.Query(), "refresh", false)
	jid := r.PathValue("jid")
	if _, err := s.deps.WhatsApp.GetGroupParticipants(r.Context(), jid, refresh, 0); err != nil {
		return nil, err
	}
	members, err := s.deps.Store.ListGroupMembers(jid)
	if err != nil {
		return nil, err
	}
	return map[string]any{"participants": members}, nil
}

// optionalSince reads ?since= only when present ("" counts as 0, like Number("")).
func optionalSince(r *http.Request) (*int64, error) {
	q := r.URL.Query()
	if queryString(q, "since") == nil {
		return nil, nil
	}
	v, err := queryInt(q, "since", 0)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

func (s *Server) listMessages(_ http.ResponseWriter, r *http.Request) (any, error) {
	q := r.URL.Query()
	chat := queryString(q, "chat")
	if chat == nil || *chat == "" {
		return nil, validation(`"chat" is required`)
	}
	limit, err := queryInt(q, "limit", 50)
	if err != nil {
		return nil, err
	}
	since, err := optionalSince(r)
	if err != nil {
		return nil, err
	}
	msgs, err := s.deps.Store.ListMessages(*chat, clampInt(limit), since)
	if err != nil {
		return nil, err
	}
	out := make([]messageView, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, messageView{StoredMessage: m, SenderPhoneJID: m.SenderPhoneJID})
	}
	return map[string]any{"messages": out}, nil
}

// search is the FTS5 search over message text and transcripts, newest first.
func (s *Server) search(_ http.ResponseWriter, r *http.Request) (any, error) {
	q := r.URL.Query()
	query := queryString(q, "q")
	if query == nil || *query == "" || !hasFtsTerms(*query) {
		return nil, validation(`"q" is required`)
	}
	var chat *string
	if c := queryString(q, "chat"); c != nil && *c != "" {
		chat = c
	}
	limit, err := queryInt(q, "limit", 20)
	if err != nil {
		return nil, err
	}
	limit = min(max(limit, 1), searchMaxLimit)
	since, err := optionalSince(r)
	if err != nil {
		return nil, err
	}
	hits, err := s.deps.Store.SearchMessages(store.SearchMessagesOptions{Query: *query, ChatJID: chat, Since: since, Limit: int(limit)})
	if err != nil {
		return nil, err
	}
	for i := range hits {
		hits[i].Message.SenderPhoneJID = nil
	}
	return map[string]any{"hits": hits}, nil
}

type helloSession struct {
	State domain.SessionStatus `json:"state"`
	Since int64                `json:"since"`
}

type hello struct {
	Version string       `json:"version"`
	Session helloSession `json:"session"`
}

// events streams new messages (SSE): "ready" on connect, "message" per new message and
// a keep-alive comment every 25s. ?from_me=true includes own messages, ?chat= filters.
func (s *Server) events(w http.ResponseWriter, r *http.Request) (any, error) {
	hub := s.deps.Events
	if !hub.HasRoom() {
		return nil, apperr.TooManyRequests("TOO_MANY_STREAMS", "too many open event streams")
	}
	q := r.URL.Query()
	filter := events.Filter{IncludeFromMe: queryBool(q, "from_me", false)}
	if c := queryString(q, "chat"); c != nil {
		filter.ChatJID = *c
	}
	session := s.deps.WhatsApp.SessionState()
	rc := http.NewResponseController(w)
	client, ok := hub.Attach(filter, hello{
		Version: s.deps.Version,
		Session: helloSession{State: session.State, Since: session.Since},
	}, func() { _ = rc.SetWriteDeadline(time.Now()) })
	if !ok {
		return nil, apperr.TooManyRequests("TOO_MANY_STREAMS", "too many open event streams")
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache, no-transform")
	h.Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	_ = rc.Flush()
	_ = client.Pump(r.Context(), w, rc.Flush)
	return nil, nil
}

// ------------------------------------------------------------------ media and sending

func (s *Server) materialize(_ http.ResponseWriter, r *http.Request) (any, error) {
	b, err := readBody(r)
	if err != nil {
		return nil, err
	}
	if b.Value == nil {
		b = body{Present: true, Value: map[string]any{}}
	}
	obj, err := asRecord(b, "body")
	if err != nil {
		return nil, err
	}
	transcribe, err := optionalBoolean(obj, "transcribe")
	if err != nil {
		return nil, err
	}
	frames, err := optionalBoolean(obj, "frames")
	if err != nil {
		return nil, err
	}
	return s.deps.Media.Materialize(r.Context(), r.PathValue("messageId"), media.MaterializeOptions{Transcribe: transcribe, Frames: frames})
}

// bodyRecord reads the body and requires a JSON object.
func bodyRecord(r *http.Request) (map[string]any, error) {
	b, err := readBody(r)
	if err != nil {
		return nil, err
	}
	return asRecord(b, "body")
}

func (s *Server) sendDraft(_ http.ResponseWriter, r *http.Request) (any, error) {
	obj, err := bodyRecord(r)
	if err != nil {
		return nil, err
	}
	var in domain.DraftInput
	if in.To, err = requireString(obj, "to"); err != nil {
		return nil, err
	}
	if in.Text, err = optionalString(obj, "text"); err != nil {
		return nil, err
	}
	if in.MediaPath, err = optionalString(obj, "mediaPath"); err != nil {
		return nil, err
	}
	if in.Caption, err = optionalString(obj, "caption"); err != nil {
		return nil, err
	}
	if in.QuoteMessageID, err = optionalString(obj, "quoteMessageId"); err != nil {
		return nil, err
	}
	if in.Mentions, _, err = optionalStringArray(obj, "mentions"); err != nil {
		return nil, err
	}
	return s.deps.Gate.Draft(r.Context(), in, s.agent(r))
}

func (s *Server) sendConfirm(_ http.ResponseWriter, r *http.Request) (any, error) {
	obj, err := bodyRecord(r)
	if err != nil {
		return nil, err
	}
	token, err := requireString(obj, "confirmToken")
	if err != nil {
		return nil, err
	}
	urgent, acknowledge, err := confirmExtras(obj)
	if err != nil {
		return nil, err
	}
	sendID, etaMs, err := s.deps.Gate.Confirm(r.Context(), token, urgent, acknowledge, s.agent(r))
	if err != nil {
		return nil, err
	}
	return map[string]any{"sendId": sendID, "etaMs": etaMs}, nil
}

func (s *Server) editDraft(_ http.ResponseWriter, r *http.Request) (any, error) {
	obj, err := bodyRecord(r)
	if err != nil {
		return nil, err
	}
	messageID, err := requireString(obj, "messageId")
	if err != nil {
		return nil, err
	}
	text, err := requireString(obj, "text")
	if err != nil {
		return nil, err
	}
	return s.deps.Gate.DraftEdit(r.Context(), messageID, text, s.agent(r))
}

func (s *Server) deleteDraft(_ http.ResponseWriter, r *http.Request) (any, error) {
	obj, err := bodyRecord(r)
	if err != nil {
		return nil, err
	}
	messageID, err := requireString(obj, "messageId")
	if err != nil {
		return nil, err
	}
	return s.deps.Gate.DraftDelete(r.Context(), messageID, s.agent(r))
}

func (s *Server) changeConfirm(action domain.DraftAction) handlerFunc {
	return func(_ http.ResponseWriter, r *http.Request) (any, error) {
		obj, err := bodyRecord(r)
		if err != nil {
			return nil, err
		}
		token, err := requireString(obj, "confirmToken")
		if err != nil {
			return nil, err
		}
		return s.deps.Gate.ConfirmChange(r.Context(), token, action, s.agent(r))
	}
}

func (s *Server) profileDraft(_ http.ResponseWriter, r *http.Request) (any, error) {
	obj, err := bodyRecord(r)
	if err != nil {
		return nil, err
	}
	var in domain.ProfileChangeInput
	if in.Name, err = optionalString(obj, "name"); err != nil {
		return nil, err
	}
	if in.About, err = optionalString(obj, "about"); err != nil {
		return nil, err
	}
	if in.PhotoPath, err = optionalString(obj, "photoPath"); err != nil {
		return nil, err
	}
	return s.deps.Gate.DraftProfile(r.Context(), in, s.agent(r))
}

func (s *Server) profileConfirm(_ http.ResponseWriter, r *http.Request) (any, error) {
	obj, err := bodyRecord(r)
	if err != nil {
		return nil, err
	}
	token, err := requireString(obj, "confirmToken")
	if err != nil {
		return nil, err
	}
	return s.deps.Gate.ConfirmProfile(r.Context(), token, s.agent(r))
}

func (s *Server) discard(_ http.ResponseWriter, r *http.Request) (any, error) {
	obj, err := bodyRecord(r)
	if err != nil {
		return nil, err
	}
	token, err := requireString(obj, "confirmToken")
	if err != nil {
		return nil, err
	}
	discarded, err := s.deps.Gate.Discard(r.Context(), token, s.agent(r))
	if err != nil {
		return nil, err
	}
	return map[string]bool{"discarded": discarded}, nil
}

// gate is the gate state for the dashboard. Drafts carry an opaque id, used by the
// /gate/drafts routes; the confirm token never appears here.
func (s *Server) gate(_ http.ResponseWriter, r *http.Request) (any, error) {
	return s.deps.Gate.Snapshot(r.Context())
}

func (s *Server) discardByID(_ http.ResponseWriter, r *http.Request) (any, error) {
	if _, err := readBody(r); err != nil {
		return nil, err
	}
	discarded, err := s.deps.Gate.DiscardByID(r.Context(), r.PathValue("id"), s.agent(r))
	if err != nil {
		return nil, err
	}
	return map[string]bool{"discarded": discarded}, nil
}

// confirmExtras reads the optional urgent and acknowledge fields of a send confirmation.
func confirmExtras(obj map[string]any) (bool, []string, error) {
	urgent, err := optionalBoolean(obj, "urgent")
	if err != nil {
		return false, nil, err
	}
	acknowledge, _, err := optionalStringArray(obj, "acknowledge")
	if err != nil {
		return false, nil, err
	}
	return urgent != nil && *urgent, acknowledge, nil
}

// confirmByID is the dashboard approving a draft. The body is optional and takes the same
// urgent and acknowledge fields as /send/confirm.
func (s *Server) confirmByID(_ http.ResponseWriter, r *http.Request) (any, error) {
	b, err := readBody(r)
	if err != nil {
		return nil, err
	}
	obj := map[string]any{}
	if b.Present {
		if obj, err = asRecord(b, "body"); err != nil {
			return nil, err
		}
	}
	urgent, acknowledge, err := confirmExtras(obj)
	if err != nil {
		return nil, err
	}
	sendID, etaMs, err := s.deps.Gate.ConfirmByID(r.Context(), r.PathValue("id"), urgent, acknowledge, s.agent(r))
	if err != nil {
		return nil, err
	}
	return map[string]any{"sendId": sendID, "etaMs": etaMs}, nil
}

func (s *Server) cancelSend(_ http.ResponseWriter, r *http.Request) (any, error) {
	obj, err := bodyRecord(r)
	if err != nil {
		return nil, err
	}
	sendID, err := requireString(obj, "sendId")
	if err != nil {
		return nil, err
	}
	cancelled, stage, err := s.deps.Gate.Cancel(r.Context(), sendID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"cancelled": cancelled, "stage": stage}, nil
}

func (s *Server) markRead(_ http.ResponseWriter, r *http.Request) (any, error) {
	if _, err := readBody(r); err != nil {
		return nil, err
	}
	if err := s.deps.WhatsApp.MarkRead(r.Context(), r.PathValue("jid")); err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, nil
}

// forgetChat deletes what is stored of the conversation with a person.
func (s *Server) forgetChat(_ http.ResponseWriter, r *http.Request) (any, error) {
	if _, err := readBody(r); err != nil {
		return nil, err
	}
	return s.deps.Gate.ForgetChat(r.Context(), r.PathValue("jid"), s.agent(r))
}

// fetchHistory asks the phone for messages older than the oldest one stored in a chat.
func (s *Server) fetchHistory(_ http.ResponseWriter, r *http.Request) (any, error) {
	b, err := readBody(r)
	if err != nil {
		return nil, err
	}
	count := whatsapp.MaxHistoryFetch
	if b.Present {
		obj, err := asRecord(b, "body")
		if err != nil {
			return nil, err
		}
		if raw, ok := obj["count"]; ok && raw != nil {
			n, ok := raw.(float64)
			if !ok || n != math.Trunc(n) || n < 1 || n > whatsapp.MaxHistoryFetch {
				return nil, validation(`"count" must be a whole number from 1 to 50`)
			}
			count = int(n)
		}
	}
	return s.deps.WhatsApp.FetchHistory(r.Context(), r.PathValue("jid"), count)
}

// react resolves the chat of the message from the store and reacts with an emoji.
func (s *Server) react(_ http.ResponseWriter, r *http.Request) (any, error) {
	obj, err := bodyRecord(r)
	if err != nil {
		return nil, err
	}
	emoji, err := requireString(obj, "emoji")
	if err != nil {
		return nil, err
	}
	id := r.PathValue("id")
	msg, err := s.deps.Store.GetMessage(id)
	if err != nil {
		return nil, err
	}
	if msg == nil {
		return nil, apperr.NotFound("NOT_FOUND", `message "`+id+`" not found`)
	}
	// A reaction reaches the other person like a message does, so the blocklist applies.
	if err := s.deps.Gate.CheckNotBlocked(r.Context(), msg.ChatJID, AgentFrom(r.Context()), "react"); err != nil {
		return nil, err
	}
	if err := s.deps.WhatsApp.React(r.Context(), msg.ChatJID, id, emoji); err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, nil
}

// ------------------------------------------------------------------ observability

func (s *Server) status(_ http.ResponseWriter, r *http.Request) (any, error) {
	return s.deps.Status.Snapshot(r.Context())
}

func (s *Server) instances(_ http.ResponseWriter, r *http.Request) (any, error) {
	return map[string]any{"instances": s.deps.Instances.List(r.Context())}, nil
}

func (s *Server) metricsSummary(_ http.ResponseWriter, r *http.Request) (any, error) {
	window, err := queryInt(r.URL.Query(), "window", 86_400_000)
	if err != nil {
		return nil, err
	}
	return s.deps.Metrics.Summary(window)
}

// metricsCalls lists the latest calls. With errors=true it lists only failed calls of the
// last window ms (same default as /metrics/summary), so the list matches totals.errors.
func (s *Server) metricsCalls(_ http.ResponseWriter, r *http.Request) (any, error) {
	q := r.URL.Query()
	limit, err := queryInt(q, "limit", 100)
	if err != nil {
		return nil, err
	}
	var calls []domain.CallRecord
	if queryBool(q, "errors", false) {
		window, werr := queryInt(q, "window", 86_400_000)
		if werr != nil {
			return nil, werr
		}
		calls, err = s.deps.Metrics.RecentErrorCalls(window, clampInt(limit))
	} else {
		calls, err = s.deps.Metrics.RecentCalls(clampInt(limit))
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"calls": calls}, nil
}

func (s *Server) metricsAudit(_ http.ResponseWriter, r *http.Request) (any, error) {
	limit, err := queryInt(r.URL.Query(), "limit", 100)
	if err != nil {
		return nil, err
	}
	evs, err := s.deps.Audit.Recent(clampInt(limit))
	if err != nil {
		return nil, err
	}
	return map[string]any{"events": evs}, nil
}

// clampInt narrows an int64 to the platform int.
func clampInt(v int64) int {
	const maxInt = int64(^uint(0) >> 1)
	const minInt = -maxInt - 1
	switch {
	case v > maxInt:
		return int(maxInt)
	case v < minInt:
		return int(minInt)
	}
	return int(v)
}
