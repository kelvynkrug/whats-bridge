package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/apperr"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/events"
	"github.com/kelvynkrug/whats-bridge/internal/media"
	"github.com/kelvynkrug/whats-bridge/internal/status"
	"github.com/kelvynkrug/whats-bridge/internal/store"
)

const testToken = "secret-token"

// ------------------------------------------------------------------ stubs

type recordingMetrics struct {
	mu    sync.Mutex
	calls []domain.CallRecord
	// errorsQuery holds the window and limit of the last RecentErrorCalls.
	errorsQuery []int64
}

func (m *recordingMetrics) RecordCall(c domain.CallRecord) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, c)
}

func (m *recordingMetrics) all() []domain.CallRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]domain.CallRecord(nil), m.calls...)
}

func (m *recordingMetrics) Summary(int64) (domain.MetricsSummary, error) {
	return domain.MetricsSummary{}, nil
}

func (m *recordingMetrics) RecentCalls(int) ([]domain.CallRecord, error) { return nil, nil }

func (m *recordingMetrics) RecentErrorCalls(windowMs int64, limit int) ([]domain.CallRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.errorsQuery = []int64{windowMs, int64(limit)}
	return []domain.CallRecord{{TS: 1, Tool: "wa_media", Status: domain.CallError, Error: domain.Ptr("MEDIA_EXPIRED")}}, nil
}

type stubWA struct {
	calls []string
	until *time.Time
	// added and removed are what LabelChat answers.
	added, removed []string
}

func (*stubWA) SessionState() domain.SessionState {
	return domain.SessionState{State: domain.SessionOpen, Since: 42}
}
func (*stubWA) ForcePair(context.Context) error { return nil }
func (*stubWA) PairCode(context.Context, string) (string, error) {
	return "ABCD-EFGH", nil
}
func (*stubWA) GetGroupParticipants(context.Context, string, bool, time.Duration) ([]domain.GroupParticipant, error) {
	return nil, nil
}
func (*stubWA) MarkRead(context.Context, string) error { return nil }
func (*stubWA) FetchHistory(_ context.Context, jid string, count int) (domain.HistoryFetch, error) {
	return domain.HistoryFetch{ChatJID: jid, Complete: true, Imported: count}, nil
}
func (w *stubWA) ContactProfile(_ context.Context, jid string) (domain.ContactProfile, error) {
	return domain.ContactProfile{JID: jid, PhotoStatus: domain.PhotoNone,
		Business: &domain.BusinessProfile{Name: domain.Ptr("Padaria"), Categories: []string{}, Hours: []domain.BusinessHours{}}}, nil
}
func (w *stubWA) OrganizeChat(_ context.Context, jid string, action domain.ChatAction, until *time.Time) (string, error) {
	w.calls = append(w.calls, fmt.Sprintf("organize %s %s %v", jid, action, until != nil))
	w.until = until
	return "canon:" + jid, nil
}
func (w *stubWA) LabelChat(_ context.Context, jid string, add, remove []string) (domain.LabelChange, error) {
	w.calls = append(w.calls, fmt.Sprintf("label %s +%s -%s", jid, strings.Join(add, ","), strings.Join(remove, ",")))
	return domain.LabelChange{ChatJID: "canon:" + jid, Added: w.added, Removed: w.removed}, nil
}
func (*stubWA) React(context.Context, string, string, string) error { return nil }

// stubStore returns nil slices everywhere, to prove they encode as [].
type stubStore struct {
	msg    *domain.StoredMessage
	err    error
	labels domain.Labels
}

func (s *stubStore) Labels() (domain.Labels, error) { return s.labels, s.err }

func (s *stubStore) ListChats(int, bool) ([]domain.ChatSummary, error) { return nil, s.err }
func (s *stubStore) ResolveContact(string) ([]domain.ContactMatch, error) {
	return nil, s.err
}
func (s *stubStore) SetAlias(string, string) error { return s.err }
func (s *stubStore) ListGroupMembers(string) ([]domain.GroupMember, error) {
	return nil, s.err
}
func (s *stubStore) ListMessages(string, int, *int64) ([]domain.StoredMessage, error) {
	return nil, s.err
}
func (s *stubStore) SearchMessages(store.SearchMessagesOptions) ([]domain.SearchHit, error) {
	return nil, s.err
}
func (s *stubStore) GetMessage(string) (*domain.StoredMessage, error) { return s.msg, s.err }

type stubGate struct {
	profileIn     *domain.ProfileChangeInput
	draftErr      error
	confirmErr    error
	blocked       map[string]bool
	confirmedByID []string
	forgetErr     error
	forgotten     []string
}

func (g *stubGate) ForgetChat(_ context.Context, chatJID, agent string) (domain.ForgottenChat, error) {
	g.forgotten = append(g.forgotten, chatJID+" "+agent)
	return domain.ForgottenChat{ChatJIDs: []string{chatJID}, Messages: 2, MediaFiles: 1}, g.forgetErr
}

func (g *stubGate) CheckNotBlocked(_ context.Context, jid, _, _ string) error {
	if g.blocked[jid] {
		return apperr.Forbidden("BLOCKED", "blocked")
	}
	return nil
}

func (g *stubGate) Draft(context.Context, domain.DraftInput, string) (domain.SendDraft, error) {
	return domain.SendDraft{}, g.draftErr
}
func (g *stubGate) Confirm(context.Context, string, bool, []string, string) (string, int64, error) {
	return "s", 1, nil
}
func (g *stubGate) DraftEdit(context.Context, string, string, string) (domain.SendDraft, error) {
	return domain.SendDraft{}, nil
}
func (g *stubGate) DraftDelete(context.Context, string, string) (domain.SendDraft, error) {
	return domain.SendDraft{}, nil
}
func (g *stubGate) ConfirmChange(context.Context, string, domain.DraftAction, string) (domain.MessageChangeDone, error) {
	return domain.MessageChangeDone{}, nil
}
func (g *stubGate) Discard(context.Context, string, string) (bool, error)     { return true, nil }
func (g *stubGate) DiscardByID(context.Context, string, string) (bool, error) { return true, nil }
func (g *stubGate) ConfirmByID(_ context.Context, id string, urgent bool, ack []string, agent string) (string, int64, error) {
	g.confirmedByID = append(g.confirmedByID, fmt.Sprintf("%s urgent=%v ack=%v agent=%s", id, urgent, ack, agent))
	return "s", 1, g.confirmErr
}
func (g *stubGate) Cancel(context.Context, string) (bool, string, error) { return true, "queued", nil }
func (g *stubGate) DraftProfile(_ context.Context, in domain.ProfileChangeInput, _ string) (domain.ProfileDraft, error) {
	g.profileIn = &in
	return domain.ProfileDraft{ConfirmToken: "ptok", ExpiresAt: 1, Change: in, Warnings: []string{}}, nil
}
func (g *stubGate) ConfirmProfile(_ context.Context, token, _ string) (domain.ProfileChangeDone, error) {
	if token != "ptok" {
		return domain.ProfileChangeDone{}, apperr.NotFound("DRAFT_NOT_FOUND", "no")
	}
	return domain.ProfileChangeDone{Changed: []string{"about"}}, nil
}
func (g *stubGate) Snapshot(context.Context) (domain.GateSnapshot, error) {
	return domain.GateSnapshot{Drafts: []domain.PendingDraftView{{ID: "x"}}}, nil
}

type stubMedia struct{}

func (stubMedia) Materialize(_ context.Context, id string, _ media.MaterializeOptions) (domain.MediaArtifact, error) {
	if id == "panic" {
		panic("boom")
	}
	return domain.MediaArtifact{MessageID: id}, nil
}

type stubAudit struct{}

func (stubAudit) Record(domain.AuditEvent) error          { return nil }
func (stubAudit) Recent(int) ([]domain.AuditEvent, error) { return nil, nil }

type stubStatus struct{}

func (stubStatus) Snapshot(context.Context) (status.Snapshot, error) { return status.Snapshot{}, nil }

type stubInstances struct{}

func (stubInstances) List(context.Context) []status.InstanceView { return nil }

func newTestServer(t *testing.T, mod func(*Deps)) *Server {
	t.Helper()
	d := Deps{
		Version: "1.0.0", Token: testToken,
		Store: &stubStore{}, WhatsApp: &stubWA{}, Media: stubMedia{}, Gate: &stubGate{},
		Metrics: &recordingMetrics{}, Audit: stubAudit{}, Status: stubStatus{}, Instances: stubInstances{},
	}
	if mod != nil {
		mod(&d)
	}
	s, err := New(d)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func call(t *testing.T, s *Server, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

// ------------------------------------------------------------------ ports of painel-api.test.ts

func TestShouldRecordCall(t *testing.T) {
	cases := []struct {
		route, agent string
		want         bool
	}{
		{"/metrics/summary", "dashboard", false},
		{"/gate", "dashboard", false},
		{"/chats", "dashboard", false},
		{"/send/draft", "dashboard", true},
		{"/send/confirm", "dashboard", true},
		{"/gate/drafts/:id/confirm", "dashboard", true},
		{"/gate/drafts/:id/discard", "dashboard", true},
		{"/dashboard/*", "unknown", false},
		{"/dashboard", "unknown", false},
		{"/health", "unknown", false},
		{"/events", "cli", false},
		{"/messages", "claude-code", true},
		{"/session", "cli", true},
	}
	for _, c := range cases {
		if got := ShouldRecordCall(c.route, c.agent); got != c.want {
			t.Errorf("ShouldRecordCall(%q, %q) = %v", c.route, c.agent, got)
		}
	}
}

func TestSanitizeTool(t *testing.T) {
	for in, want := range map[string]string{
		"wa_read_messages": "wa_read_messages",
		"wa_search":        "wa_search",
		"/messages":        "",
		"wa_X; drop":       "",
		"":                 "",
		"wa_search, wa_x":  "",
	} {
		if got := SanitizeTool(in); got != want {
			t.Errorf("SanitizeTool(%q) = %q", in, got)
		}
	}
}

func TestSanitizeAgent(t *testing.T) {
	for in, want := range map[string]string{
		"":                            "unknown",
		"claude-code":                 "claude-code",
		"bad agent!":                  "unknown",
		strings.Repeat("a", 60):       strings.Repeat("a", 48),
		strings.Repeat("a", 48) + "é": strings.Repeat("a", 48),
		"ação":                        "unknown",
	} {
		if got := sanitizeAgent(in); got != want {
			t.Errorf("sanitizeAgent(%q) = %q", in, got)
		}
	}
}

// ------------------------------------------------------------------ validation

func TestJSNumber(t *testing.T) {
	cases := map[string]float64{
		"": 0, "  ": 0, "12": 12, " 12 ": 12, "2.9": 2.9, "-3.5": -3.5, "0x1f": 31, "0b11": 3, "0o17": 15,
		"1e3": 1000, ".5": 0.5, "5.": 5, "+7": 7, "1e400": math.Inf(1), "Infinity": math.Inf(1),
	}
	for in, want := range cases {
		got, ok := jsNumber(in)
		if !ok || got != want {
			t.Errorf("jsNumber(%q) = %v, %v; want %v", in, got, ok, want)
		}
	}
	for _, in := range []string{"abc", "0x", "-0x10", "1_000", "inf", "NaN", "1e", "0xg", "1 2"} {
		if _, ok := jsNumber(in); ok {
			t.Errorf("jsNumber(%q) should be NaN", in)
		}
	}
}

func TestQueryIntRejectsInfinity(t *testing.T) {
	s := newTestServer(t, nil)
	for _, q := range []string{"Infinity", "1e400", "x"} {
		rec := call(t, s, "GET", "/chats?limit="+q, "")
		if rec.Code != 400 || !strings.Contains(rec.Body.String(), `"limit\" must be numeric`) {
			t.Errorf("limit=%s: %d %s", q, rec.Code, rec.Body.String())
		}
	}
}

func TestHasFtsTerms(t *testing.T) {
	for in, want := range map[string]bool{"acao": true, `"" *`: false, "  ": false, "a*": true, `"x"`: true, "**": false, "　": false} {
		if got := hasFtsTerms(in); got != want {
			t.Errorf("hasFtsTerms(%q) = %v", in, got)
		}
	}
}

func TestBodyRules(t *testing.T) {
	s := newTestServer(t, nil)
	big := `{"alias":"` + strings.Repeat("x", bodyLimit) + `","jid":"j"}`
	rec := call(t, s, "POST", "/contacts/alias", big)
	if rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), `"code":"VALIDATION"`) {
		t.Errorf("large body: %d %s", rec.Code, rec.Body.String())
	}
	rec = call(t, s, "POST", "/contacts/alias", `{"__proto__":{"x":1},"alias":"a","jid":"b"}`)
	if rec.Code != 400 {
		t.Errorf("proto: %d %s", rec.Code, rec.Body.String())
	}
	rec = call(t, s, "POST", "/contacts/alias", `{"alias":"a","jid":"b"} x`)
	if rec.Code != 400 {
		t.Errorf("trailing data: %d", rec.Code)
	}
	rec = call(t, s, "POST", "/media/m1", `null`)
	if rec.Code != 200 {
		t.Errorf("media with null body should default: %d %s", rec.Code, rec.Body.String())
	}
}

// ------------------------------------------------------------------ errors

func TestUnknownErrorDoesNotLeak(t *testing.T) {
	s := newTestServer(t, func(d *Deps) { d.Store = &stubStore{err: errors.New("disk at /secret/path exploded")} })
	rec := call(t, s, "GET", "/chats", "")
	if rec.Code != 500 || rec.Body.String() != `{"error":{"code":"INTERNAL","message":"internal error"}}` {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}

func TestPanicBecomesInternal(t *testing.T) {
	s := newTestServer(t, nil)
	rec := call(t, s, "POST", "/media/panic", "")
	if rec.Code != 500 || !strings.Contains(rec.Body.String(), `"INTERNAL"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}

func TestDraftAlreadyPendingCarriesDraftID(t *testing.T) {
	pending := apperr.Conflict("DRAFT_ALREADY_PENDING", "there is already a pending draft for this chat").
		WithDetail(map[string]any{"draftId": "0123456789abcdef"})
	s := newTestServer(t, func(d *Deps) { d.Gate = &stubGate{draftErr: pending} })
	rec := call(t, s, "POST", "/send/draft", `{"to":"5551999998888@s.whatsapp.net","text":"oi"}`)
	want := `{"error":{"code":"DRAFT_ALREADY_PENDING","message":"there is already a pending draft for this chat","detail":{"draftId":"0123456789abcdef"}}}`
	if rec.Code != 409 || rec.Body.String() != want {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}

func TestAuth(t *testing.T) {
	s := newTestServer(t, nil)
	for _, h := range []string{"", "Bearer", "Bearer wrong", "bearer " + testToken, testToken, "Bearer " + testToken + " "} {
		req := httptest.NewRequest("GET", "/session", nil)
		if h != "" {
			req.Header.Set("Authorization", h)
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != 401 {
			t.Errorf("auth %q: %d", h, rec.Code)
		}
	}
	// Percent-encoded public paths are not public.
	req := httptest.NewRequest("GET", "/dashboar%64/", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Errorf("encoded dashboard path: %d", rec.Code)
	}
}

// ------------------------------------------------------------------ JSON shape

// TestEmptyListsEncodeAsArrays drives every route with dependencies that return nil
// slices and checks no JSON list comes out as null.
func TestEmptyListsEncodeAsArrays(t *testing.T) {
	s := newTestServer(t, nil)
	routes := []struct{ method, path, body string }{
		{"GET", "/chats", ""},
		{"GET", "/contacts/resolve?q=x", ""},
		{"GET", "/groups/g@g.us/participants", ""},
		{"GET", "/messages?chat=c", ""},
		{"GET", "/search?q=x", ""},
		{"GET", "/gate", ""},
		{"GET", "/instances", ""},
		{"GET", "/metrics/summary", ""},
		{"GET", "/metrics/calls", ""},
		{"GET", "/metrics/audit", ""},
		{"POST", "/media/m", ""},
		{"POST", "/send/draft", `{"to":"x"}`},
		{"POST", "/send/edit/draft", `{"messageId":"x","text":"y"}`},
		{"POST", "/send/delete/draft", `{"messageId":"x"}`},
	}
	for _, r := range routes {
		rec := call(t, s, r.method, r.path, r.body)
		if rec.Code != 200 {
			t.Fatalf("%s %s: %d %s", r.method, r.path, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), ":null") {
			var v any
			_ = json.Unmarshal(rec.Body.Bytes(), &v)
			checkNoNullLists(t, r.path, v)
		}
	}
}

// listKeys are every JSON field of the contract that is a list.
var listKeys = map[string]bool{
	"chats": true, "matches": true, "participants": true, "messages": true, "hits": true,
	"drafts": true, "sends": true, "bubbles": true, "warnings": true, "mentionsPreview": true,
	"framePaths": true, "instances": true, "byAgent": true, "byTool": true, "timeline": true,
	"calls": true, "events": true,
}

func checkNoNullLists(t *testing.T, where string, v any) {
	t.Helper()
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			if listKeys[k] && child == nil {
				t.Errorf("%s: %q is null", where, k)
			}
			checkNoNullLists(t, where, child)
		}
	case []any:
		for _, child := range x {
			checkNoNullLists(t, where, child)
		}
	}
}

// TestEverySliceFieldFilled walks every contract type by reflection: each slice field,
// left nil, must encode as [].
func TestEverySliceFieldFilled(t *testing.T) {
	types := []any{
		domain.SendDraft{}, domain.GateSnapshot{Drafts: []domain.PendingDraftView{{}}}, domain.MediaArtifact{},
		domain.MetricsSummary{}, domain.SearchHit{}, status.Snapshot{}, domain.DelayPlan{},
		map[string]any{"chats": []chatView(nil), "messages": []messageView(nil)},
	}
	for _, v := range types {
		b, err := encodeJSON(v)
		if err != nil {
			t.Fatal(err)
		}
		var decoded any
		_ = json.Unmarshal(b, &decoded)
		assertSlicesNotNull(t, reflect.TypeOf(v).String(), reflect.ValueOf(v), decoded)
	}
}

func assertSlicesNotNull(t *testing.T, where string, v reflect.Value, decoded any) {
	t.Helper()
	switch v.Kind() {
	case reflect.Struct:
		m, _ := decoded.(map[string]any)
		for i := 0; i < v.NumField(); i++ {
			f := v.Type().Field(i)
			if !f.IsExported() {
				continue
			}
			name := strings.Split(f.Tag.Get("json"), ",")[0]
			if f.Anonymous && name == "" {
				assertSlicesNotNull(t, where, v.Field(i), decoded)
				continue
			}
			if name == "" || name == "-" {
				continue
			}
			child, present := m[name]
			if f.Type.Kind() == reflect.Slice {
				if !present || child == nil {
					t.Errorf("%s.%s encodes as null or is missing", where, name)
				}
			}
			assertSlicesNotNull(t, where+"."+name, v.Field(i), child)
		}
	case reflect.Slice:
		arr, _ := decoded.([]any)
		for i := 0; i < v.Len() && i < len(arr); i++ {
			assertSlicesNotNull(t, where, v.Index(i), arr[i])
		}
	case reflect.Map:
		m, _ := decoded.(map[string]any)
		for _, k := range v.MapKeys() {
			if m[k.String()] == nil {
				t.Errorf("%s[%s] is null", where, k)
			}
		}
	}
}

func TestPhoneJIDOnlyOnChatsAndMessages(t *testing.T) {
	phone := domain.Ptr("5551@s.whatsapp.net")
	st := &phoneStore{phone: phone}
	s := newTestServer(t, func(d *Deps) { d.Store = st })
	if body := call(t, s, "GET", "/chats", "").Body.String(); !strings.Contains(body, `"phoneJid":null`) || !strings.Contains(body, `"phoneJid":"5551@s.whatsapp.net"`) {
		t.Errorf("/chats: %s", body)
	}
	if body := call(t, s, "GET", "/messages?chat=c", "").Body.String(); !strings.Contains(body, `"senderPhoneJid":null`) || !strings.Contains(body, `"editedAt":null`) {
		t.Errorf("/messages: %s", body)
	}
	if body := call(t, s, "GET", "/search?q=x", "").Body.String(); strings.Contains(body, "senderPhoneJid") {
		t.Errorf("/search leaks senderPhoneJid: %s", body)
	}
}

type phoneStore struct {
	stubStore
	phone *string
}

func (p *phoneStore) ListChats(int, bool) ([]domain.ChatSummary, error) {
	return []domain.ChatSummary{{JID: "a@s.whatsapp.net"}, {JID: "1@lid", PhoneJID: p.phone}}, nil
}

func (p *phoneStore) ListMessages(string, int, *int64) ([]domain.StoredMessage, error) {
	return []domain.StoredMessage{{ID: "m"}}, nil
}

func (p *phoneStore) SearchMessages(store.SearchMessagesOptions) ([]domain.SearchHit, error) {
	return []domain.SearchHit{{Message: domain.StoredMessage{ID: "m", SenderPhoneJID: p.phone}}}, nil
}

// ------------------------------------------------------------------ dashboard

func TestDashboard(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html": {Data: []byte("<html>painel</html>")},
		"app.js":     {Data: []byte("var x;")},
	}
	s := newTestServer(t, func(d *Deps) { d.Dashboard = fsys })
	get := func(path string, h map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", path, nil)
		for k, v := range h {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec
	}
	rec := get("/dashboard", nil)
	assertDashboardHeaders(t, rec)
	if rec.Code != 308 || rec.Header().Get("Location") != "/dashboard/" || rec.Body.Len() != 0 {
		t.Fatalf("redirect: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	rec = get("/dashboard/", nil)
	if rec.Code != 200 || rec.Body.String() != "<html>painel</html>" || rec.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("index: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	assertDashboardHeaders(t, rec)
	etag := rec.Header().Get("ETag")
	if rec = get("/dashboard/", map[string]string{"If-None-Match": etag}); rec.Code != 304 {
		t.Fatalf("conditional: %d", rec.Code)
	}
	assertDashboardHeaders(t, rec)
	if rec = get("/dashboard/app.js", nil); rec.Header().Get("Content-Type") != "application/javascript; charset=utf-8" || rec.Header().Get("Cache-Control") != "public, max-age=0" {
		t.Fatalf("js headers: %v", rec.Header())
	}
	assertDashboardHeaders(t, rec)
	if rec = get("/dashboard/../../etc/passwd", nil); rec.Code == 200 {
		t.Fatal("path traversal served a file")
	}
	if rec = get("/dashboard/nope.js", nil); rec.Code != 404 || !strings.Contains(rec.Body.String(), `"Route GET:/dashboard/nope.js not found"`) {
		t.Fatalf("missing: %d %s", rec.Code, rec.Body.String())
	}
	assertDashboardHeaders(t, rec)

	rec = call(t, s, "GET", "/chats", "")
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Header().Get("X-Frame-Options") != "" {
		t.Fatalf("API headers: %v", rec.Header())
	}
}

func assertDashboardHeaders(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	want := map[string]string{
		"X-Frame-Options":         "DENY",
		"Content-Security-Policy": "frame-ancestors 'none'; default-src 'self'; img-src 'self' data:",
		"X-Content-Type-Options":  "nosniff",
		"Referrer-Policy":         "no-referrer",
	}
	for k, v := range want {
		if got := rec.Header().Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
}

func TestEmbeddedDashboard(t *testing.T) {
	s := newTestServer(t, nil)
	req := httptest.NewRequest("GET", "/dashboard/", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "whats-bridge") {
		t.Fatalf("embedded index: %d", rec.Code)
	}
	// The CSP has no 'unsafe-inline': inline styles and scripts would be blocked.
	if body := rec.Body.String(); strings.Contains(body, "style=") || strings.Contains(body, "<style") || strings.Contains(body, "<script>") {
		t.Fatal("index.html has inline style or script")
	}
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/dashboard/mock-data.js", nil))
	if rec.Code != 404 {
		t.Fatalf("mock data is served in production: %d", rec.Code)
	}
}

// ------------------------------------------------------------------ SSE and lifecycle

func startServer(t *testing.T, s *Server) (string, chan error) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Serve(l) }()
	return "http://" + l.Addr().String(), done
}

func TestEventsStreamAndShutdown(t *testing.T) {
	hub := events.NewHub(events.Options{MaxClients: 1})
	metrics := &recordingMetrics{}
	s := newTestServer(t, func(d *Deps) { d.Events = hub; d.Metrics = metrics })
	base, done := startServer(t, s)

	req, _ := http.NewRequest("GET", base+"/events?chat=a@s.whatsapp.net", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream; charset=utf-8" ||
		res.Header.Get("Cache-Control") != "no-cache, no-transform" || res.Header.Get("X-Trace-Id") == "" {
		t.Fatalf("headers: %d %v", res.StatusCode, res.Header)
	}
	reader := bufio.NewReader(res.Body)
	readEvent := func() string {
		var b strings.Builder
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatalf("read: %v (so far %q)", err, b.String())
			}
			b.WriteString(line)
			if line == "\n" && strings.Contains(b.String(), "event:") {
				return b.String()
			}
		}
	}
	ready := readEvent()
	if !strings.HasPrefix(ready, "retry: 5000\n\nevent: ready\ndata: {\"version\":\"1.0.0\",\"session\":{\"state\":\"open\",\"since\":42}}\n\n") {
		t.Fatalf("ready: %q", ready)
	}

	// The second stream does not fit.
	req2, _ := http.NewRequest("GET", base+"/events", nil)
	req2.Header.Set("Authorization", "Bearer "+testToken)
	res2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	body2, _ := io.ReadAll(res2.Body)
	res2.Body.Close()
	if res2.StatusCode != 429 || !strings.Contains(string(body2), "TOO_MANY_STREAMS") {
		t.Fatalf("second stream: %d %s", res2.StatusCode, body2)
	}

	hub.PublishMessage(domain.StoredMessage{ID: "m2", ChatJID: "b@s.whatsapp.net"}, nil)
	hub.PublishMessage(domain.StoredMessage{ID: "m1", ChatJID: "a@s.whatsapp.net", Text: domain.Ptr("oi")}, domain.Ptr("Ana"))
	ev := readEvent()
	if !strings.HasPrefix(ev, "id: m1\nevent: message\ndata: ") || !strings.Contains(ev, `"chatName":"Ana"`) {
		t.Fatalf("message: %q", ev)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := s.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown hung with an open stream: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("serve: %v", err)
	}
	for _, c := range metrics.all() {
		if c.Tool == "/events" {
			t.Fatal("/events must not be recorded")
		}
	}
	if c := metrics.all(); len(c) != 0 {
		t.Fatalf("unexpected records: %+v", c)
	}
}

func TestShutdownCancelsPairing(t *testing.T) {
	wa := &blockingWA{started: make(chan struct{}), stopped: make(chan struct{})}
	s := newTestServer(t, func(d *Deps) { d.WhatsApp = wa })
	rec := call(t, s, "POST", "/session/pair", "")
	if rec.Code != 200 || rec.Body.String() != `{"started":true}` {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	<-wa.started
	_ = s.Shutdown(context.Background())
	select {
	case <-wa.stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("pairing context not cancelled on shutdown")
	}
}

type pairCodeWA struct {
	stubWA
	phone string
	err   error
}

func (p *pairCodeWA) PairCode(_ context.Context, phone string) (string, error) {
	p.phone = phone
	if p.err != nil {
		return "", p.err
	}
	return "ABCD-EFGH", nil
}

func TestProfileRoutes(t *testing.T) {
	g := &stubGate{}
	s := newTestServer(t, func(d *Deps) { d.Gate = g })
	rec := call(t, s, "POST", "/profile/draft", `{"about":"Novo recado","name":null}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"confirmToken":"ptok"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if g.profileIn == nil || g.profileIn.Name != nil || g.profileIn.About == nil || *g.profileIn.About != "Novo recado" {
		t.Errorf("input %+v", g.profileIn)
	}
	rec = call(t, s, "POST", "/profile/draft", `{"about":42}`)
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "VALIDATION") {
		t.Errorf("wrong type: %d %s", rec.Code, rec.Body.String())
	}
	rec = call(t, s, "POST", "/profile/confirm", `{"confirmToken":"ptok"}`)
	if rec.Code != 200 || rec.Body.String() != `{"changed":["about"]}` {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	rec = call(t, s, "POST", "/profile/confirm", `{}`)
	if rec.Code != 400 {
		t.Errorf("missing token: %d", rec.Code)
	}
}

func TestSessionPairCode(t *testing.T) {
	wa := &pairCodeWA{}
	s := newTestServer(t, func(d *Deps) { d.WhatsApp = wa })
	rec := call(t, s, "POST", "/session/pair-code", `{"phone":"+55 (11) 99999-8888"}`)
	if rec.Code != 200 || rec.Body.String() != `{"code":"ABCD-EFGH"}` {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if wa.phone != "5511999998888" {
		t.Errorf("phone sent to WhatsApp = %q", wa.phone)
	}

	for _, body := range []string{``, `{}`, `{"phone":""}`, `{"phone":"1234"}`, `{"phone":"55119999x8888"}`, `{"phone":"1234567890123456"}`} {
		wa.phone = ""
		rec := call(t, s, "POST", "/session/pair-code", body)
		if rec.Code != 400 || !strings.Contains(rec.Body.String(), "VALIDATION") || wa.phone != "" {
			t.Errorf("body %q: %d %s (phone %q)", body, rec.Code, rec.Body.String(), wa.phone)
		}
	}

	wa.err = apperr.Conflict("NOT_PAIRING", "no pairing in progress")
	rec = call(t, s, "POST", "/session/pair-code", `{"phone":"5511999998888"}`)
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), "NOT_PAIRING") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}

func TestFetchHistoryRoute(t *testing.T) {
	s := newTestServer(t, func(d *Deps) { d.WhatsApp = &stubWA{} })
	for body, count := range map[string]string{``: "50", `{}`: "50", `{"count":20}`: "20"} {
		rec := call(t, s, "POST", "/chats/1@lid/history", body)
		if want := `{"chatJid":"1@lid","complete":true,"imported":` + count + `,"oldestAt":null}`; rec.Code != 200 || rec.Body.String() != want {
			t.Errorf("body %q: %d %s", body, rec.Code, rec.Body.String())
		}
	}
	for _, body := range []string{`{"count":0}`, `{"count":51}`, `{"count":1.5}`, `{"count":"10"}`} {
		if rec := call(t, s, "POST", "/chats/1@lid/history", body); rec.Code != 400 {
			t.Errorf("body %q: %d %s", body, rec.Code, rec.Body.String())
		}
	}
}

type blockingWA struct {
	stubWA
	started, stopped chan struct{}
}

func (b *blockingWA) ForcePair(ctx context.Context) error {
	close(b.started)
	<-ctx.Done()
	close(b.stopped)
	return ctx.Err()
}

func TestMetricsRecording(t *testing.T) {
	m := &recordingMetrics{}
	s := newTestServer(t, func(d *Deps) { d.Metrics = m })
	req := httptest.NewRequest("GET", "/nope?x=1", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	s.Handler().ServeHTTP(httptest.NewRecorder(), req)
	req = httptest.NewRequest("GET", "/spam?junk=1", nil)
	s.Handler().ServeHTTP(httptest.NewRecorder(), req)
	req = httptest.NewRequest("GET", "/chats", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("X-WA-Agent", "dashboard")
	s.Handler().ServeHTTP(httptest.NewRecorder(), req)
	req = httptest.NewRequest("POST", "/chats/x@s.whatsapp.net/read", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("X-WA-Tool", "wa_mark_read")
	s.Handler().ServeHTTP(httptest.NewRecorder(), req)

	got := m.all()
	if len(got) != 2 {
		t.Fatalf("records: %+v", got)
	}
	if got[0].Tool != "unmatched" || got[0].Status != domain.CallError || got[0].Error != nil {
		t.Errorf("unknown route record: %+v", got[0])
	}
	if got[1].Tool != "wa_mark_read" || got[1].Status != domain.CallOK || got[1].Agent != "unknown" {
		t.Errorf("tool record: %+v", got[1])
	}
}

// The dashboard approves a draft by its id, with the same extra confirmations as the
// token route, and that call is recorded under the dashboard's name.
func TestConfirmDraftByID(t *testing.T) {
	gate := &stubGate{}
	m := &recordingMetrics{}
	s := newTestServer(t, func(d *Deps) { d.Gate = gate; d.Metrics = m })
	post := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("X-WA-Agent", "dashboard")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec
	}

	rec := post("/gate/drafts/abc123/confirm", "")
	if rec.Code != 200 || rec.Body.String() != `{"etaMs":1,"sendId":"s"}` {
		t.Fatalf("no body: %d %s", rec.Code, rec.Body.String())
	}
	rec = post("/gate/drafts/abc123/confirm", `{"urgent":true,"acknowledge":["NEVER_CONTACTED"]}`)
	if rec.Code != 200 {
		t.Fatalf("with body: %d %s", rec.Code, rec.Body.String())
	}
	want := []string{
		"abc123 urgent=false ack=[] agent=dashboard",
		"abc123 urgent=true ack=[NEVER_CONTACTED] agent=dashboard",
	}
	if !reflect.DeepEqual(gate.confirmedByID, want) {
		t.Fatalf("gate calls %q", gate.confirmedByID)
	}

	if rec = post("/gate/drafts/abc123/confirm", `{"urgent":"yes"}`); rec.Code != 400 {
		t.Fatalf("bad urgent: %d %s", rec.Code, rec.Body.String())
	}
	if rec = post("/gate/drafts/abc123/confirm", `[]`); rec.Code != 400 {
		t.Fatalf("array body: %d %s", rec.Code, rec.Body.String())
	}

	gate.confirmErr = apperr.New("CONFIRMATION_REQUIRED", http.StatusPreconditionRequired, "additional confirmation required").
		WithDetail(map[string]any{"missing": []string{"urgent"}})
	rec = post("/gate/drafts/abc123/confirm", "")
	if rec.Code != 428 || !strings.Contains(rec.Body.String(), `"missing":["urgent"]`) {
		t.Fatalf("gate error: %d %s", rec.Code, rec.Body.String())
	}

	got := m.all()
	if len(got) != 5 {
		t.Fatalf("dashboard gate calls must be recorded, got %+v", got)
	}
	for _, c := range got {
		if c.Agent != "dashboard" || c.Tool != "/gate/drafts/:id/confirm" {
			t.Errorf("record %+v", c)
		}
	}
}

func TestMetricsCallsErrorsFilter(t *testing.T) {
	m := &recordingMetrics{}
	s := newTestServer(t, func(d *Deps) { d.Metrics = m })
	rec := call(t, s, "GET", "/metrics/calls?errors=true&window=3600000&limit=8", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"error":"MEDIA_EXPIRED"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if !reflect.DeepEqual(m.errorsQuery, []int64{3_600_000, 8}) {
		t.Fatalf("window and limit: %v", m.errorsQuery)
	}
	if rec = call(t, s, "GET", "/metrics/calls?errors=true", ""); rec.Code != 200 || !reflect.DeepEqual(m.errorsQuery, []int64{86_400_000, 100}) {
		t.Fatalf("defaults: %d %v", rec.Code, m.errorsQuery)
	}
	if rec = call(t, s, "GET", "/metrics/calls?errors=true&window=x", ""); rec.Code != 400 {
		t.Fatalf("bad window: %d %s", rec.Code, rec.Body.String())
	}
	if rec = call(t, s, "GET", "/metrics/calls", ""); rec.Code != 200 || rec.Body.String() != `{"calls":[]}` {
		t.Fatalf("unfiltered: %d %s", rec.Code, rec.Body.String())
	}
}

func TestReactRefusesBlockedChat(t *testing.T) {
	const chat = "5551999998888@s.whatsapp.net"
	gate := &stubGate{blocked: map[string]bool{chat: true}}
	s := newTestServer(t, func(d *Deps) {
		d.Store = &stubStore{msg: &domain.StoredMessage{ID: "m1", ChatJID: chat}}
		d.Gate = gate
	})
	rec := call(t, s, "POST", "/messages/m1/react", `{"emoji":"👍"}`)
	if rec.Code != 403 || !strings.Contains(rec.Body.String(), `"BLOCKED"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	gate.blocked = nil
	if rec = call(t, s, "POST", "/messages/m1/react", `{"emoji":"👍"}`); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}
