package api

// Golden contract tests. testdata/golden was produced by running the original Node.js
// implementation's Fastify server in-process over a synthetic seeded store (see the report of this port for the
// harness). Each file holds the request, the response, and every dependency call made
// while serving it, with arguments and results. The Go server is run against fakes that
// replay those results; the test checks the arguments it passes and that the response
// matches (status, headers, JSON body), with trace ids and clocks normalized.
//
// Error messages produced by the API layer itself were Portuguese in the original implementation and are
// English here by decision; translate maps one to the other.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/apperr"
	"github.com/kelvynkrug/whats-bridge/internal/config"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/logx"
	"github.com/kelvynkrug/whats-bridge/internal/media"
	"github.com/kelvynkrug/whats-bridge/internal/status"
	"github.com/kelvynkrug/whats-bridge/internal/store"
)

type goldenCase struct {
	Name    string `json:"name"`
	Request struct {
		Method  string            `json:"method"`
		URL     string            `json:"url"`
		Headers map[string]string `json:"headers"`
		Body    *string           `json:"body"`
	} `json:"request"`
	Response struct {
		Status  int               `json:"status"`
		Headers map[string]string `json:"headers"`
		Body    json.RawMessage   `json:"body"`
		Text    *string           `json:"text"`
	} `json:"response"`
	Calls []goldenCall `json:"calls"`
}

type goldenCall struct {
	Dep    string            `json:"dep"`
	Method string            `json:"method"`
	Args   []json.RawMessage `json:"args"`
	Result json.RawMessage   `json:"result"`
	Error  *struct {
		Code    string `json:"code"`
		Status  int    `json:"status"`
		Message string `json:"message"`
		Detail  any    `json:"detail"`
		Plain   string `json:"plain"`
	} `json:"error"`
}

type goldenMeta struct {
	Token   string         `json:"token"`
	Version string         `json:"version"`
	Account config.Account `json:"account"`
}

func readJSONFile(t *testing.T, path string, v any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

// replay hands out the recorded calls in order and checks the arguments.
type replay struct {
	t     *testing.T
	mu    sync.Mutex
	calls []goldenCall
	used  []bool
	// traces are the trace ids seen in the contexts of gate and media calls.
	traces []string
}

func newReplay(t *testing.T, calls []goldenCall) *replay {
	return &replay{t: t, calls: calls, used: make([]bool, len(calls))}
}

func (r *replay) take(dep, method string, args ...any) goldenCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, c := range r.calls {
		if r.used[i] || c.Dep != dep || c.Method != method {
			continue
		}
		r.used[i] = true
		if args == nil {
			args = []any{}
		}
		got := normalizeJSON(r.t, args)
		want := make([]any, 0, len(c.Args))
		for _, a := range c.Args {
			var v any
			_ = json.Unmarshal(a, &v)
			want = append(want, v)
		}
		if !reflect.DeepEqual(got, normalizeArgs(dep, method, want)) {
			r.t.Errorf("%s.%s args:\n got  %s\n want %s", dep, method, mustJSON(got), mustJSON(want))
		}
		return c
	}
	r.t.Errorf("unexpected call %s.%s", dep, method)
	return goldenCall{Result: json.RawMessage("null")}
}

func (r *replay) trace(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.traces = append(r.traces, logx.TraceID(ctx))
}

func (r *replay) unused() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for i, c := range r.calls {
		if !r.used[i] {
			out = append(out, c.Dep+"."+c.Method)
		}
	}
	return out
}

// result decodes the recorded result into out and returns the recorded error.
func (r *replay) result(c goldenCall, out any) error {
	if c.Error != nil {
		if c.Error.Plain != "" {
			return errors.New(c.Error.Plain)
		}
		e := apperr.New(c.Error.Code, c.Error.Status, c.Error.Message)
		if c.Error.Detail != nil {
			e = e.WithDetail(c.Error.Detail)
		}
		return e
	}
	if out != nil && len(c.Result) > 0 {
		raw := c.Result
		if c.Dep == "status" {
			raw = renameNodeKey(raw)
		}
		if err := json.Unmarshal(raw, out); err != nil {
			r.t.Fatalf("decode %s.%s result: %v", c.Dep, c.Method, err)
		}
	}
	return nil
}

func renameNodeKey(raw json.RawMessage) json.RawMessage {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return raw
	}
	if v, ok := m["node"]; ok {
		delete(m, "node")
		m["go"] = v
	}
	b, _ := json.Marshal(m)
	return b
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func normalizeJSON(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

// normalizeArgs folds differences that are not observable: JavaScript passed urgent and
// acknowledge as optional keys, the Go gate receives false and nil.
func normalizeArgs(dep, method string, args []any) []any {
	if dep == "gate" && method == "confirm" && len(args) == 3 {
		if opts, ok := args[2].(map[string]any); ok {
			if opts["urgent"] == false {
				delete(opts, "urgent")
			}
			if a, ok := opts["acknowledge"].([]any); ok && len(a) == 0 {
				delete(opts, "acknowledge")
			}
		}
	}
	return args
}

const traceMark = "<trace>"

func callCtx(agent string) map[string]any {
	return map[string]any{"agent": agent, "traceId": traceMark}
}

// ------------------------------------------------------------------ fakes

type goldenStore struct{ r *replay }

func (f goldenStore) ListChats(limit int, onlyUnread bool) ([]domain.ChatSummary, error) {
	c := f.r.take("store", "listChats", map[string]any{"limit": limit, "onlyUnread": onlyUnread})
	var out []domain.ChatSummary
	return out, f.r.result(c, &out)
}

func (f goldenStore) ResolveContact(q string) ([]domain.ContactMatch, error) {
	c := f.r.take("store", "resolveContact", q)
	var out []domain.ContactMatch
	return out, f.r.result(c, &out)
}

func (f goldenStore) SetAlias(alias, jid string) error {
	return f.r.result(f.r.take("store", "setAlias", alias, jid), nil)
}

func (f goldenStore) ListGroupMembers(jid string) ([]domain.GroupMember, error) {
	c := f.r.take("store", "listGroupMembers", jid)
	var out []domain.GroupMember
	return out, f.r.result(c, &out)
}

func (f goldenStore) ListMessages(chat string, limit int, since *int64) ([]domain.StoredMessage, error) {
	opts := map[string]any{"chatJid": chat, "limit": limit}
	if since != nil {
		opts["since"] = *since
	}
	c := f.r.take("store", "listMessages", opts)
	var out []domain.StoredMessage
	return out, f.r.result(c, &out)
}

func (f goldenStore) SearchMessages(o store.SearchMessagesOptions) ([]domain.SearchHit, error) {
	opts := map[string]any{"query": o.Query, "limit": o.Limit}
	if o.ChatJID != nil {
		opts["chatJid"] = *o.ChatJID
	}
	if o.Since != nil {
		opts["since"] = *o.Since
	}
	c := f.r.take("store", "searchMessages", opts)
	var out []domain.SearchHit
	return out, f.r.result(c, &out)
}

func (f goldenStore) GetMessage(id string) (*domain.StoredMessage, error) {
	c := f.r.take("store", "getMessage", id)
	var out *domain.StoredMessage
	return out, f.r.result(c, &out)
}

func (f goldenStore) Labels() (domain.Labels, error) {
	f.r.t.Error("the golden calls never list labels")
	return domain.Labels{}, nil
}

type goldenWA struct {
	r      *replay
	paired chan struct{}
}

func (f goldenWA) SessionState() domain.SessionState {
	var out domain.SessionState
	_ = f.r.result(f.r.take("wa", "getSessionState"), &out)
	return out
}

func (f goldenWA) ForcePair(context.Context) error {
	defer close(f.paired)
	return f.r.result(f.r.take("wa", "forcePair"), nil)
}

func (f goldenWA) PairCode(context.Context, string) (string, error) {
	f.r.t.Error("the golden calls never ask for a pairing code")
	return "", nil
}

func (f goldenWA) GetGroupParticipants(_ context.Context, jid string, refresh bool, maxAge time.Duration) ([]domain.GroupParticipant, error) {
	if maxAge != 0 {
		f.r.t.Errorf("maxAge = %s, want the default", maxAge)
	}
	c := f.r.take("wa", "getGroupParticipants", jid, map[string]any{"refresh": refresh})
	return nil, f.r.result(c, nil)
}

func (f goldenWA) MarkRead(_ context.Context, jid string) error {
	return f.r.result(f.r.take("wa", "markRead", jid), nil)
}

func (f goldenWA) FetchHistory(context.Context, string, int) (domain.HistoryFetch, error) {
	f.r.t.Error("the golden calls never ask for history")
	return domain.HistoryFetch{}, nil
}

func (f goldenWA) ContactProfile(context.Context, string) (domain.ContactProfile, error) {
	f.r.t.Error("the golden calls never read a contact profile")
	return domain.ContactProfile{}, nil
}

func (f goldenWA) OrganizeChat(context.Context, string, domain.ChatAction, *time.Time) (string, error) {
	f.r.t.Error("the golden calls never organize a chat")
	return "", nil
}

func (f goldenWA) LabelChat(context.Context, string, []string, []string) (domain.LabelChange, error) {
	f.r.t.Error("the golden calls never label a chat")
	return domain.LabelChange{}, nil
}

func (f goldenWA) React(_ context.Context, chat, id, emoji string) error {
	return f.r.result(f.r.take("wa", "react", chat, id, emoji), nil)
}

type goldenMedia struct{ r *replay }

func (f goldenMedia) Materialize(ctx context.Context, id string, o media.MaterializeOptions) (domain.MediaArtifact, error) {
	f.r.trace(ctx)
	opts := map[string]any{}
	if o.Transcribe != nil {
		opts["transcribe"] = *o.Transcribe
	}
	if o.Frames != nil {
		opts["frames"] = *o.Frames
	}
	c := f.r.take("media", "materialize", id, opts)
	var out domain.MediaArtifact
	return out, f.r.result(c, &out)
}

type goldenGate struct{ r *replay }

func (f goldenGate) CheckNotBlocked(context.Context, string, string, string) error { return nil }

// ForgetChat has no golden case: the route did not exist in the original server.
func (f goldenGate) ForgetChat(context.Context, string, string) (domain.ForgottenChat, error) {
	return domain.ForgottenChat{}, errors.New("unexpected ForgetChat in a golden case")
}

func (f goldenGate) Draft(ctx context.Context, in domain.DraftInput, agent string) (domain.SendDraft, error) {
	f.r.trace(ctx)
	c := f.r.take("gate", "draft", in, callCtx(agent))
	var out domain.SendDraft
	return out, f.r.result(c, &out)
}

func (f goldenGate) Confirm(ctx context.Context, token string, urgent bool, ack []string, agent string) (string, int64, error) {
	f.r.trace(ctx)
	opts := map[string]any{"traceId": traceMark}
	if urgent {
		opts["urgent"] = true
	}
	if len(ack) > 0 {
		opts["acknowledge"] = ack
	}
	c := f.r.take("gate", "confirm", token, agent, opts)
	var out struct {
		SendID string `json:"sendId"`
		EtaMs  int64  `json:"etaMs"`
	}
	err := f.r.result(c, &out)
	return out.SendID, out.EtaMs, err
}

func (f goldenGate) DraftEdit(ctx context.Context, id, text, agent string) (domain.SendDraft, error) {
	f.r.trace(ctx)
	c := f.r.take("gate", "draftEdit", map[string]any{"messageId": id, "text": text}, callCtx(agent))
	var out domain.SendDraft
	return out, f.r.result(c, &out)
}

func (f goldenGate) DraftDelete(ctx context.Context, id, agent string) (domain.SendDraft, error) {
	f.r.trace(ctx)
	c := f.r.take("gate", "draftDelete", map[string]any{"messageId": id}, callCtx(agent))
	var out domain.SendDraft
	return out, f.r.result(c, &out)
}

func (f goldenGate) ConfirmChange(ctx context.Context, token string, action domain.DraftAction, agent string) (domain.MessageChangeDone, error) {
	f.r.trace(ctx)
	c := f.r.take("gate", "confirmChange", token, action, agent, map[string]any{"traceId": traceMark})
	var out domain.MessageChangeDone
	return out, f.r.result(c, &out)
}

func (f goldenGate) Discard(ctx context.Context, token, agent string) (bool, error) {
	f.r.trace(ctx)
	c := f.r.take("gate", "discardDraft", token, callCtx(agent))
	var out struct{ Discarded bool }
	err := f.r.result(c, &out)
	return out.Discarded, err
}

func (f goldenGate) DiscardByID(ctx context.Context, id, agent string) (bool, error) {
	f.r.trace(ctx)
	c := f.r.take("gate", "discardDraftById", id, callCtx(agent))
	var out struct{ Discarded bool }
	err := f.r.result(c, &out)
	return out.Discarded, err
}

// ConfirmByID has no golden case: the route did not exist in the original server.
func (f goldenGate) ConfirmByID(context.Context, string, bool, []string, string) (string, int64, error) {
	return "", 0, errors.New("unexpected ConfirmByID in a golden case")
}

func (f goldenGate) DraftProfile(context.Context, domain.ProfileChangeInput, string) (domain.ProfileDraft, error) {
	f.r.t.Error("the golden calls never draft a profile change")
	return domain.ProfileDraft{}, nil
}

func (f goldenGate) ConfirmProfile(context.Context, string, string) (domain.ProfileChangeDone, error) {
	f.r.t.Error("the golden calls never confirm a profile change")
	return domain.ProfileChangeDone{}, nil
}

func (f goldenGate) Cancel(ctx context.Context, sendID string) (bool, string, error) {
	f.r.trace(ctx)
	c := f.r.take("gate", "cancel", sendID, callCtx(AgentFrom(ctx)))
	var out struct {
		Cancelled bool
		Stage     string
	}
	err := f.r.result(c, &out)
	return out.Cancelled, out.Stage, err
}

func (f goldenGate) Snapshot(context.Context) (domain.GateSnapshot, error) {
	var out domain.GateSnapshot
	return out, f.r.result(f.r.take("gate", "snapshot"), &out)
}

type goldenMetrics struct{ r *replay }

func (goldenMetrics) RecordCall(domain.CallRecord) {}

func (f goldenMetrics) Summary(window int64) (domain.MetricsSummary, error) {
	var out domain.MetricsSummary
	return out, f.r.result(f.r.take("metrics", "summary", window), &out)
}

func (f goldenMetrics) RecentCalls(limit int) ([]domain.CallRecord, error) {
	var out []domain.CallRecord
	return out, f.r.result(f.r.take("metrics", "recentCalls", limit), &out)
}

func (f goldenMetrics) RecentErrorCalls(window int64, limit int) ([]domain.CallRecord, error) {
	var out []domain.CallRecord
	return out, f.r.result(f.r.take("metrics", "recentErrorCalls", window, limit), &out)
}

type goldenAudit struct{ r *replay }

func (f goldenAudit) Record(e domain.AuditEvent) error {
	if e.TraceID == "" || e.TS == 0 {
		f.r.t.Errorf("audit event without trace id or ts: %+v", e)
	}
	e.TraceID = traceMark
	b, _ := json.Marshal(e)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	m["ts"] = "<now>"
	return f.r.result(f.r.take("audit", "record", m), nil)
}

func (f goldenAudit) Recent(limit int) ([]domain.AuditEvent, error) {
	var out []domain.AuditEvent
	return out, f.r.result(f.r.take("audit", "recent", limit), &out)
}

type goldenStatus struct{ r *replay }

func (f goldenStatus) Snapshot(context.Context) (status.Snapshot, error) {
	var out status.Snapshot
	return out, f.r.result(f.r.take("status", "snapshot"), &out)
}

type goldenInstances struct{ r *replay }

func (f goldenInstances) List(context.Context) []status.InstanceView {
	var out []status.InstanceView
	_ = f.r.result(f.r.take("instances", "list"), &out)
	return out
}

// ------------------------------------------------------------------ translation

var translations = []struct {
	re   *regexp.Regexp
	repl string
}{
	{regexp.MustCompile(`^token ausente ou inválido$`), "missing or invalid token"},
	{regexp.MustCompile(`^erro interno$`), "internal error"},
	{regexp.MustCompile(`^body precisa ser um objeto JSON$`), "body must be a JSON object"},
	{regexp.MustCompile(`^"(\w+)" é obrigatório e precisa ser uma string não vazia$`), `"$1" is required and must be a non-empty string`},
	{regexp.MustCompile(`^"(\w+)" é obrigatório$`), `"$1" is required`},
	{regexp.MustCompile(`^"(\w+)" precisa ser uma string$`), `"$1" must be a string`},
	{regexp.MustCompile(`^"(\w+)" precisa ser booleano$`), `"$1" must be a boolean`},
	{regexp.MustCompile(`^"(\w+)" precisa ser uma lista de strings$`), `"$1" must be a list of strings`},
	{regexp.MustCompile(`^"(\w+)" precisa ser numérico$`), `"$1" must be numeric`},
	{regexp.MustCompile(`^mensagem "(.*)" não encontrada$`), `message "$1" not found`},
	{regexp.MustCompile(`^limite de streams de eventos abertos atingido$`), "too many open event streams"},
}

func translate(msg string) string {
	for _, tr := range translations {
		if tr.re.MatchString(msg) {
			return tr.re.ReplaceAllString(msg, tr.repl)
		}
	}
	return msg
}

// translateBody rewrites error.message of an expected error envelope, unless the error
// came from a dependency (the fake returns that message as recorded).
func translateBody(body any, fromDep bool) any {
	m, ok := body.(map[string]any)
	if !ok || fromDep {
		return body
	}
	if e, ok := m["error"].(map[string]any); ok {
		if msg, ok := e["message"].(string); ok {
			e["message"] = translate(msg)
		}
	}
	return body
}

// ------------------------------------------------------------------ the test

// filesUnchanged are dashboard files copied byte for byte; the others carry the
// product name change and differ in size.
var filesUnchanged = map[string]bool{"/dashboard/app-icon.svg": true, "/dashboard/icon-512.png": true}

var traceRE = regexp.MustCompile(`^[0-9a-f]{16}$`)

func TestGoldenContract(t *testing.T) {
	dir := filepath.Join("testdata", "golden")
	var meta goldenMeta
	readJSONFile(t, filepath.Join(dir, "_meta.json"), &meta)
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, file := range files {
		if strings.HasPrefix(filepath.Base(file), "_") {
			continue
		}
		count++
		var gc goldenCase
		readJSONFile(t, file, &gc)
		t.Run(gc.Name, func(t *testing.T) { runGolden(t, meta, gc) })
	}
	if count < 80 {
		t.Fatalf("only %d golden cases found", count)
	}
}

// knownGaps are golden cases that cannot match until a shared type changes.
var knownGaps = map[string]string{}

func runGolden(t *testing.T, meta goldenMeta, gc goldenCase) {
	if reason, ok := knownGaps[gc.Name]; ok {
		t.Skip("known contract gap: " + reason)
	}
	rp := newReplay(t, gc.Calls)
	wa := goldenWA{r: rp, paired: make(chan struct{})}
	srv, err := New(Deps{
		Version: meta.Version, Token: meta.Token, Account: meta.Account,
		Store: goldenStore{rp}, WhatsApp: wa, Media: goldenMedia{rp}, Gate: goldenGate{rp},
		Metrics: goldenMetrics{rp}, Audit: goldenAudit{rp}, Status: goldenStatus{rp}, Instances: goldenInstances{rp},
	})
	if err != nil {
		t.Fatal(err)
	}
	var reqBody *strings.Reader
	if gc.Request.Body != nil {
		reqBody = strings.NewReader(*gc.Request.Body)
	} else {
		reqBody = strings.NewReader("")
	}
	req := httptest.NewRequest(gc.Request.Method, gc.Request.URL, reqBody)
	for k, v := range gc.Request.Headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	res := rec.Result()

	if res.StatusCode != gc.Response.Status {
		t.Fatalf("status %d, want %d; body %s", res.StatusCode, gc.Response.Status, rec.Body.String())
	}
	trace := res.Header.Get(traceHeader)
	if !traceRE.MatchString(trace) {
		t.Errorf("trace header %q", trace)
	}
	for _, seen := range rp.traces {
		if seen != trace {
			t.Errorf("dependency saw trace %q, response header %q", seen, trace)
		}
	}
	for k, want := range gc.Response.Headers {
		got := res.Header.Get(k)
		switch k {
		case "x-trace-id":
			continue
		case "etag":
			if !strings.HasPrefix(got, `W/"`) {
				t.Errorf("etag %q, want a weak etag", got)
			}
			continue
		}
		if got != want {
			t.Errorf("header %s = %q, want %q", k, got, want)
		}
	}

	if gc.Response.Text != nil {
		if filesUnchanged[gc.Request.URL] {
			if want := "<" + itoa(rec.Body.Len()) + " bytes>"; want != *gc.Response.Text {
				t.Errorf("body %s, want %s", want, *gc.Response.Text)
			}
		} else if strings.HasPrefix(*gc.Response.Text, "<0 bytes>") && rec.Body.Len() != 0 {
			t.Errorf("body should be empty, got %q", rec.Body.String())
		}
	} else {
		var got, want any
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("response is not JSON: %v: %s", err, rec.Body.String())
		}
		_ = json.Unmarshal(renameIfStatus(gc), &want)
		fromDep := false
		for _, c := range gc.Calls {
			if c.Error != nil && c.Error.Plain == "" {
				fromDep = true
			}
		}
		want = translateBody(want, fromDep)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("body:\n got  %s\n want %s", mustJSON(got), mustJSON(want))
		}
	}

	if gc.Request.URL == "/session/pair" {
		select {
		case <-wa.paired:
		case <-time.After(2 * time.Second):
			t.Fatal("forcePair was not called")
		}
	}
	if left := rp.unused(); len(left) > 0 {
		t.Errorf("recorded calls not made: %v", left)
	}
}

func renameIfStatus(gc goldenCase) json.RawMessage {
	if gc.Request.URL == "/status" {
		return renameNodeKey(gc.Response.Body)
	}
	return gc.Response.Body
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// TestGoldenRecordedCalls checks the metrics records against what the original implementation recorded:
// tool name from X-WA-Tool, route pattern otherwise, sanitized agent, status class and
// the error message, and nothing for /health.
func TestGoldenRecordedCalls(t *testing.T) {
	var want []map[string]any
	readJSONFile(t, filepath.Join("testdata", "golden", "_record_calls.json"), &want)
	var meta goldenMeta
	readJSONFile(t, filepath.Join("testdata", "golden", "_meta.json"), &meta)

	m := &recordingMetrics{}
	wa := &stubWA{}
	srv, err := New(Deps{
		Version: meta.Version, Token: meta.Token, Account: meta.Account,
		Store: &stubStore{}, WhatsApp: wa, Metrics: m,
	})
	if err != nil {
		t.Fatal(err)
	}
	do := func(path string, headers map[string]string) {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		srv.Handler().ServeHTTP(httptest.NewRecorder(), req)
	}
	bearer := "Bearer " + meta.Token
	do("/session", map[string]string{"Authorization": bearer, "X-WA-Agent": "claude-code", "X-WA-Tool": "wa_session_status"})
	do("/messages", map[string]string{"Authorization": bearer, "X-WA-Agent": "bad agent!"})
	do("/groups/120363000000000001@g.us/participants", map[string]string{"Authorization": bearer, "X-WA-Agent": strings.Repeat("a", 60)})
	do("/chats", nil)
	do("/health", nil)

	got := []map[string]any{}
	for _, c := range m.all() {
		var v map[string]any
		_ = json.Unmarshal([]byte(mustJSON(c)), &v)
		if !traceRE.MatchString(v["traceId"].(string)) {
			t.Errorf("trace id %v", v["traceId"])
		}
		v["traceId"], v["ts"], v["durationMs"] = traceMark, "<now>", "<ms>"
		if msg, ok := v["error"].(string); ok {
			v["error"] = msg
		}
		got = append(got, v)
	}
	for _, w := range want {
		if msg, ok := w["error"].(string); ok {
			w["error"] = translate(msg)
		}
	}
	if !reflect.DeepEqual(normalizeJSON(t, got), normalizeJSON(t, want)) {
		t.Fatalf("records:\n got  %s\n want %s", mustJSON(got), mustJSON(want))
	}
}
