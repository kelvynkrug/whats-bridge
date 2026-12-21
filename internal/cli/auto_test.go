package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// startAutoDaemon serves /health and the autoreply routes, recording each call.
func startAutoDaemon(t *testing.T, status map[string]any, fail map[string]int) *[]string {
	t.Helper()
	var mu sync.Mutex
	calls := []string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/health" {
			_, _ = w.Write([]byte(`{"ok":true,"version":"9","session":{"state":"open","since":1},"account":{"label":null,"tokenPath":"x"}}`))
			return
		}
		if r.Header.Get("Authorization") != "Bearer secret" {
			w.WriteHeader(401)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		call := r.Method + " " + r.URL.RequestURI()
		if len(raw) > 0 {
			call += " " + string(raw)
		}
		calls = append(calls, call)
		if code, ok := fail[r.URL.Path]; ok {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{"error":{"code":"AUTOREPLY_DISABLED","message":"off"}}`))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/auto/chats/") {
			_ = json.NewEncoder(w).Encode(map[string]any{"chat": map[string]any{
				"chatJid": "5511999998888@s.whatsapp.net", "paused": strings.HasSuffix(r.URL.Path, "/pause"),
				"reason": "manual", "pausedUntil": nil}})
			return
		}
		_ = json.NewEncoder(w).Encode(status)
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	t.Setenv("WA_BRIDGE_HOME", t.TempDir())
	t.Setenv("WA_BRIDGE_PORT", u.Port())
	t.Setenv("WA_BRIDGE_TOKEN", "secret")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	return &calls
}

func autoStatus(paused bool) map[string]any {
	return map[string]any{
		"enabled": true, "paused": paused, "pausedReason": "send_failures", "changedAt": 1, "active": !paused,
		"limits":      map[string]any{"perHour": 60, "perDay": 300},
		"counters":    map[string]any{"sentLastHour": 3, "sentLastDay": 9, "refusedLastHour": 2, "attemptsInWindow": 5, "failedInWindow": 2},
		"pausedChats": []any{}, "chat": nil,
	}
}

func TestAutoOnOffStatus(t *testing.T) {
	calls := startAutoDaemon(t, autoStatus(true), nil)
	a, out, _ := testApp(t)
	if code := a.main([]string{"auto", "status"}); code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	s := out.String()
	for _, want := range []string{"autoreply: paused (send_failures)", "3 in the last hour (limit 60)", "failed to send in the last 10 min: 2 of 5"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q:\n%s", want, s)
		}
	}
	for _, args := range [][]string{{"auto", "off"}, {"auto", "on"}} {
		if code := a.main(args); code != 0 {
			t.Fatalf("%v exit %d", args, code)
		}
	}
	if code := a.main([]string{"auto", "pause", "-chat", "5511999998888@s.whatsapp.net", "-minutes", "30"}); code != 0 {
		t.Fatalf("pause exit %d", code)
	}
	if code := a.main([]string{"auto", "resume", "-chat", "5511999998888@s.whatsapp.net"}); code != 0 {
		t.Fatalf("resume exit %d", code)
	}
	want := []string{
		"GET /auto", "POST /auto/pause", "POST /auto/resume",
		`POST /auto/chats/5511999998888@s.whatsapp.net/pause {"minutes":30}`,
		"POST /auto/chats/5511999998888@s.whatsapp.net/resume",
	}
	if strings.Join(*calls, "|") != strings.Join(want, "|") {
		t.Fatalf("calls\n%v\nwant\n%v", *calls, want)
	}
	if strings.Contains(out.String(), "5511999998888") {
		t.Errorf("printed the full number:\n%s", out)
	}
}

func TestAutoCreateLabels(t *testing.T) {
	for want, created := range map[string][]string{"labels created: Novo, Com o Kelvyn": {"Novo", "Com o Kelvyn"}, "every stage already has its label": {}} {
		calls := startAutoDaemon(t, map[string]any{"created": created}, nil)
		a, out, _ := testApp(t)
		if code := a.main([]string{"auto", "create-labels"}); code != 0 || !strings.Contains(out.String(), want) {
			t.Fatalf("exit %d:\n%s", code, out)
		}
		if got := strings.Join(*calls, "|"); got != "POST /auto/stages/labels" {
			t.Fatalf("calls %q", got)
		}
	}
	startAutoDaemon(t, nil, map[string]int{"/auto/stages/labels": 409})
	a, _, _ := testApp(t)
	if code := a.main([]string{"auto", "create-labels"}); code != exitFail {
		t.Fatalf("a refusal exits %d", code)
	}
}

func TestAutoStatusShowsStagesWithoutALabel(t *testing.T) {
	st := autoStatus(false)
	st["stages"] = []any{map[string]any{"name": "Novo", "hasLabel": true}, map[string]any{"name": "Proposta", "hasLabel": false}}
	for synced, want := range map[bool]string{true: "no label on the account for: Proposta;", false: "were not read from WhatsApp yet"} {
		st["stagesSynced"] = synced
		startAutoDaemon(t, st, nil)
		a, out, errOut := testApp(t)
		if code := a.main([]string{"auto", "status"}); code != 0 {
			t.Fatalf("exit %d", code)
		}
		all := out.String() + errOut.String()
		if !strings.Contains(all, "stages: Novo, Proposta") || !strings.Contains(all, want) ||
			(!synced && strings.Contains(all, "no label")) {
			t.Fatalf("synced %v:\n%s", synced, all)
		}
	}
}

func TestAutoUsage(t *testing.T) {
	startAutoDaemon(t, autoStatus(false), nil)
	a, _, _ := testApp(t)
	for _, args := range [][]string{{"auto"}, {"auto", "maybe"}, {"auto", "pause"}, {"auto", "resume"}, {"auto", "on", "extra"}} {
		if code := a.main(args); code != exitUsage {
			t.Errorf("%v exit %d, want %d", args, code, exitUsage)
		}
	}
}

func TestAutoOnWhenDisabled(t *testing.T) {
	startAutoDaemon(t, autoStatus(false), map[string]int{"/auto/resume": 409})
	a, _, errOut := testApp(t)
	if code := a.main([]string{"auto", "on"}); code != exitFail {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(errOut.String(), "WA_AUTOREPLY_ENABLED=true") {
		t.Fatalf("stderr:\n%s", errOut)
	}
}

func TestDoctorChecksTheAutoReplyToken(t *testing.T) {
	files := map[string]fakeInfo{"/h/token": {mode: 0o600}}
	in := baseDoctor(files, nil)
	in.AutoReplyTokenPath = "/h/autoreply-token"
	if c := findCheck(doctorChecks(in), "autoreply"); c != nil {
		t.Fatalf("a missing autoreply token is not a problem: %+v", c)
	}
	files["/h/autoreply-token"] = fakeInfo{mode: 0o644}
	c := findCheck(doctorChecks(in), "autoreply-token has mode 644")
	if c == nil || c.Level != levelWarn || !strings.Contains(c.Fix, "chmod 600 /h/autoreply-token") {
		t.Fatalf("check %+v", c)
	}
	files["/h/autoreply-token"] = fakeInfo{mode: 0o600}
	if c := findCheck(doctorChecks(in), "autoreply token present"); c == nil || c.Level != levelOK {
		t.Fatalf("check %+v", c)
	}
}

func TestAutoStatusShowsTheOwner(t *testing.T) {
	st := autoStatus(false)
	st["owner"] = "+55 51 ****-0000"
	st["limits"].(map[string]any)["ownerPerHour"] = 20
	st["counters"].(map[string]any)["ownerSentLastHour"] = 4
	st["counters"].(map[string]any)["approvalsUsedLastHour"] = 2
	startAutoDaemon(t, st, nil)
	a, out, _ := testApp(t)
	if code := a.main([]string{"auto", "status"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(out.String(), "owner: +55 51 ****-0000, 4 messages in the last hour (limit 20), 2 replies released by /admin in the last hour") {
		t.Fatalf("output:\n%s", out)
	}
}

func TestAutoStatusShowsTheFollowUps(t *testing.T) {
	startAutoDaemon(t, autoStatus(false), nil)
	a, out, _ := testApp(t)
	if code := a.main([]string{"auto", "status"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(out.String(), "follow-ups: disabled (WA_AUTOREPLY_FOLLOWUP_ENABLED)") {
		t.Fatalf("output:\n%s", out)
	}

	st := autoStatus(false)
	st["followUp"] = map[string]any{
		"enabled": true, "active": true, "perDay": 20, "chatIntervalMs": 72 * 3_600_000, "inboundWindowMs": 30 * 86_400_000,
		"maxUnanswered": 2, "sentLastHour": 1, "sentLastDay": 6, "refusedLastHour": 3,
	}
	startAutoDaemon(t, st, nil)
	a, out, _ = testApp(t)
	if code := a.main([]string{"auto", "status"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{
		"follow-ups: 1 in the last hour, 6 in the last day (limit 20), refused in the last hour: 3",
		"one per chat every 3d, to people who wrote in the last 30d, at most 2 in a row without an answer",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
}
