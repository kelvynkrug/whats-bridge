// Package daemon wires the packages together and owns the boot and shutdown order. It is
// the only place that knows every concrete type.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/api"
	"github.com/kelvynkrug/whats-bridge/internal/audit"
	"github.com/kelvynkrug/whats-bridge/internal/config"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/events"
	"github.com/kelvynkrug/whats-bridge/internal/logx"
	"github.com/kelvynkrug/whats-bridge/internal/media"
	"github.com/kelvynkrug/whats-bridge/internal/media/outbound"
	"github.com/kelvynkrug/whats-bridge/internal/metrics"
	"github.com/kelvynkrug/whats-bridge/internal/phone"
	"github.com/kelvynkrug/whats-bridge/internal/send"
	"github.com/kelvynkrug/whats-bridge/internal/status"
	"github.com/kelvynkrug/whats-bridge/internal/store"
	"github.com/kelvynkrug/whats-bridge/internal/whatsapp"
)

// Shutdown budgets. The API, the send gate and the media jobs stop in parallel, each
// with DrainTimeout; then the WhatsApp socket, metrics and database close. Past
// ShutdownTimeout, Run gives up waiting and returns ErrShutdownTimeout.
const (
	DrainTimeout    = 5 * time.Second
	ShutdownTimeout = 8 * time.Second
)

// ErrInstanceRunning means another daemon holds the lock of this state folder.
var ErrInstanceRunning = errors.New("another whats-bridge daemon is running with this state folder")

// ErrShutdownTimeout means the shutdown did not finish within ShutdownTimeout.
var ErrShutdownTimeout = errors.New("shutdown did not finish in time")

// connectWhatsApp opens the WhatsApp session. Tests replace it to boot without a network.
var connectWhatsApp = func(ctx context.Context, wa *whatsapp.Conn) error { return wa.Connect(ctx) }

// Above these autoreply limits the daemon warns at boot.
const (
	autoReplyHighPerHour = 600
	autoReplyHighPerDay  = 5000
)

// Run boots the daemon and blocks until ctx ends, then shuts down within ShutdownTimeout
// (returning ErrShutdownTimeout past it). Boot order: refuse a Baileys state folder, umask,
// log, lock, state folder permissions, database, listener, WhatsApp. The port is taken
// before the WhatsApp session opens, so a second daemon on the same port fails before it
// can touch the session.
func Run(ctx context.Context, cfg *config.Config, version string) error {
	if err := refuseBaileysState(cfg.Home); err != nil {
		return err
	}
	syscall.Umask(0o077)

	log, closeLog, err := logx.New(logx.Options{Level: cfg.LogLevel, File: cfg.LogFile, Stderr: true})
	if err != nil {
		return fmt.Errorf("open log: %w", err)
	}
	defer func() { _ = closeLog() }()

	if err := os.MkdirAll(cfg.Home, 0o700); err != nil {
		return fmt.Errorf("create state folder: %w", err)
	}
	unlock, err := lock(cfg.LockPath)
	if err != nil {
		return err
	}
	defer unlock()

	log.Info("starting whats-bridge", "home", cfg.Home, "port", cfg.Port, "version", version)
	for _, warning := range append(cfg.Warnings, cfg.RestrictStateDir()...) {
		log.Warn(warning)
	}

	// Resources close in reverse order of creation: by the deferred call on a boot error,
	// or by shutdown, under its hard cutoff.
	var res cleanup
	shuttingDown := false
	defer func() {
		if !shuttingDown {
			res.run()
		}
	}()

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	res.add(func() {
		if err := st.Close(); err != nil {
			log.Error("close database", "error", err)
		}
	})
	if err := st.Migrate(); err != nil {
		return fmt.Errorf("migrate database: %w", err)
	}
	if v, err := st.SchemaVersion(); err == nil {
		log.Info("database migrated", "schema", v)
	}
	if n, err := st.FailOrphanSends(time.Now().UnixMilli()); err != nil {
		log.Error("fail orphan sends", "error", err)
	} else if n > 0 {
		log.Warn("sends interrupted by the last shutdown marked as failed", "orphans", n)
	}

	mtr := metrics.New(st, log)
	res.add(mtr.Close)
	aud := audit.New(st, log)
	hub := events.NewHub(events.Options{})

	wa := whatsapp.New(whatsapp.Deps{
		Store:         st,
		Log:           log,
		SessionDBPath: cfg.SessionDBPath,
		MediaDir:      cfg.MediaDir,
		HistoryDays:   cfg.HistoryDays,
		DeviceName:    cfg.DeviceName,
		LogLevel:      cfg.LogLevel,
		ProtocolDebug: cfg.ProtocolDebug,
	})
	res.add(wa.Close)
	if n, err := wa.ReapplyStoredChanges(); err != nil {
		log.Error("reapply stored changes", "error", err)
	} else if n > 0 {
		log.Info("edits and deletions stored as messages were reapplied", "reapplied", n)
	}
	mtr.SetSessionProvider(wa.SessionState)

	proc, err := media.NewProcessor(cfg, st, downloader{wa}, log)
	if err != nil {
		return err
	}
	gate := send.NewGate(send.Deps{
		Conn:   wa,
		Store:  st,
		Audit:  aud,
		Config: cfg,
		Media:  outbound.NewBuilder(cfg.FFmpegBin, wa),
		Log:    log,
	})
	auto := send.NewAutoReply(gate, cfg.AutoReply)
	if cfg.AutoReply.Enabled {
		log.Warn("autoreply mode enabled: POST /auto/reply sends without a human approving each message",
			"tokenPath", cfg.AutoReply.TokenPath)
		if cfg.AutoReply.OwnerJID != "" {
			log.Info("autoreply may write to the owner's chat without a message to answer",
				"owner", phone.Mask(cfg.AutoReply.OwnerJID), "perHour", cfg.AutoReply.OwnerPerHour)
		}
		if f := cfg.AutoReply.FollowUp; f.Enabled {
			log.Info("autoreply may send follow-ups to people it already talked to (POST /auto/follow-up)",
				"perDay", f.PerDay, "chatIntervalHours", int64(f.ChatInterval.Hours()), "inboundDays", int64(f.InboundWindow.Hours()/24), "maxUnanswered", f.MaxUnanswered)
		}
		if len(cfg.AutoReply.Stages) > 0 {
			log.Info("autoreply may label chats with their stage (POST /auto/stage)", "stages", strings.Join(cfg.AutoReply.Stages, ", "))
			auto.CheckStages()
		}
		if cfg.AutoReply.PerHour > autoReplyHighPerHour || cfg.AutoReply.PerDay > autoReplyHighPerDay {
			log.Warn("autoreply limits are very high; an account that answers this much can be restricted by WhatsApp",
				"perHour", cfg.AutoReply.PerHour, "perDay", cfg.AutoReply.PerDay)
		}
	}

	stat := status.NewProvider(status.ProviderDeps{Config: cfg, Version: version, Store: st, Media: proc, Events: hub})
	dir := status.NewDirectory(status.DirectoryDeps{
		Port:      cfg.Port,
		Account:   cfg.Account,
		Instances: cfg.Instances,
		Session:   wa.SessionState,
	})
	if len(cfg.Instances) > 0 && !listsPort(cfg.Instances, cfg.Port) {
		log.Warn("this instance's port is not in WA_BRIDGE_INSTANCES; the dashboard switcher shows it first, without a public port", "port", cfg.Port)
	}

	srv, err := api.New(api.Deps{
		Version:        version,
		Token:          cfg.Token,
		AutoReplyToken: cfg.AutoReply.Token,
		AutoReply:      auto,
		Account:        cfg.Account,
		Store:          st,
		WhatsApp:       wa,
		Media:          proc,
		Gate:           gate,
		Metrics:        mtr,
		Audit:          aud,
		Events:         hub,
		Status:         stat,
		Instances:      dir,
		Log:            log,
	})
	if err != nil {
		return err
	}

	wa.OnMessage(func(m domain.StoredMessage) {
		name, err := st.GetChatName(m.ChatJID)
		if err != nil {
			log.Warn("chat name for event", "error", err)
		}
		hub.PublishMessage(m, name)
	})
	wa.OnMissing(func(m domain.MissingMessage) {
		name, err := st.GetChatName(m.ChatJID)
		if err != nil {
			log.Warn("chat name for event", "error", err)
		}
		hub.PublishMissing(m, name)
	})
	wa.OnMessage(auto.ObserveMessage)
	wa.OnLabels(auto.CheckStages)

	host, err := bindHost(os.Getenv("WA_BRIDGE_BIND"), containerMarkers)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(cfg.Port)))
	if err != nil {
		return fmt.Errorf("listen on %s:%d: %w", host, cfg.Port, err)
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()

	retentionCtx, stopRetention := context.WithCancel(context.Background())
	retentionDone := make(chan struct{})
	go func() {
		defer close(retentionDone)
		retentionLoop(retentionCtx, st, stat, cfg, log)
	}()
	res.add(func() {
		stopRetention()
		<-retentionDone
	})

	var runErr error
	if err := connectWhatsApp(ctx, wa); err != nil {
		runErr = fmt.Errorf("connect to WhatsApp: %w", err)
	} else {
		log.Info("whats-bridge ready",
			"url", fmt.Sprintf("http://%s:%d", config.Host, cfg.Port),
			"dashboard", fmt.Sprintf("http://%s:%d/dashboard", config.Host, cfg.Port))
		select {
		case <-ctx.Done():
			log.Info("shutting down whats-bridge")
		case runErr = <-serveErr:
			log.Error("HTTP server stopped", "error", runErr)
		}
	}

	shuttingDown = true
	err = shutdown(log, []shutdownStep{
		{"close API", srv.Shutdown},
		{"stop send gate", gate.Shutdown},
		{"stop media jobs", proc.Close},
	}, res.run, DrainTimeout, ShutdownTimeout)
	if err != nil {
		log.Error("shutdown", "error", err)
		if runErr == nil {
			runErr = err
		}
	}
	return runErr
}

// shutdownStep is one part of the daemon that stops within a deadline.
type shutdownStep struct {
	name string
	stop func(context.Context) error
}

// shutdown runs the drain steps in parallel, each with its own drain budget, so a slow
// one (a long request, a send still recording its outcome) never eats the budget of the
// others. Then closeAll runs, without logout: the credentials stay valid for the next
// boot. Past hardLimit it stops waiting and returns ErrShutdownTimeout; the process exits
// with what is still open.
func shutdown(log *slog.Logger, drain []shutdownStep, closeAll func(), drainBudget, hardLimit time.Duration) error {
	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		for _, step := range drain {
			wg.Go(func() {
				ctx, cancel := context.WithTimeout(context.Background(), drainBudget)
				defer cancel()
				if err := step.stop(ctx); err != nil {
					log.Error(step.name, "error", err)
				}
			})
		}
		wg.Wait()
		closeAll()
	}()
	timer := time.NewTimer(hardLimit)
	defer timer.Stop()
	select {
	case <-done:
		return nil
	case <-timer.C:
		return ErrShutdownTimeout
	}
}

// cleanup closes resources in reverse order of registration, once.
type cleanup struct {
	mu    sync.Mutex
	steps []func()
}

func (c *cleanup) add(f func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.steps = append(c.steps, f)
}

func (c *cleanup) run() {
	c.mu.Lock()
	steps := c.steps
	c.steps = nil
	c.mu.Unlock()
	for i := len(steps) - 1; i >= 0; i-- {
		steps[i]()
	}
}

// retentionLoop runs retention at boot and every store.RetentionInterval. A failure is
// logged and never stops the daemon.
func retentionLoop(ctx context.Context, st *store.Store, stat *status.Provider, cfg *config.Config, log *slog.Logger) {
	run := func() {
		now := time.Now().UnixMilli()
		r, err := store.RunRetention(st, log, store.RetentionPolicy{
			MessagesDays: cfg.Retention.MessagesDays,
			MediaDays:    cfg.Retention.MediaDays,
			MetricsDays:  cfg.Retention.MetricsDays,
			MediaDir:     cfg.MediaDir,
		}, now)
		if err != nil {
			log.Error("retention failed", "error", err)
			return
		}
		stat.RecordRetention(status.RetentionResult{
			Messages:   r.Messages,
			MediaFiles: r.MediaFiles,
			Calls:      r.Calls,
			Drafts:     r.Drafts,
		}, now)
	}
	run()
	t := time.NewTicker(store.RetentionInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			run()
		}
	}
}

// containerMarkers are the files container runtimes create inside every container:
// Docker's /.dockerenv and Podman's /run/.containerenv.
var containerMarkers = []string{"/.dockerenv", "/run/.containerenv"}

// bindHost is the address the API listens on: always 127.0.0.1, except inside a container
// (one of markers exists), where WA_BRIDGE_BIND=0.0.0.0 lets the published port reach the
// daemon (the compose file publishes it on the host's 127.0.0.1 only). Outside a container
// the override is refused, so a stray variable never opens the API to the local network.
func bindHost(bind string, markers []string) (string, error) {
	if bind == "" || bind == config.Host {
		return config.Host, nil
	}
	if bind != "0.0.0.0" {
		return "", fmt.Errorf("WA_BRIDGE_BIND=%q: only 127.0.0.1 or, inside a container, 0.0.0.0 are accepted", bind)
	}
	for _, marker := range markers {
		if _, err := os.Stat(marker); err == nil {
			return bind, nil
		}
	}
	return "", errors.New("WA_BRIDGE_BIND=0.0.0.0 is only honored inside a container; unset it to listen on 127.0.0.1")
}

// refuseBaileysState refuses the state folder of a Baileys-based bridge: its auth/ holds a Baileys session,
// and a second session on the same account gets the device removed.
func refuseBaileysState(home string) error {
	if info, err := os.Stat(filepath.Join(home, "auth")); err == nil && info.IsDir() {
		return fmt.Errorf("%s looks like the state folder of a Baileys-based bridge (it has auth/); use a separate WA_BRIDGE_HOME for whats-bridge and bring the history with `whats-bridge import`", home)
	}
	return nil
}

// lock takes the instance flock without waiting. The CLI takes the same lock to refuse
// an import while the daemon runs.
func lock(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrInstanceRunning
		}
		return nil, fmt.Errorf("lock state folder: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

func listsPort(instances []config.InstanceRef, port int) bool {
	for _, i := range instances {
		if i.Port == port {
			return true
		}
	}
	return false
}

// downloader adapts the connection to media.Downloader, which also wants view-once.
type downloader struct{ wa *whatsapp.Conn }

func (d downloader) Download(ctx context.Context, id string) ([]byte, string, bool, error) {
	data, mime, err := d.wa.Download(ctx, id)
	if err != nil {
		return nil, "", false, err
	}
	// A failed lookup only loses the view-once hint; the processor still reads the raw.
	viewOnce, _ := d.wa.IsViewOnce(id)
	return data, mime, viewOnce, nil
}
