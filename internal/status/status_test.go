package status

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/config"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/media"
)

type fakeSchema struct{ v int }

func (f fakeSchema) SchemaVersion() (int, error) { return f.v, nil }

type fakeQueue struct{}

func (fakeQueue) QueueStats() media.QueueStats {
	return media.QueueStats{Running: 1, Queued: 2, Max: 10}
}

type fakeStreams struct{ n int }

func (f fakeStreams) Size() int { return f.n }

func setupDir(t *testing.T) *config.Config {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "media", "chat"), 0o700); err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(dir, "media", "chat", "a.ogg"), []byte(strings.Repeat("x", 100)), 0o600))
	must(os.WriteFile(filepath.Join(dir, "media", "chat", "b.jpg"), []byte(strings.Repeat("y", 50)), 0o600))
	must(os.WriteFile(filepath.Join(dir, "wa.db"), []byte(strings.Repeat("d", 4096)), 0o600))
	must(os.WriteFile(filepath.Join(dir, "wa.db-wal"), []byte("w"), 0o600))
	must(os.Chmod(dir, 0o700))
	return &config.Config{
		Home:         dir,
		DBPath:       filepath.Join(dir, "wa.db"),
		MediaDir:     filepath.Join(dir, "media"),
		WhisperModel: filepath.Join(dir, "models", "ggml-x.bin"),
		HistoryDays:  7,
		Retention:    config.Retention{MessagesDays: 0, MediaDays: 30, MetricsDays: 30},
	}
}

func TestSnapshot(t *testing.T) {
	cfg := setupDir(t)
	p := NewProvider(ProviderDeps{
		Config: cfg, Version: "9.9.9", Store: fakeSchema{6}, Media: fakeQueue{}, Events: fakeStreams{3},
		Getenv: func(string) string { return "" },
	})
	p.RecordRetention(RetentionResult{Messages: 0, MediaFiles: 4, Calls: 9, Drafts: 1}, 1234)

	snap, err := p.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snap.Version != "9.9.9" || snap.SchemaVersion != 6 || snap.Go != runtime.Version() || snap.PID != os.Getpid() {
		t.Fatalf("identity fields: %+v", snap)
	}
	if snap.DBBytes != 4097 {
		t.Fatalf("dbBytes = %d", snap.DBBytes)
	}
	if snap.Media.Bytes != 150 || snap.Media.Files != 2 {
		t.Fatalf("media = %+v", snap.Media)
	}
	want := &RetentionRun{At: 1234, Result: RetentionResult{MediaFiles: 4, Calls: 9, Drafts: 1}}
	if !reflect.DeepEqual(snap.Retention.Last, want) || snap.Retention.MediaDays != 30 {
		t.Fatalf("retention = %+v", snap.Retention)
	}
	if snap.MediaQueue != (QueueStats{Running: 1, Queued: 2, Max: 10}) || snap.EventStreams != 3 {
		t.Fatalf("queue/streams = %+v %d", snap.MediaQueue, snap.EventStreams)
	}
	if snap.WhisperModel != (WhisperModel{Name: "ggml-x.bin", Present: false}) {
		t.Fatalf("whisper = %+v", snap.WhisperModel)
	}
	if snap.StateDirMode == nil || *snap.StateDirMode != "700" {
		t.Fatalf("stateDirMode = %v", snap.StateDirMode)
	}
	if snap.Service != nil {
		t.Fatalf("service = %v", *snap.Service)
	}

	raw, _ := json.Marshal(snap)
	var keys map[string]any
	_ = json.Unmarshal(raw, &keys)
	for _, k := range []string{"version", "pid", "go", "startedAt", "service", "schemaVersion", "dbBytes", "media", "retention", "historyDays", "mediaQueue", "eventStreams", "whisperModel", "stateDirMode"} {
		if _, ok := keys[k]; !ok {
			t.Fatalf("missing key %q in %s", k, raw)
		}
	}
	if _, ok := keys["node"]; ok {
		t.Fatal("node must not be present")
	}
}

func TestMediaMeasuredAtMostOncePerMinute(t *testing.T) {
	cfg := setupDir(t)
	now := time.UnixMilli(1_000_000)
	p := NewProvider(ProviderDeps{
		Config: cfg, Store: fakeSchema{6}, Media: fakeQueue{}, Events: fakeStreams{},
		Getenv: func(string) string { return "" }, Now: func() time.Time { return now },
	})
	first, _ := p.Snapshot(context.Background())
	if err := os.WriteFile(filepath.Join(cfg.MediaDir, "c.bin"), []byte("zzzz"), 0o600); err != nil {
		t.Fatal(err)
	}
	now = now.Add(59 * time.Second)
	cached, _ := p.Snapshot(context.Background())
	if cached.Media != first.Media {
		t.Fatalf("measured again within the minute: %+v vs %+v", cached.Media, first.Media)
	}
	now = now.Add(2 * time.Second)
	fresh, _ := p.Snapshot(context.Background())
	if fresh.Media.Files != 3 || fresh.Media.Bytes != 154 || fresh.Media.MeasuredAt != now.UnixMilli() {
		t.Fatalf("not measured again: %+v", fresh.Media)
	}
}

func TestSnapshotSchemaError(t *testing.T) {
	cfg := setupDir(t)
	p := NewProvider(ProviderDeps{Config: cfg, Store: errSchema{}, Media: fakeQueue{}, Events: fakeStreams{}})
	if _, err := p.Snapshot(context.Background()); err == nil {
		t.Fatal("want error")
	}
}

type errSchema struct{}

func (errSchema) SchemaVersion() (int, error) { return 0, errors.New("db closed") }

func TestDetectService(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	check := func(got *string, want string) {
		t.Helper()
		if want == "" {
			if got != nil {
				t.Fatalf("got %q want nil", *got)
			}
			return
		}
		if got == nil || *got != want {
			t.Fatalf("got %v want %q", got, want)
		}
	}
	check(DetectService(env(map[string]string{"XPC_SERVICE_NAME": "local.whats-bridge"}), ""), "launchd (local.whats-bridge)")
	check(DetectService(env(map[string]string{"XPC_SERVICE_NAME": "local.whats-bridge.7791"}), ""), "launchd (local.whats-bridge.7791)")
	check(DetectService(env(map[string]string{"XPC_SERVICE_NAME": "local.other-service"}), ""), "")
	check(DetectService(env(map[string]string{"INVOCATION_ID": "abc"}), ""), "systemd")
	marker := filepath.Join(t.TempDir(), "dockerenv")
	check(DetectService(env(nil), marker), "")
	_ = os.WriteFile(marker, nil, 0o600)
	check(DetectService(env(nil), marker), "docker")
}

// ---------------------------------------------------------------- instances

var account = config.Account{Label: domain.Ptr("Pessoal"), Description: domain.Ptr("meu número"), Color: domain.Ptr("#2563eb"), TokenPath: "/x/token"}

func ref(port int, public int) config.InstanceRef {
	r := config.InstanceRef{Port: port}
	if public != 0 {
		r.PublicPort = domain.Ptr(public)
	}
	return r
}

func session(state domain.SessionStatus) func() domain.SessionState {
	return func() domain.SessionState { return domain.SessionState{State: state} }
}

func directory(refs []config.InstanceRef, health map[int]any, port int, state domain.SessionStatus, acct config.Account) (*Directory, *[]int) {
	var calls []int
	var mu = make(chan struct{}, 1)
	mu <- struct{}{}
	d := NewDirectory(DirectoryDeps{
		Port: port, Account: acct, Instances: refs, Session: session(state),
		FetchHealth: func(_ context.Context, p int) (any, error) {
			<-mu
			calls = append(calls, p)
			mu <- struct{}{}
			v := health[p]
			if err, ok := v.(error); ok {
				return nil, err
			}
			return v, nil
		},
	})
	return d, &calls
}

func view(port int, public *int, label, color *string, state string, self bool) InstanceView {
	return InstanceView{Port: port, PublicPort: public, Label: label, Color: color, State: state, Self: self}
}

func jsonOf(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestInstancesWithoutListOnlySelf(t *testing.T) {
	d, calls := directory(nil, nil, 7788, domain.SessionOpen, account)
	got := d.List(context.Background())
	want := []InstanceView{view(7788, nil, domain.Ptr("Pessoal"), domain.Ptr("#2563eb"), "open", true)}
	if jsonOf(got) != jsonOf(want) {
		t.Fatalf("got %s", jsonOf(got))
	}
	if len(*calls) != 0 {
		t.Fatal("no HTTP expected")
	}
}

func TestInstancesSelfFromConfigOtherFromHealth(t *testing.T) {
	d, calls := directory(
		[]config.InstanceRef{ref(7788, 8443), ref(7789, 8444)},
		map[int]any{7789: map[string]any{
			"ok": true, "version": "1.0.0",
			"session": map[string]any{"state": "pairing", "since": 1.0},
			"account": map[string]any{"label": "Business", "description": "segredo", "color": "#16a34a", "tokenPath": "/y/token"},
		}},
		7788, domain.SessionConnecting, account,
	)
	got := d.List(context.Background())
	want := []InstanceView{
		view(7788, domain.Ptr(8443), domain.Ptr("Pessoal"), domain.Ptr("#2563eb"), "connecting", true),
		view(7789, domain.Ptr(8444), domain.Ptr("Business"), domain.Ptr("#16a34a"), "pairing", false),
	}
	if jsonOf(got) != jsonOf(want) {
		t.Fatalf("got %s", jsonOf(got))
	}
	if !reflect.DeepEqual(*calls, []int{7789}) {
		t.Fatalf("calls = %v", *calls)
	}
	for _, item := range got {
		var m map[string]any
		_ = json.Unmarshal([]byte(jsonOf(item)), &m)
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if strings.Join(keys, ",") != "color,label,port,publicPort,self,state" {
			t.Fatalf("keys = %v", keys)
		}
	}
}

func TestInstancesOfflineOnError(t *testing.T) {
	d, _ := directory(
		[]config.InstanceRef{ref(7788, 0), ref(7789, 0), ref(7790, 0)},
		map[int]any{7789: errors.New("ECONNREFUSED"), 7790: errors.New("timeout")},
		7788, domain.SessionOpen, account,
	)
	got := d.List(context.Background())
	for _, i := range []int{1, 2} {
		want := view(got[i].Port, nil, nil, nil, "offline", false)
		if jsonOf(got[i]) != jsonOf(want) {
			t.Fatalf("got %s", jsonOf(got[i]))
		}
	}
}

func TestInstancesSanitizeUntrustedHealth(t *testing.T) {
	longLabel := "  x" + strings.Repeat("y", 77)
	d, _ := directory(
		[]config.InstanceRef{ref(7788, 0), ref(7789, 0), ref(7790, 0), ref(7791, 0), ref(7792, 0)},
		map[int]any{
			7789: map[string]any{"ok": true, "session": map[string]any{"state": "hacked"}, "account": map[string]any{"label": longLabel, "color": "red;background:url(x)"}},
			7790: map[string]any{"session": map[string]any{"state": "open"}, "account": map[string]any{"label": "Sem ok"}},
			7791: "não é objeto",
			7792: map[string]any{"ok": true, "session": nil, "account": map[string]any{"label": 42.0, "color": "#12345"}},
		},
		7788, domain.SessionOpen, account,
	)
	got := d.List(context.Background())
	bad, noOK, notObject, wrongTypes := got[1], got[2], got[3], got[4]
	if bad.State != "unknown" || bad.Color != nil || bad.Label == nil || len(*bad.Label) != 40 || !strings.HasPrefix(*bad.Label, "x") {
		t.Fatalf("bad = %s", jsonOf(bad))
	}
	if noOK.State != "offline" || noOK.Label != nil {
		t.Fatalf("noOK = %s", jsonOf(noOK))
	}
	if notObject.State != "offline" {
		t.Fatalf("notObject = %s", jsonOf(notObject))
	}
	if wrongTypes.Label != nil || wrongTypes.Color != nil || wrongTypes.State != "unknown" {
		t.Fatalf("wrongTypes = %s", jsonOf(wrongTypes))
	}
}

func TestInstancesSelfMissingGoesFirst(t *testing.T) {
	d, _ := directory(
		[]config.InstanceRef{ref(7789, 8444)},
		map[int]any{7789: map[string]any{"ok": true, "session": map[string]any{"state": "open"}, "account": map[string]any{"label": "Business", "color": nil}}},
		7788, domain.SessionOpen, account,
	)
	got := d.List(context.Background())
	if len(got) != 2 || got[0].Port != 7788 || got[0].PublicPort != nil || !got[0].Self || got[1].Port != 7789 || *got[1].PublicPort != 8444 || got[1].Self {
		t.Fatalf("got %s", jsonOf(got))
	}
}

func TestInstancesWithoutAccount(t *testing.T) {
	d, _ := directory(nil, nil, 7788, domain.SessionOpen, config.Account{TokenPath: "/t"})
	got := d.List(context.Background())
	if got[0].Label != nil || got[0].Color != nil {
		t.Fatalf("got %s", jsonOf(got))
	}
}

func TestCleanLabelUTF16(t *testing.T) {
	s := strings.Repeat("a", 39) + "😀"
	if got := *cleanLabel(&s); got != strings.Repeat("a", 39) {
		t.Fatalf("surrogate pair split: %q", got)
	}
	s = "\ufeff  oi \u00a0"
	if got := *cleanLabel(&s); got != "oi" {
		t.Fatalf("trim: %q", got)
	}
}

func portOf(t *testing.T, srv *httptest.Server) int {
	t.Helper()
	_, p, _ := net.SplitHostPort(srv.Listener.Addr().String())
	n, _ := strconv.Atoi(p)
	return n
}

func TestFetchLocalHealthReal(t *testing.T) {
	jsonServer := func(status int, body string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}))
	}
	good := jsonServer(200, `{"ok":true,"session":{"state":"open"},"account":{"label":"Business","color":"#16a34a"}}`)
	defer good.Close()
	broken := jsonServer(500, `{"ok":true,"session":{"state":"open"},"account":{"label":"Quebrada"}}`)
	defer broken.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, good.URL+"/health", http.StatusFound)
	}))
	defer redirect.Close()
	closed := jsonServer(200, `{}`)
	closedPort := portOf(t, closed)
	closed.Close()

	d := NewDirectory(DirectoryDeps{
		Port: 1, Account: account, Session: session(domain.SessionOpen),
		Instances: []config.InstanceRef{ref(portOf(t, good), 0), ref(portOf(t, broken), 0), ref(closedPort, 0), ref(portOf(t, redirect), 0)},
	})
	got := d.List(context.Background())
	if *got[1].Label != "Business" || got[1].State != "open" {
		t.Fatalf("good = %s", jsonOf(got[1]))
	}
	for _, v := range got[2:] {
		if v.Label != nil || v.State != "offline" {
			t.Fatalf("want offline: %s", jsonOf(v))
		}
	}
}

func TestFetchLocalHealthTimeout(t *testing.T) {
	release := make(chan struct{})
	silent := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	stalled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{"ok":true,"session":{"state":"open"},`))
		w.(http.Flusher).Flush()
		<-release
	}))
	defer func() {
		close(release)
		silent.Close()
		stalled.Close()
	}()
	d := NewDirectory(DirectoryDeps{
		Port: 1, Account: account, Session: session(domain.SessionOpen),
		Instances: []config.InstanceRef{ref(portOf(t, silent), 0), ref(portOf(t, stalled), 0)},
	})
	started := time.Now()
	got := d.List(context.Background())
	elapsed := time.Since(started)
	if got[1].State != "offline" || got[2].State != "offline" {
		t.Fatalf("got %s", jsonOf(got))
	}
	if elapsed > 4*time.Second {
		t.Fatalf("took %s, should run in parallel within the timeout", elapsed)
	}
}
