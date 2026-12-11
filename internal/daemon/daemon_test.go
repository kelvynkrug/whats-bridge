package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/config"
	"github.com/kelvynkrug/whats-bridge/internal/store"
	"github.com/kelvynkrug/whats-bridge/internal/whatsapp"
)

func TestRefuseBaileysState(t *testing.T) {
	home := t.TempDir()
	if err := refuseBaileysState(home); err != nil {
		t.Fatalf("empty folder refused: %v", err)
	}
	if err := os.Mkdir(filepath.Join(home, "auth"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := refuseBaileysState(home); err == nil {
		t.Fatal("folder with auth/ accepted")
	}
}

func TestLockIsExclusive(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".lock")
	unlock, err := lock(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lock(path); !errors.Is(err, ErrInstanceRunning) {
		t.Fatalf("second lock: got %v, want ErrInstanceRunning", err)
	}
	unlock()
	again, err := lock(path)
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	again()
}

func TestBindHost(t *testing.T) {
	dir := t.TempDir()
	docker := filepath.Join(dir, ".dockerenv")
	podman := filepath.Join(dir, ".containerenv")
	missing := filepath.Join(dir, "absent")
	for _, m := range []string{docker, podman} {
		if err := os.WriteFile(m, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		bind    string
		markers []string
		want    string
		fail    bool
	}{
		{"", []string{missing}, "127.0.0.1", false},
		{"127.0.0.1", []string{missing}, "127.0.0.1", false},
		{"0.0.0.0", []string{missing}, "", true},
		{"0.0.0.0", nil, "", true},
		{"0.0.0.0", []string{docker, missing}, "0.0.0.0", false},
		{"0.0.0.0", []string{missing, podman}, "0.0.0.0", false},
		{"192.168.0.10", []string{docker}, "", true},
	}
	for _, c := range cases {
		got, err := bindHost(c.bind, c.markers)
		if (err != nil) != c.fail || got != c.want {
			t.Errorf("bindHost(%q, %v) = %q, %v", c.bind, c.markers, got, err)
		}
	}
}

func TestContainerMarkersIncludePodman(t *testing.T) {
	if !slices.Contains(containerMarkers, "/.dockerenv") || !slices.Contains(containerMarkers, "/run/.containerenv") {
		t.Fatalf("containerMarkers = %v", containerMarkers)
	}
}

// recorder records the order shutdown calls things in.
type recorder struct {
	mu    sync.Mutex
	calls []string
}

func (r *recorder) add(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, s)
}

func (r *recorder) list() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

var quietLog = slog.New(slog.DiscardHandler)

func TestShutdownDrainsInParallelThenCloses(t *testing.T) {
	rec := &recorder{}
	var started sync.WaitGroup
	started.Add(3)
	step := func(name string) shutdownStep {
		return shutdownStep{name, func(ctx context.Context) error {
			started.Done()
			started.Wait() // every drain step runs at the same time
			rec.add(name)
			return nil
		}}
	}
	var res cleanup
	res.add(func() { rec.add("store") })
	res.add(func() { rec.add("whatsapp") })
	res.add(func() { rec.add("retention") })

	err := shutdown(quietLog, []shutdownStep{step("api"), step("gate"), step("media")}, res.run, time.Second, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	got := rec.list()
	if len(got) != 6 || !slices.Equal(got[3:], []string{"retention", "whatsapp", "store"}) {
		t.Fatalf("order = %v", got)
	}
	drained := slices.Clone(got[:3])
	slices.Sort(drained)
	if !slices.Equal(drained, []string{"api", "gate", "media"}) {
		t.Fatalf("drain steps = %v", got[:3])
	}
}

func TestShutdownGivesEachStepItsOwnBudget(t *testing.T) {
	rec := &recorder{}
	slow := shutdownStep{"api", func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}}
	gate := shutdownStep{"gate", func(ctx context.Context) error {
		// The gate still has its whole budget even though the API used all of its own.
		time.Sleep(20 * time.Millisecond)
		if ctx.Err() != nil {
			rec.add("gate starved")
		}
		rec.add("gate")
		return nil
	}}
	err := shutdown(quietLog, []shutdownStep{slow, gate}, func() { rec.add("close") }, 50*time.Millisecond, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if got := rec.list(); !slices.Equal(got, []string{"gate", "close"}) {
		t.Fatalf("calls = %v", got)
	}
}

func TestShutdownHardCutoff(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	start := time.Now()
	err := shutdown(quietLog, nil, func() { <-block }, time.Second, 50*time.Millisecond)
	if !errors.Is(err, ErrShutdownTimeout) {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("a stuck close held the shutdown")
	}
}

func TestCleanupRunsOnceInReverse(t *testing.T) {
	rec := &recorder{}
	var c cleanup
	c.add(func() { rec.add("a") })
	c.add(func() { rec.add("b") })
	c.run()
	c.run()
	if got := rec.list(); !slices.Equal(got, []string{"b", "a"}) {
		t.Fatalf("calls = %v", got)
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// TestRunBootsAndShutsDown boots the real daemon on a temp state folder, with the
// WhatsApp connection replaced, and checks the API answers and a cancelled ctx brings
// everything down: the lock is released and the database is closed and consistent.
func TestRunBootsAndShutsDown(t *testing.T) {
	home := t.TempDir()
	port := freePort(t)
	t.Setenv("WA_BRIDGE_HOME", home)
	t.Setenv("WA_BRIDGE_PORT", strconv.Itoa(port))
	t.Setenv("WA_BRIDGE_BIND", "")
	t.Setenv("LOG_LEVEL", "error")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}

	connected := make(chan struct{})
	orig := connectWhatsApp
	connectWhatsApp = func(context.Context, *whatsapp.Conn) error {
		close(connected)
		return nil
	}
	t.Cleanup(func() { connectWhatsApp = orig })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runErr := make(chan error, 1)
	go func() { runErr <- Run(ctx, cfg, "test") }()

	select {
	case <-connected:
	case err := <-runErr:
		t.Fatalf("Run returned during boot: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("boot did not reach the WhatsApp connection")
	}
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/health", port))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/health = %d", resp.StatusCode)
	}
	if _, err := lock(cfg.LockPath); !errors.Is(err, ErrInstanceRunning) {
		t.Fatalf("lock while running: %v", err)
	}

	cancel()
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(ShutdownTimeout + 2*time.Second):
		t.Fatal("shutdown did not finish")
	}

	unlock, err := lock(cfg.LockPath)
	if err != nil {
		t.Fatalf("lock after shutdown: %v", err)
	}
	unlock()
	if resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/health", port)); err == nil {
		_ = resp.Body.Close()
		t.Fatal("API still listening after shutdown")
	}
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if v, err := st.SchemaVersion(); err != nil || v == 0 {
		t.Fatalf("schema after shutdown = %d, %v", v, err)
	}
}

func TestRunFailedConnectShutsDown(t *testing.T) {
	home := t.TempDir()
	t.Setenv("WA_BRIDGE_HOME", home)
	t.Setenv("WA_BRIDGE_PORT", strconv.Itoa(freePort(t)))
	t.Setenv("WA_BRIDGE_BIND", "")
	t.Setenv("LOG_LEVEL", "error")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	orig := connectWhatsApp
	connectWhatsApp = func(context.Context, *whatsapp.Conn) error { return errors.New("no network") }
	t.Cleanup(func() { connectWhatsApp = orig })

	if err := Run(context.Background(), cfg, "test"); err == nil || !strings.Contains(err.Error(), "no network") {
		t.Fatalf("Run = %v", err)
	}
	unlock, err := lock(cfg.LockPath)
	if err != nil {
		t.Fatalf("lock after a failed boot: %v", err)
	}
	unlock()
}
