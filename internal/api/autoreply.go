package api

import (
	"context"
	"math"
	"net/http"
	"strings"

	"github.com/kelvynkrug/whats-bridge/internal/apperr"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

// The autoreply routes (ADR 0013, ADR 0014, ADR 0016, ADR 0018). POST /auto/reply, POST
// /auto/follow-up, POST /auto/stage and POST /auto/react take only the autoreply token; the
// others take the API token, like every route.

const (
	autoReplyPath = "/auto/reply"
	followUpPath  = "/auto/follow-up"
	stagePath     = "/auto/stage"
	reactPath     = "/auto/react"
	// AutoReplyAgent is the agent of every call made with the autoreply token.
	AutoReplyAgent = "autoreply"
	// maxPauseMinutes caps the minutes of a chat pause (a year).
	maxPauseMinutes = 525_600
)

// AutoReply is the autoreply mode.
type AutoReply interface {
	Reply(ctx context.Context, in domain.AutoReplyInput) (sendID string, etaMs int64, err error)
	FollowUp(ctx context.Context, in domain.FollowUpInput) (sendID string, etaMs int64, err error)
	SetStage(ctx context.Context, in domain.StageInput) (domain.StageChange, error)
	React(ctx context.Context, in domain.ReactionInput) (domain.ReactionResult, error)
	CreateStageLabels(ctx context.Context, agent string) ([]string, error)
	Status(ctx context.Context, chat string) (domain.AutoReplyStatus, *domain.AutoReplyChatView, error)
	Chats(ctx context.Context) (domain.AutoReplyChats, error)
	Pause(ctx context.Context, agent string) error
	Resume(ctx context.Context, agent string) error
	PauseChat(ctx context.Context, chat string, minutes *int64, agent string) (domain.AutoReplyChatView, error)
	ResumeChat(ctx context.Context, chat, agent string) (domain.AutoReplyChatView, error)
}

// autoStatusView is GET /auto: the mode and, with ?chat=, one chat.
type autoStatusView struct {
	domain.AutoReplyStatus
	Chat *domain.AutoReplyChatView `json:"chat"`
}

// authorize decides who may call path: the autoreply token only on /auto/reply,
// /auto/follow-up, /auto/stage and /auto/react, the API token everywhere else. The route the
// mux matched counts too, so an escaped spelling of one is still that route. It returns nil
// when the call goes on.
func (s *Server) authorize(path, header string, st *callState) *apperr.Error {
	if isPublicPath(path) {
		return nil
	}
	api := validBearer(header, s.deps.Token)
	auto := s.deps.AutoReplyToken != "" && validBearer(header, s.deps.AutoReplyToken)
	reply := isAutoTokenPath(path) || isAutoTokenPath(st.route)
	switch {
	case reply && auto:
		st.agent = AutoReplyAgent
		return nil
	case reply && api:
		return apperr.Forbidden("AUTOREPLY_TOKEN_REQUIRED", "this route only takes the autoreply token")
	case auto:
		return apperr.Forbidden("AUTOREPLY_TOKEN_NOT_ALLOWED", "the autoreply token is only accepted on POST /auto/reply, POST /auto/follow-up, POST /auto/stage and POST /auto/react")
	case api:
		// The name is the mode's: a call with the API token never records under it.
		if strings.EqualFold(st.agent, AutoReplyAgent) {
			st.agent = "unknown"
		}
		return nil
	}
	return apperr.New("UNAUTHORIZED", http.StatusUnauthorized, "missing or invalid token")
}

// isAutoTokenPath reports whether path is a route of the autoreply token.
func isAutoTokenPath(path string) bool {
	return path == autoReplyPath || path == followUpPath || path == stagePath || path == reactPath
}

func errAutoReplyDisabled() error {
	return apperr.Conflict("AUTOREPLY_DISABLED", "the autoreply mode is not available on this daemon")
}

func (s *Server) autoReply(_ http.ResponseWriter, r *http.Request) (any, error) {
	obj, err := bodyRecord(r)
	if err != nil {
		return nil, err
	}
	for key := range obj {
		switch key {
		case "chatJid", "text", "replyToMessageId", "ownerApprovalMessageId", "consultForChat":
		default:
			return nil, validation(`unknown field "` + key + `": the autoreply mode only sends text`)
		}
	}
	var in domain.AutoReplyInput
	if in.ChatJID, err = requireString(obj, "chatJid"); err != nil {
		return nil, err
	}
	text, ok := obj["text"].(string)
	if !ok {
		return nil, validation(`"text" is required and must be a string`)
	}
	in.Text = text
	for _, f := range []struct {
		key string
		dst **string
	}{{"ownerApprovalMessageId", &in.OwnerApprovalMessageID}, {"consultForChat", &in.ConsultForChat}} {
		if *f.dst, err = optionalString(obj, f.key); err != nil {
			return nil, err
		}
		if *f.dst != nil && strings.TrimSpace(**f.dst) == "" {
			return nil, validation(`"` + f.key + `" must not be empty`)
		}
	}
	if in.ReplyToMessageID, err = optionalString(obj, "replyToMessageId"); err != nil {
		return nil, err
	}
	if s.deps.AutoReply == nil {
		return nil, errAutoReplyDisabled()
	}
	sendID, etaMs, err := s.deps.AutoReply.Reply(r.Context(), in)
	if err != nil {
		return nil, err
	}
	return map[string]any{"sendId": sendID, "etaMs": etaMs}, nil
}

func (s *Server) autoFollowUp(_ http.ResponseWriter, r *http.Request) (any, error) {
	obj, err := bodyRecord(r)
	if err != nil {
		return nil, err
	}
	for key := range obj {
		if key != "chatJid" && key != "text" {
			return nil, validation(`unknown field "` + key + `": a follow-up only takes "chatJid" and "text"`)
		}
	}
	var in domain.FollowUpInput
	if in.ChatJID, err = requireString(obj, "chatJid"); err != nil {
		return nil, err
	}
	text, ok := obj["text"].(string)
	if !ok {
		return nil, validation(`"text" is required and must be a string`)
	}
	in.Text = text
	if s.deps.AutoReply == nil {
		return nil, errAutoReplyDisabled()
	}
	sendID, etaMs, err := s.deps.AutoReply.FollowUp(r.Context(), in)
	if err != nil {
		return nil, err
	}
	return map[string]any{"sendId": sendID, "etaMs": etaMs}, nil
}

func (s *Server) autoStage(_ http.ResponseWriter, r *http.Request) (any, error) {
	obj, err := bodyRecord(r)
	if err != nil {
		return nil, err
	}
	if err := onlyFields(obj, "a stage change", "chatJid", "stage"); err != nil {
		return nil, err
	}
	var in domain.StageInput
	if in.ChatJID, err = requireString(obj, "chatJid"); err != nil {
		return nil, err
	}
	if in.Stage, err = requireString(obj, "stage"); err != nil {
		return nil, err
	}
	if s.deps.AutoReply == nil {
		return nil, errAutoReplyDisabled()
	}
	change, err := s.deps.AutoReply.SetStage(r.Context(), in)
	if err != nil {
		return nil, err
	}
	return change, nil
}

func (s *Server) autoReact(_ http.ResponseWriter, r *http.Request) (any, error) {
	obj, err := bodyRecord(r)
	if err != nil {
		return nil, err
	}
	if err := onlyFields(obj, "a reaction", "chatJid", "messageId", "emoji"); err != nil {
		return nil, err
	}
	var in domain.ReactionInput
	for _, f := range []struct {
		key string
		dst *string
	}{{"chatJid", &in.ChatJID}, {"messageId", &in.MessageID}, {"emoji", &in.Emoji}} {
		if *f.dst, err = requireString(obj, f.key); err != nil {
			return nil, err
		}
	}
	if s.deps.AutoReply == nil {
		return nil, errAutoReplyDisabled()
	}
	out, err := s.deps.AutoReply.React(r.Context(), in)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// autoStageLabels creates the labels of the stages that do not have one yet. It takes no
// name: the only labels it can create are the ones in WA_AUTOREPLY_STAGES.
func (s *Server) autoStageLabels(_ http.ResponseWriter, r *http.Request) (any, error) {
	if _, err := readBody(r); err != nil {
		return nil, err
	}
	if s.deps.AutoReply == nil {
		return nil, errAutoReplyDisabled()
	}
	created, err := s.deps.AutoReply.CreateStageLabels(r.Context(), s.agent(r))
	if err != nil {
		return nil, err
	}
	return map[string]any{"created": created}, nil
}

func (s *Server) autoStatus(_ http.ResponseWriter, r *http.Request) (any, error) {
	if s.deps.AutoReply == nil {
		return nil, errAutoReplyDisabled()
	}
	chat := ""
	if c := queryString(r.URL.Query(), "chat"); c != nil {
		chat = *c
	}
	st, view, err := s.deps.AutoReply.Status(r.Context(), chat)
	if err != nil {
		return nil, err
	}
	return autoStatusView{AutoReplyStatus: st, Chat: view}, nil
}

// autoChats is GET /auto/chats: the chats the mode is looking after, for the dashboard.
func (s *Server) autoChats(_ http.ResponseWriter, r *http.Request) (any, error) {
	if s.deps.AutoReply == nil {
		return nil, errAutoReplyDisabled()
	}
	return s.deps.AutoReply.Chats(r.Context())
}

// autoSwitch is POST /auto/pause and /auto/resume; both answer GET /auto.
func (s *Server) autoSwitch(pause bool) handlerFunc {
	return func(w http.ResponseWriter, r *http.Request) (any, error) {
		if _, err := readBody(r); err != nil {
			return nil, err
		}
		if s.deps.AutoReply == nil {
			return nil, errAutoReplyDisabled()
		}
		var err error
		if pause {
			err = s.deps.AutoReply.Pause(r.Context(), s.agent(r))
		} else {
			err = s.deps.AutoReply.Resume(r.Context(), s.agent(r))
		}
		if err != nil {
			return nil, err
		}
		return s.autoStatus(w, r)
	}
}

func (s *Server) autoChatPause(_ http.ResponseWriter, r *http.Request) (any, error) {
	b, err := readBody(r)
	if err != nil {
		return nil, err
	}
	var minutes *int64
	if b.Present {
		obj, err := asRecord(b, "body")
		if err != nil {
			return nil, err
		}
		if raw, ok := obj["minutes"]; ok && raw != nil {
			n, ok := raw.(float64)
			if !ok || n != math.Trunc(n) || n < 1 || n > maxPauseMinutes {
				return nil, validation(`"minutes" must be a whole number from 1 to 525600`)
			}
			minutes = domain.Ptr(int64(n))
		}
	}
	if s.deps.AutoReply == nil {
		return nil, errAutoReplyDisabled()
	}
	view, err := s.deps.AutoReply.PauseChat(r.Context(), r.PathValue("jid"), minutes, s.agent(r))
	if err != nil {
		return nil, err
	}
	return map[string]any{"chat": view}, nil
}

func (s *Server) autoChatResume(_ http.ResponseWriter, r *http.Request) (any, error) {
	if _, err := readBody(r); err != nil {
		return nil, err
	}
	if s.deps.AutoReply == nil {
		return nil, errAutoReplyDisabled()
	}
	view, err := s.deps.AutoReply.ResumeChat(r.Context(), r.PathValue("jid"), s.agent(r))
	if err != nil {
		return nil, err
	}
	return map[string]any{"chat": view}, nil
}
