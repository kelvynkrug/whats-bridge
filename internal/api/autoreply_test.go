package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kelvynkrug/whats-bridge/internal/apperr"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

const autoToken = "auto-token"

type stubAuto struct {
	replies   []domain.AutoReplyInput
	followUps []domain.FollowUpInput
	stages    []domain.StageInput
	reactions []domain.ReactionInput
	calls     []string
	err       error
}

func (a *stubAuto) Reply(_ context.Context, in domain.AutoReplyInput) (string, int64, error) {
	a.replies = append(a.replies, in)
	return "send-1", 1234, a.err
}

func (a *stubAuto) FollowUp(_ context.Context, in domain.FollowUpInput) (string, int64, error) {
	a.followUps = append(a.followUps, in)
	return "send-2", 4321, a.err
}

func (a *stubAuto) SetStage(_ context.Context, in domain.StageInput) (domain.StageChange, error) {
	a.stages = append(a.stages, in)
	return domain.StageChange{ChatJID: in.ChatJID, Stage: in.Stage, Removed: []string{}, Changed: true}, a.err
}

func (a *stubAuto) React(_ context.Context, in domain.ReactionInput) (domain.ReactionResult, error) {
	a.reactions = append(a.reactions, in)
	return domain.ReactionResult(in), a.err
}

func (a *stubAuto) CreateStageLabels(_ context.Context, agent string) ([]string, error) {
	a.calls = append(a.calls, "create-labels "+agent)
	return []string{"Novo"}, a.err
}

func (a *stubAuto) Status(_ context.Context, chat string) (domain.AutoReplyStatus, *domain.AutoReplyChatView, error) {
	a.calls = append(a.calls, "status "+chat)
	var view *domain.AutoReplyChatView
	if chat != "" {
		view = &domain.AutoReplyChatView{ChatJID: chat}
	}
	return domain.AutoReplyStatus{Enabled: true, Active: true, PausedChats: []domain.AutoReplyChatView{}}, view, nil
}

func (a *stubAuto) Chats(_ context.Context) (domain.AutoReplyChats, error) {
	a.calls = append(a.calls, "chats")
	return domain.AutoReplyChats{WindowMs: 1, Chats: []domain.AutoReplyChatItem{{ChatJID: "5511@s.whatsapp.net", State: "on"}}}, a.err
}

func (a *stubAuto) Pause(_ context.Context, agent string) error {
	a.calls = append(a.calls, "pause "+agent)
	return nil
}

func (a *stubAuto) Resume(_ context.Context, agent string) error {
	a.calls = append(a.calls, "resume "+agent)
	return a.err
}

func (a *stubAuto) PauseChat(_ context.Context, chat string, minutes *int64, agent string) (domain.AutoReplyChatView, error) {
	m := "nil"
	if minutes != nil {
		m = strings.Repeat("x", int(*minutes))
	}
	a.calls = append(a.calls, "pause-chat "+chat+" "+m+" "+agent)
	return domain.AutoReplyChatView{ChatJID: chat, Paused: true, Reason: domain.Ptr("manual")}, nil
}

func (a *stubAuto) ResumeChat(_ context.Context, chat, agent string) (domain.AutoReplyChatView, error) {
	a.calls = append(a.calls, "resume-chat "+chat+" "+agent)
	return domain.AutoReplyChatView{ChatJID: chat}, nil
}

func newAutoServer(t *testing.T, auto AutoReply, autoTok string) (*Server, *recordingMetrics) {
	t.Helper()
	m := &recordingMetrics{}
	s := newTestServer(t, func(d *Deps) {
		d.AutoReply = auto
		d.AutoReplyToken = autoTok
		d.Metrics = m
	})
	return s, m
}

func callAs(t *testing.T, s *Server, token, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-WA-Agent", "executor")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	return env.Error.Code
}

func TestAutoReplyTokenOnlyOnItsRoute(t *testing.T) {
	auto := &stubAuto{}
	s, m := newAutoServer(t, auto, autoToken)

	rec := callAs(t, s, autoToken, "POST", "/auto/reply", `{"chatJid":"5511@s.whatsapp.net","text":"oi","replyToMessageId":"m1"}`)
	if rec.Code != 200 || rec.Body.String() != `{"etaMs":1234,"sendId":"send-1"}` {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(auto.replies) != 1 || auto.replies[0].ReplyToMessageID == nil || *auto.replies[0].ReplyToMessageID != "m1" {
		t.Fatalf("replies %+v", auto.replies)
	}
	if calls := m.all(); len(calls) != 1 || calls[0].Agent != AutoReplyAgent || calls[0].Tool != "/auto/reply" {
		t.Fatalf("metrics %+v", calls)
	}

	rec = callAs(t, s, testToken, "POST", "/auto/reply", `{"chatJid":"5511@s.whatsapp.net","text":"oi"}`)
	if rec.Code != 403 || errorCode(t, rec) != "AUTOREPLY_TOKEN_REQUIRED" {
		t.Fatalf("API token on /auto/reply: %d %s", rec.Code, rec.Body)
	}
	if rec := callAs(t, s, testToken, "POST", "/auto/%72eply", `{"chatJid":"5511@s.whatsapp.net","text":"oi"}`); rec.Code != 403 && rec.Code != 404 {
		t.Fatalf("API token on an escaped /auto/reply: %d %s", rec.Code, rec.Body)
	}
	if len(auto.replies) != 1 {
		t.Fatal("the API token reached the mode through an escaped path")
	}
	for _, tok := range []string{"", "wrong"} {
		if rec := callAs(t, s, tok, "POST", "/auto/reply", `{}`); rec.Code != 401 {
			t.Fatalf("token %q on /auto/reply: %d", tok, rec.Code)
		}
	}

	for _, route := range [][2]string{
		{"GET", "/chats"}, {"GET", "/messages?chat=x"}, {"GET", "/events"}, {"POST", "/send/draft"},
		{"POST", "/send/confirm"}, {"GET", "/gate"}, {"POST", "/gate/drafts/x/confirm"}, {"GET", "/auto"},
		{"POST", "/auto/pause"}, {"POST", "/auto/resume"}, {"GET", "/auto/chats"}, {"POST", "/auto/chats/x/resume"},
		{"POST", "/chats/x/forget"},
		{"GET", "/metrics/audit"}, {"GET", "/session"}, {"GET", "/nope"},
	} {
		rec := callAs(t, s, autoToken, route[0], route[1], "")
		if rec.Code != 403 || errorCode(t, rec) != "AUTOREPLY_TOKEN_NOT_ALLOWED" {
			t.Errorf("autoreply token on %s %s: %d %s", route[0], route[1], rec.Code, rec.Body)
		}
	}
	if len(auto.calls) != 0 || len(auto.replies) != 1 {
		t.Fatalf("a refused call reached the mode: %v", auto.calls)
	}
	if rec := callAs(t, s, autoToken, "GET", "/health", ""); rec.Code != 200 {
		t.Fatalf("/health stays public: %d", rec.Code)
	}
}

func TestAutoStageRoute(t *testing.T) {
	auto := &stubAuto{}
	s, _ := newAutoServer(t, auto, autoToken)
	const body = `{"chatJid":"5511@s.whatsapp.net","stage":"Proposta"}`
	rec := callAs(t, s, autoToken, "POST", "/auto/stage", body)
	if rec.Code != 200 || rec.Body.String() != `{"chatJid":"5511@s.whatsapp.net","stage":"Proposta","removed":[],"changed":true}` {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := callAs(t, s, testToken, "POST", "/auto/stage", body); rec.Code != 403 || errorCode(t, rec) != "AUTOREPLY_TOKEN_REQUIRED" {
		t.Fatalf("API token on /auto/stage: %d %s", rec.Code, rec.Body)
	}
	for _, bad := range []string{`{"chatJid":"5511@s.whatsapp.net"}`, `{"stage":"Proposta"}`, `{"chatJid":"5511@s.whatsapp.net","stage":["Proposta"]}`,
		`{"chatJid":"5511@s.whatsapp.net","stage":"Proposta","label":"VIP"}`} {
		if rec := callAs(t, s, autoToken, "POST", "/auto/stage", bad); rec.Code != 400 {
			t.Errorf("%s: %d", bad, rec.Code)
		}
	}
	for _, route := range [][2]string{{"GET", "/labels"}, {"POST", "/chats/5511@s.whatsapp.net/labels"}, {"POST", "/chats/5511@s.whatsapp.net/organize"}} {
		if rec := callAs(t, s, autoToken, route[0], route[1], `{}`); rec.Code != 403 {
			t.Errorf("autoreply token on %s: %d", route[1], rec.Code)
		}
	}
	if len(auto.stages) != 1 || auto.stages[0].Stage != "Proposta" {
		t.Fatalf("stages %+v", auto.stages)
	}
}

func TestAutoReactRoute(t *testing.T) {
	auto := &stubAuto{}
	s, _ := newAutoServer(t, auto, autoToken)
	const body = `{"chatJid":"5511@s.whatsapp.net","messageId":"m1","emoji":"🙏"}`
	if rec := callAs(t, s, autoToken, "POST", "/auto/react", body); rec.Code != 200 || rec.Body.String() != body {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := callAs(t, s, testToken, "POST", "/auto/react", body); rec.Code != 403 || errorCode(t, rec) != "AUTOREPLY_TOKEN_REQUIRED" {
		t.Fatalf("API token on /auto/react: %d %s", rec.Code, rec.Body)
	}
	for _, bad := range []string{`{"messageId":"m1","emoji":"🙏"}`, `{"chatJid":"5511@s.whatsapp.net","emoji":"🙏"}`, `{"chatJid":"5511@s.whatsapp.net","messageId":"m1"}`,
		`{"chatJid":"5511@s.whatsapp.net","messageId":"m1","emoji":"🙏","text":"oi"}`} {
		if rec := callAs(t, s, autoToken, "POST", "/auto/react", bad); rec.Code != 400 {
			t.Errorf("%s: %d", bad, rec.Code)
		}
	}
	if rec := callAs(t, s, autoToken, "POST", "/messages/m1/react", `{"emoji":"🙏"}`); rec.Code != 403 {
		t.Errorf("autoreply token on /messages/m1/react: %d", rec.Code)
	}
	if len(auto.reactions) != 1 {
		t.Fatalf("reactions %+v", auto.reactions)
	}
}

func TestAutoReplyWithoutAToken(t *testing.T) {
	s, _ := newAutoServer(t, &stubAuto{}, "")
	req := httptest.NewRequest("POST", "/auto/reply", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer ")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Fatalf("an empty token opened /auto/reply: %d", rec.Code)
	}
	if rec := callAs(t, s, testToken, "GET", "/chats", ""); rec.Code != 200 {
		t.Fatalf("API token: %d", rec.Code)
	}
}

func TestAutoReplyBody(t *testing.T) {
	auto := &stubAuto{}
	s, _ := newAutoServer(t, auto, autoToken)
	for _, body := range []string{
		`{"chatJid":"5511@s.whatsapp.net","text":"oi","mediaPath":"/tmp/x.jpg"}`,
		`{"chatJid":"5511@s.whatsapp.net","text":"oi","mentions":["Ana"]}`,
		`{"chatJid":"5511@s.whatsapp.net"}`,
		`{"chatJid":"5511@s.whatsapp.net","text":3}`,
		`{"text":"oi"}`,
		`[]`,
	} {
		rec := callAs(t, s, autoToken, "POST", "/auto/reply", body)
		if rec.Code != 400 || errorCode(t, rec) != "VALIDATION" {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	if len(auto.replies) != 0 {
		t.Fatalf("invalid bodies reached the mode: %+v", auto.replies)
	}
	rec := callAs(t, s, autoToken, "POST", "/auto/reply", `{"chatJid":"5511@s.whatsapp.net","text":"  "}`)
	if rec.Code != 200 || len(auto.replies) != 1 {
		t.Fatalf("a blank text goes to the mode, which refuses and audits it: %d", rec.Code)
	}

	auto.err = apperr.TooManyRequests("RATE_LIMITED", "no").WithDetail(map[string]any{"scope": "auto_hour", "retryAfterMs": int64(5)})
	rec = callAs(t, s, autoToken, "POST", "/auto/reply", `{"chatJid":"5511@s.whatsapp.net","text":"oi"}`)
	if rec.Code != 429 || !strings.Contains(rec.Body.String(), `"scope":"auto_hour"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestAutoReplySwitchRoutes(t *testing.T) {
	auto := &stubAuto{}
	s, _ := newAutoServer(t, auto, autoToken)
	rec := callAs(t, s, testToken, "GET", "/auto?chat=5511@s.whatsapp.net", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"chat":{"chatJid":"5511@s.whatsapp.net"`) ||
		!strings.Contains(rec.Body.String(), `"pausedChats":[]`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := callAs(t, s, testToken, "GET", "/auto", ""); !strings.Contains(rec.Body.String(), `"chat":null`) {
		t.Fatalf("chat must be null without ?chat=: %s", rec.Body)
	}
	if rec := callAs(t, s, testToken, "POST", "/auto/pause", ""); rec.Code != 200 {
		t.Fatalf("pause %d %s", rec.Code, rec.Body)
	}
	if rec := callAs(t, s, testToken, "POST", "/auto/resume", ""); rec.Code != 200 {
		t.Fatalf("resume %d %s", rec.Code, rec.Body)
	}
	if rec := callAs(t, s, testToken, "POST", "/auto/chats/5511@s.whatsapp.net/pause", `{"minutes":3}`); rec.Code != 200 ||
		!strings.Contains(rec.Body.String(), `"paused":true`) {
		t.Fatalf("pause chat %d %s", rec.Code, rec.Body)
	}
	if rec := callAs(t, s, testToken, "POST", "/auto/chats/5511@s.whatsapp.net/pause", ""); rec.Code != 200 {
		t.Fatalf("pause chat without body %d", rec.Code)
	}
	for _, body := range []string{`{"minutes":0}`, `{"minutes":1.5}`, `{"minutes":"3"}`, `{"minutes":999999}`} {
		if rec := callAs(t, s, testToken, "POST", "/auto/chats/5511@s.whatsapp.net/pause", body); rec.Code != 400 {
			t.Errorf("%s: %d", body, rec.Code)
		}
	}
	if rec := callAs(t, s, testToken, "POST", "/auto/chats/5511@s.whatsapp.net/resume", ""); rec.Code != 200 {
		t.Fatalf("resume chat %d", rec.Code)
	}
	want := []string{
		"status 5511@s.whatsapp.net", "status ", "pause executor", "status ", "resume executor", "status ",
		"pause-chat 5511@s.whatsapp.net xxx executor", "pause-chat 5511@s.whatsapp.net nil executor",
		"resume-chat 5511@s.whatsapp.net executor",
	}
	if strings.Join(auto.calls, "|") != strings.Join(want, "|") {
		t.Fatalf("calls\n%v\nwant\n%v", auto.calls, want)
	}

	auto.err = apperr.Conflict("AUTOREPLY_DISABLED", "off")
	if rec := callAs(t, s, testToken, "POST", "/auto/resume", ""); rec.Code != 409 || errorCode(t, rec) != "AUTOREPLY_DISABLED" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestAutoReplyChatsRoute(t *testing.T) {
	auto := &stubAuto{}
	s, m := newAutoServer(t, auto, autoToken)
	rec := callAs(t, s, testToken, "GET", "/auto/chats", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"chats":[{"chatJid":"5511@s.whatsapp.net"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if calls := m.all(); len(calls) != 1 || calls[0].Tool != "/auto/chats" {
		t.Fatalf("metrics %+v", calls)
	}
	if rec := callAs(t, s, "", "GET", "/auto/chats", ""); rec.Code != 401 {
		t.Fatalf("without a token: %d", rec.Code)
	}
	if rec := callAs(t, s, testToken, "POST", "/auto/chats", ""); rec.Code != 404 {
		t.Fatalf("POST /auto/chats: %d", rec.Code)
	}
	if strings.Join(auto.calls, "|") != "chats" {
		t.Fatalf("calls %v", auto.calls)
	}
}

func TestAutoReplyRoutesWithoutTheMode(t *testing.T) {
	s, _ := newAutoServer(t, nil, autoToken)
	if rec := callAs(t, s, testToken, "GET", "/auto/chats", ""); errorCode(t, rec) != "AUTOREPLY_DISABLED" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := callAs(t, s, autoToken, "POST", "/auto/reply", `{"chatJid":"5511@s.whatsapp.net","text":"oi"}`); errorCode(t, rec) != "AUTOREPLY_DISABLED" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := callAs(t, s, testToken, "GET", "/auto", ""); errorCode(t, rec) != "AUTOREPLY_DISABLED" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestAutoReplyAgentNameIsReserved(t *testing.T) {
	s, m := newAutoServer(t, &stubAuto{}, autoToken)
	for _, name := range []string{"autoreply", "AutoReply"} {
		req := httptest.NewRequest("GET", "/chats", nil)
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("X-WA-Agent", name)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	for _, c := range m.all() {
		if c.Agent != "unknown" {
			t.Fatalf("the API token recorded as %q", c.Agent)
		}
	}
	if len(m.all()) != 2 {
		t.Fatalf("calls %+v", m.all())
	}
}

func TestAutoReplyOwnerApprovalField(t *testing.T) {
	auto := &stubAuto{}
	s, _ := newAutoServer(t, auto, autoToken)
	rec := callAs(t, s, autoToken, "POST", "/auto/reply", `{"chatJid":"5511@s.whatsapp.net","text":"oi","ownerApprovalMessageId":"adm-1"}`)
	if rec.Code != 200 || len(auto.replies) != 1 || auto.replies[0].OwnerApprovalMessageID == nil || *auto.replies[0].OwnerApprovalMessageID != "adm-1" {
		t.Fatalf("%d %s %+v", rec.Code, rec.Body, auto.replies)
	}
	if rec := callAs(t, s, autoToken, "POST", "/auto/reply", `{"chatJid":"5511@s.whatsapp.net","text":"oi","ownerApprovalMessageId":3}`); rec.Code != 400 {
		t.Fatalf("a non string approval id: %d", rec.Code)
	}
	for _, body := range []string{
		`{"chatJid":"5511@s.whatsapp.net","text":"oi","ownerApprovalMessageId":""}`,
		`{"chatJid":"5511@s.whatsapp.net","text":"oi","consultForChat":"  "}`,
	} {
		if rec := callAs(t, s, autoToken, "POST", "/auto/reply", body); rec.Code != 400 {
			t.Fatalf("an empty field must be 400: %s gave %d", body, rec.Code)
		}
	}
	rec = callAs(t, s, autoToken, "POST", "/auto/reply", `{"chatJid":"5511@s.whatsapp.net","text":"oi","consultForChat":"5522@s.whatsapp.net"}`)
	if rec.Code != 200 || len(auto.replies) != 2 || auto.replies[1].ConsultForChat == nil || *auto.replies[1].ConsultForChat != "5522@s.whatsapp.net" {
		t.Fatalf("%d %s %+v", rec.Code, rec.Body, auto.replies)
	}
}

func TestFollowUpRoute(t *testing.T) {
	auto := &stubAuto{}
	s, m := newAutoServer(t, auto, autoToken)

	rec := callAs(t, s, autoToken, "POST", "/auto/follow-up", `{"chatJid":"5511@s.whatsapp.net","text":"oi, conseguiu testar?"}`)
	if rec.Code != 200 || rec.Body.String() != `{"etaMs":4321,"sendId":"send-2"}` {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(auto.followUps) != 1 || auto.followUps[0].ChatJID != "5511@s.whatsapp.net" || len(auto.replies) != 0 {
		t.Fatalf("follow-ups %+v replies %+v", auto.followUps, auto.replies)
	}
	if calls := m.all(); len(calls) != 1 || calls[0].Agent != AutoReplyAgent || calls[0].Tool != "/auto/follow-up" {
		t.Fatalf("metrics %+v", calls)
	}

	rec = callAs(t, s, testToken, "POST", "/auto/follow-up", `{"chatJid":"5511@s.whatsapp.net","text":"oi"}`)
	if rec.Code != 403 || errorCode(t, rec) != "AUTOREPLY_TOKEN_REQUIRED" {
		t.Fatalf("API token on /auto/follow-up: %d %s", rec.Code, rec.Body)
	}
	if rec := callAs(t, s, testToken, "POST", "/auto/follow%2Dup", `{"chatJid":"5511@s.whatsapp.net","text":"oi"}`); rec.Code != 403 && rec.Code != 404 {
		t.Fatalf("API token on an escaped /auto/follow-up: %d %s", rec.Code, rec.Body)
	}
	for _, tok := range []string{"", "wrong"} {
		if rec := callAs(t, s, tok, "POST", "/auto/follow-up", `{}`); rec.Code != 401 {
			t.Fatalf("token %q on /auto/follow-up: %d", tok, rec.Code)
		}
	}

	for _, body := range []string{
		`{"chatJid":"5511@s.whatsapp.net","text":"oi","replyToMessageId":"m1"}`,
		`{"chatJid":"5511@s.whatsapp.net","text":"oi","ownerApprovalMessageId":"adm"}`,
		`{"chatJid":"5511@s.whatsapp.net","text":"oi","mediaPath":"/tmp/x.jpg"}`,
		`{"chatJid":"5511@s.whatsapp.net"}`,
		`{"text":"oi"}`,
		`[]`,
	} {
		rec := callAs(t, s, autoToken, "POST", "/auto/follow-up", body)
		if rec.Code != 400 || errorCode(t, rec) != "VALIDATION" {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	if len(auto.followUps) != 1 {
		t.Fatalf("invalid bodies or the API token reached the mode: %+v", auto.followUps)
	}

	auto.err = apperr.Conflict("AUTOREPLY_FOLLOWUP_QUIET_HOURS", "later").WithDetail(map[string]any{"retryAfterMs": int64(60_000)})
	rec = callAs(t, s, autoToken, "POST", "/auto/follow-up", `{"chatJid":"5511@s.whatsapp.net","text":"oi"}`)
	if rec.Code != 409 || errorCode(t, rec) != "AUTOREPLY_FOLLOWUP_QUIET_HOURS" || !strings.Contains(rec.Body.String(), `"retryAfterMs":60000`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}

	off, _ := newAutoServer(t, nil, autoToken)
	if rec := callAs(t, off, autoToken, "POST", "/auto/follow-up", `{"chatJid":"5511@s.whatsapp.net","text":"oi"}`); errorCode(t, rec) != "AUTOREPLY_DISABLED" {
		t.Fatalf("without the mode: %d %s", rec.Code, rec.Body)
	}
}

func TestAutoStageLabels(t *testing.T) {
	auto := &stubAuto{}
	s, _ := newAutoServer(t, auto, autoToken)
	const path = "/auto/stages/labels"
	if rec := callAs(t, s, autoToken, "POST", path, ""); rec.Code != 403 || errorCode(t, rec) != "AUTOREPLY_TOKEN_NOT_ALLOWED" {
		t.Fatalf("the bot must not create labels: %d %s", rec.Code, rec.Body)
	}
	if len(auto.calls) != 0 {
		t.Fatalf("calls %v", auto.calls)
	}
	if rec := callAs(t, s, testToken, "POST", path, ""); rec.Code != 200 || rec.Body.String() != `{"created":["Novo"]}` {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	auto.err = apperr.Conflict("AUTOREPLY_STAGES_NOT_SET", "none")
	if rec := callAs(t, s, testToken, "POST", path, ""); rec.Code != 409 || errorCode(t, rec) != "AUTOREPLY_STAGES_NOT_SET" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}
