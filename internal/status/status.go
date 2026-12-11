// Package status composes the installation health shown by the dashboard (GET /status)
// and the directory of accounts on this machine (GET /instances). Nothing here is a
// secret: no token, credential or phone number.
package status

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/config"
	"github.com/kelvynkrug/whats-bridge/internal/media"
)

// mediaScanTTL is how long one measurement of the media directory is reused.
const mediaScanTTL = time.Minute

// servicePrefix is the launchd label prefix of whats-bridge services.
const servicePrefix = "local.whats-bridge"

// MediaUsage is the size of the media directory on disk.
type MediaUsage struct {
	Bytes      int64 `json:"bytes"`
	Files      int   `json:"files"`
	MeasuredAt int64 `json:"measuredAt"`
}

// RetentionResult counts what one retention run removed.
type RetentionResult struct {
	Messages   int `json:"messages"`
	MediaFiles int `json:"mediaFiles"`
	Calls      int `json:"calls"`
	Drafts     int `json:"drafts"`
}

// RetentionRun is the last retention run.
type RetentionRun struct {
	At     int64           `json:"at"`
	Result RetentionResult `json:"result"`
}

// RetentionView is the retention configuration plus the last run, or null.
type RetentionView struct {
	MessagesDays int           `json:"messagesDays"`
	MediaDays    int           `json:"mediaDays"`
	MetricsDays  int           `json:"metricsDays"`
	Last         *RetentionRun `json:"last"`
}

// QueueStats is the media processing queue.
type QueueStats struct {
	Running int `json:"running"`
	Queued  int `json:"queued"`
	Max     int `json:"max"`
}

// WhisperModel is the configured whisper model file and whether it exists.
type WhisperModel struct {
	Name    string `json:"name"`
	Present bool   `json:"present"`
}

// Snapshot is the installation health returned by GET /status. It keeps the original
// StatusSnapshot shape, with "go" (the Go runtime version) in place of "node".
type Snapshot struct {
	Version   string `json:"version"`
	PID       int    `json:"pid"`
	Go        string `json:"go"`
	StartedAt int64  `json:"startedAt"`
	// Service is who supervises the process: "launchd (<label>)", "systemd", "docker" or null.
	Service       *string       `json:"service"`
	SchemaVersion int           `json:"schemaVersion"`
	DBBytes       int64         `json:"dbBytes"`
	Media         MediaUsage    `json:"media"`
	Retention     RetentionView `json:"retention"`
	HistoryDays   int           `json:"historyDays"`
	MediaQueue    QueueStats    `json:"mediaQueue"`
	EventStreams  int           `json:"eventStreams"`
	WhisperModel  WhisperModel  `json:"whisperModel"`
	// StateDirMode is the state directory permission in octal ("700" expected), or null.
	StateDirMode *string `json:"stateDirMode"`
}

// SchemaSource reports the database schema version.
type SchemaSource interface {
	SchemaVersion() (int, error)
}

// QueueSource reports the media queue.
type QueueSource interface {
	QueueStats() media.QueueStats
}

// StreamCounter reports how many SSE streams are open.
type StreamCounter interface {
	Size() int
}

// ProviderDeps are the dependencies of a Provider.
type ProviderDeps struct {
	Config  *config.Config
	Version string
	Store   SchemaSource
	Media   QueueSource
	Events  StreamCounter
	// Getenv reads the environment for service detection; nil means os.Getenv.
	Getenv func(string) string
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// Provider builds the installation snapshot. It keeps the last retention run and caches
// the media directory measurement. It is safe for concurrent use.
type Provider struct {
	deps      ProviderDeps
	startedAt int64

	mu            sync.Mutex
	lastRetention *RetentionRun
	mediaCache    *MediaUsage
}

// NewProvider builds a Provider; the process start time is now.
func NewProvider(deps ProviderDeps) *Provider {
	if deps.Getenv == nil {
		deps.Getenv = os.Getenv
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	return &Provider{deps: deps, startedAt: deps.Now().UnixMilli()}
}

// RecordRetention stores the result of the last retention run, at epoch ms.
func (p *Provider) RecordRetention(result RetentionResult, at int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lastRetention = &RetentionRun{At: at, Result: result}
}

// Snapshot returns the current health. The media directory is measured again at most
// once per minute.
func (p *Provider) Snapshot(ctx context.Context) (Snapshot, error) {
	return p.snapshotAt(ctx, p.deps.Now().UnixMilli())
}

func (p *Provider) snapshotAt(ctx context.Context, now int64) (Snapshot, error) {
	cfg := p.deps.Config
	schema, err := p.deps.Store.SchemaVersion()
	if err != nil {
		return Snapshot{}, err
	}

	p.mu.Lock()
	if p.mediaCache == nil || now-p.mediaCache.MeasuredAt > mediaScanTTL.Milliseconds() {
		bytes, files := measureDir(ctx, cfg.MediaDir)
		p.mediaCache = &MediaUsage{Bytes: bytes, Files: files, MeasuredAt: now}
	}
	media := *p.mediaCache
	var last *RetentionRun
	if p.lastRetention != nil {
		r := *p.lastRetention
		last = &r
	}
	p.mu.Unlock()

	var stateDirMode *string
	if info, err := os.Stat(cfg.Home); err == nil {
		mode := strconv.FormatUint(uint64(info.Mode().Perm()), 8)
		stateDirMode = &mode
	}

	q := p.deps.Media.QueueStats()
	db := cfg.DBPath
	return Snapshot{
		Version:       p.deps.Version,
		PID:           os.Getpid(),
		Go:            runtime.Version(),
		StartedAt:     p.startedAt,
		Service:       DetectService(p.deps.Getenv, "/.dockerenv"),
		SchemaVersion: schema,
		DBBytes:       sizeOf(db) + sizeOf(db+"-wal") + sizeOf(db+"-shm"),
		Media:         media,
		Retention: RetentionView{
			MessagesDays: cfg.Retention.MessagesDays,
			MediaDays:    cfg.Retention.MediaDays,
			MetricsDays:  cfg.Retention.MetricsDays,
			Last:         last,
		},
		HistoryDays:  cfg.HistoryDays,
		MediaQueue:   QueueStats{Running: q.Running, Queued: q.Queued, Max: q.Max},
		EventStreams: p.deps.Events.Size(),
		WhisperModel: WhisperModel{Name: baseName(cfg.WhisperModel), Present: exists(cfg.WhisperModel)},
		StateDirMode: stateDirMode,
	}, nil
}

// podmanMarker is the file Podman creates inside a container, where Docker has /.dockerenv.
const podmanMarker = "/run/.containerenv"

// DetectService finds who supervises the process from the hints each supervisor leaves
// in the environment. dockerenv is the marker file Docker creates.
func DetectService(getenv func(string) string, dockerenv string) *string {
	if xpc := getenv("XPC_SERVICE_NAME"); xpc != "" && strings.HasPrefix(xpc, servicePrefix) {
		s := "launchd (" + xpc + ")"
		return &s
	}
	if getenv("INVOCATION_ID") != "" {
		s := "systemd"
		return &s
	}
	if dockerenv != "" && exists(dockerenv) {
		s := "docker"
		return &s
	}
	if exists(podmanMarker) {
		s := "podman"
		return &s
	}
	return nil
}

// measureDir sums the size and count of regular files under dir, recursively. Files
// that vanish mid-walk (retention) and unreadable directories are skipped.
func measureDir(ctx context.Context, dir string) (int64, int) {
	var bytes int64
	var files int
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		bytes += info.Size()
		files++
		return nil
	})
	return bytes, files
}

func sizeOf(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

func exists(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}

// baseName is like Node's path.basename: "" stays "" and trailing slashes are ignored.
func baseName(path string) string {
	trimmed := strings.TrimRight(path, "/")
	if trimmed == "" {
		return ""
	}
	return filepath.Base(trimmed)
}
