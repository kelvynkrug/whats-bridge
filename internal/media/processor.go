// Package media materializes WhatsApp media on disk: download, local transcription with
// whisper.cpp and video keyframes with ffmpeg. It never interprets content with a language
// model; the consuming agent only receives the path.
package media

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types/events"
	"golang.org/x/sync/singleflight"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/kelvynkrug/whats-bridge/internal/apperr"
	"github.com/kelvynkrug/whats-bridge/internal/config"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/store"
)

// MaxFrames caps the keyframes extracted from a video.
const MaxFrames = 12

// DownloadTimeout caps one media download, so a download stuck mid body never holds a
// queue slot forever.
const DownloadTimeout = 5 * time.Minute

// Error codes stored in MediaArtifact.Error.
const (
	CodeRawUnavailable           = "RAW_UNAVAILABLE"
	CodeUnsupportedMediaType     = "UNSUPPORTED_MEDIA_TYPE"
	CodeMediaExpired             = "MEDIA_EXPIRED"
	CodeDownloadFailed           = "DOWNLOAD_FAILED"
	CodeWhisperModelMissing      = "WHISPER_MODEL_MISSING"
	CodeWhisperFailed            = "WHISPER_FAILED"
	CodeFFmpegAudioExtractFailed = "FFMPEG_AUDIO_EXTRACT_FAILED"
	CodeFFmpegFramesFailed       = "FFMPEG_FRAMES_FAILED"
	// CodePruned is set by retention when it deletes the file of a materialized media.
	CodePruned = "PRUNED"
)

// softErrorPrefixes are errors where the media materialized and only the extra
// (transcript or frames) failed.
var softErrorPrefixes = []string{
	CodeWhisperModelMissing,
	CodeWhisperFailed,
	CodeFFmpegAudioExtractFailed,
	CodeFFmpegFramesFailed,
}

// ErrMediaExpired can be returned (wrapped or not) by a Downloader when the media is gone
// from the WhatsApp servers. whatsmeow's 404 and 410 download errors are treated the same.
var ErrMediaExpired = errors.New("media expired on the WhatsApp servers")

// Downloader downloads and decrypts the media of a message. The WhatsApp client
// implements it. mime and viewOnce are what the client knows about the message; they are
// used when the stored raw message does not say.
type Downloader interface {
	Download(ctx context.Context, messageID string) (data []byte, mime string, viewOnce bool, err error)
}

// Store is the persistence the processor needs. "Not found" is a nil pointer (or "")
// with a nil error.
type Store interface {
	GetMessage(id string) (*domain.StoredMessage, error)
	GetRawJSON(id string) (string, error)
	GetMedia(messageID string) (*domain.MediaArtifact, error)
	// SaveMedia upserts the artifact and keeps messages.media_state coherent with it. It
	// stores nothing and returns store.ErrMessageGone when the message is not stored.
	SaveMedia(a domain.MediaArtifact) error
}

// MaterializeOptions selects the optional work of Materialize. Nil means false.
type MaterializeOptions struct {
	Transcribe *bool
	Frames     *bool
}

// QueueStats is the occupancy of the media queue, for GET /status.
type QueueStats struct {
	Running int `json:"running"`
	Queued  int `json:"queued"`
	Max     int `json:"max"`
}

// errClosed is what Materialize returns once the processor is closing.
var errClosed = apperr.Unavailable("SHUTTING_DOWN", "the daemon is shutting down; try again after it restarts")

// Processor downloads, transcribes and extracts keyframes from message media,
// idempotently and with concurrent calls for the same message collapsed into one job.
type Processor struct {
	cfg        *config.Config
	store      Store
	downloader Downloader
	log        *slog.Logger
	limiter    *Limiter
	group      singleflight.Group

	// ctx is the base of every job; Close cancels it, which also kills ffmpeg and whisper.
	ctx    context.Context
	cancel context.CancelFunc
	mu     sync.Mutex
	closed bool
	jobs   sync.WaitGroup
}

// NewProcessor builds a Processor. At most cfg.MediaConcurrency jobs run at once: each
// whisper loads the whole model in memory and competes for the GPU.
func NewProcessor(cfg *config.Config, store Store, downloader Downloader, log *slog.Logger) (*Processor, error) {
	limiter, err := NewLimiter(cfg.MediaConcurrency)
	if err != nil {
		return nil, err
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Processor{cfg: cfg, store: store, downloader: downloader, log: log, limiter: limiter, ctx: ctx, cancel: cancel}, nil
}

// Close cancels the running and queued jobs (killing their ffmpeg and whisper processes)
// and waits for them to return, until ctx ends. After Close, Materialize fails with
// SHUTTING_DOWN, so no job touches the store once it is closed.
func (p *Processor) Close(ctx context.Context) error {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	p.cancel()
	done := make(chan struct{})
	go func() {
		p.jobs.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("media jobs still running: %w", ctx.Err())
	}
}

// startJob registers a job unless the processor is closing.
func (p *Processor) startJob() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	p.jobs.Add(1)
	return true
}

// QueueStats reports the media queue occupancy.
func (p *Processor) QueueStats() QueueStats {
	return QueueStats{Running: p.limiter.Running(), Queued: p.limiter.Queued(), Max: p.cfg.MediaConcurrency}
}

type jobOptions struct {
	transcribe bool
	frames     bool
}

// Materialize puts the media of messageID on disk, idempotently. A concurrent call for
// the same message waits for the same job (with the options of the first call) without
// taking another slot; past the concurrency cap, calls wait in a FIFO queue. The job keeps
// running if ctx ends; only this caller stops waiting. Only Close stops a job. Failures
// of the media itself are reported in the artifact's Error; the returned error is for
// store, disk, ctx or shutdown failures.
func (p *Processor) Materialize(ctx context.Context, messageID string, opts MaterializeOptions) (domain.MediaArtifact, error) {
	jo := jobOptions{transcribe: opts.Transcribe != nil && *opts.Transcribe, frames: opts.Frames != nil && *opts.Frames}
	ch := p.group.DoChan(messageID, func() (any, error) {
		if !p.startJob() {
			return domain.MediaArtifact{}, errClosed
		}
		defer p.jobs.Done()
		var out domain.MediaArtifact
		err := p.limiter.Run(p.ctx, func() error {
			a, err := p.doMaterialize(p.ctx, messageID, jo)
			out = a
			return err
		})
		if err != nil && p.ctx.Err() != nil {
			err = errClosed
		}
		return out, err
	})
	select {
	case <-ctx.Done():
		return domain.MediaArtifact{}, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return domain.MediaArtifact{}, res.Err
		}
		a := res.Val.(domain.MediaArtifact)
		a.FramePaths = append([]string{}, a.FramePaths...)
		return a, nil
	}
}

func (p *Processor) doMaterialize(ctx context.Context, messageID string, opts jobOptions) (domain.MediaArtifact, error) {
	cached, err := p.store.GetMedia(messageID)
	if err != nil {
		return domain.MediaArtifact{}, err
	}
	// Audio whose file retention deleted: what the agent uses is the transcript, and it
	// stayed in the database. No reason to download again.
	if cached != nil && cached.Error != nil && *cached.Error == CodePruned && cached.Kind == domain.KindAudio && cached.Transcript != nil {
		return normalize(*cached), nil
	}
	if cached != nil && cached.Path != "" && fileExists(cached.Path) && isSoftError(cached.Error) {
		if cached.Error == nil {
			wantTranscript := opts.transcribe && cached.Transcript == nil && (cached.Kind == domain.KindAudio || cached.Kind == domain.KindVideo)
			wantFrames := opts.frames && cached.Kind == domain.KindVideo && len(cached.FramePaths) == 0
			if !wantTranscript && !wantFrames {
				return normalize(*cached), nil
			}
		}
		return p.completeCached(ctx, normalize(*cached), opts)
	}

	resolved, ok := p.resolveRaw(messageID)
	if !ok {
		return p.finish(failed(messageID, domain.KindDocument, "", false, CodeRawUnavailable), "failed")
	}
	if resolved.kind == "" {
		return p.finish(failed(messageID, domain.KindDocument, "", resolved.viewOnce,
			CodeUnsupportedMediaType+": "+resolved.contentType), "failed")
	}
	kind := resolved.kind

	dlCtx, cancelDownload := context.WithTimeout(ctx, DownloadTimeout)
	data, dlMime, dlViewOnce, dlErr := p.downloader.Download(dlCtx, messageID)
	cancelDownload()
	if ctx.Err() != nil {
		return domain.MediaArtifact{}, ctx.Err()
	}
	viewOnce := resolved.viewOnce || dlViewOnce
	mime := resolved.mime
	if mime == "" {
		mime = dlMime
	}
	if mime == "" {
		mime = "application/octet-stream"
	}
	if dlErr != nil {
		if isExpiredMediaError(dlErr) {
			p.log.Warn("media expired on the WhatsApp servers", "messageId", messageID)
			return p.finish(failed(messageID, kind, mime, viewOnce, CodeMediaExpired), "expired")
		}
		p.log.Error("failed to download media from WhatsApp", "messageId", messageID, "error", dlErr.Error())
		return p.finish(failed(messageID, kind, mime, viewOnce, CodeDownloadFailed+": "+dlErr.Error()), "failed")
	}

	chatDir := store.ChatMediaDir(p.cfg.MediaDir, resolved.chatJID)
	if err := os.MkdirAll(chatDir, 0o700); err != nil {
		return domain.MediaArtifact{}, fmt.Errorf("create media dir: %w", err)
	}
	paths := store.MediaPathsIn(chatDir, messageID, ExtensionFromMime(mime, kind))
	mediaPath := paths.File
	if err := os.WriteFile(mediaPath, data, 0o600); err != nil {
		return domain.MediaArtifact{}, fmt.Errorf("write media file: %w", err)
	}

	artifact := domain.MediaArtifact{
		MessageID:  messageID,
		Kind:       kind,
		Mime:       mime,
		Path:       mediaPath,
		Bytes:      int64(len(data)),
		DurationMs: resolved.durationMs,
		FramePaths: []string{},
		ViewOnce:   viewOnce,
	}
	var errorParts []string

	switch kind {
	case domain.KindAudio:
		if artifact.DurationMs == nil {
			artifact.DurationMs = ProbeDurationMs(ctx, p.cfg.FFmpegBin, mediaPath)
		}
		if opts.transcribe {
			transcript, terr := p.transcribeAudio(ctx, messageID, mediaPath, paths.Transcript, false)
			artifact.Transcript = transcript
			errorParts = appendErr(errorParts, terr)
		}
	case domain.KindVideo:
		if artifact.DurationMs == nil {
			artifact.DurationMs = ProbeDurationMs(ctx, p.cfg.FFmpegBin, mediaPath)
		}
		if opts.transcribe {
			// A video without an audio track is not an error: the transcript stays nil.
			if HasAudioStream(ctx, p.cfg.FFmpegBin, mediaPath) {
				transcript, terr := p.transcribeAudio(ctx, messageID, mediaPath, paths.Transcript, true)
				artifact.Transcript = transcript
				errorParts = appendErr(errorParts, terr)
			}
		}
		if opts.frames {
			frames, ferr := p.extractFrames(ctx, mediaPath, paths.Frames)
			artifact.FramePaths = frames
			errorParts = appendErr(errorParts, ferr)
		}
	}
	// Image, sticker and document: materialize only.

	if ctx.Err() != nil {
		return domain.MediaArtifact{}, ctx.Err()
	}
	return p.finish(withErrors(artifact, errorParts))
}

// completeCached adds the missing transcript and/or frames to a cached artifact, without
// downloading the original again.
func (p *Processor) completeCached(ctx context.Context, cached domain.MediaArtifact, opts jobOptions) (domain.MediaArtifact, error) {
	paths := store.MediaPathsIn(filepath.Dir(cached.Path), cached.MessageID, "")
	artifact := cached
	artifact.FramePaths = append([]string{}, cached.FramePaths...)
	var errorParts []string

	if opts.transcribe && artifact.Transcript == nil && (cached.Kind == domain.KindAudio || cached.Kind == domain.KindVideo) {
		if cached.Kind == domain.KindVideo {
			if HasAudioStream(ctx, p.cfg.FFmpegBin, cached.Path) {
				transcript, terr := p.transcribeAudio(ctx, cached.MessageID, cached.Path, paths.Transcript, true)
				artifact.Transcript = transcript
				errorParts = appendErr(errorParts, terr)
			}
		} else {
			transcript, terr := p.transcribeAudio(ctx, cached.MessageID, cached.Path, paths.Transcript, false)
			artifact.Transcript = transcript
			errorParts = appendErr(errorParts, terr)
		}
		if artifact.DurationMs == nil {
			artifact.DurationMs = ProbeDurationMs(ctx, p.cfg.FFmpegBin, cached.Path)
		}
	}

	if opts.frames && cached.Kind == domain.KindVideo && len(artifact.FramePaths) == 0 {
		frames, ferr := p.extractFrames(ctx, cached.Path, paths.Frames)
		artifact.FramePaths = frames
		errorParts = appendErr(errorParts, ferr)
	}

	if ctx.Err() != nil {
		return domain.MediaArtifact{}, ctx.Err()
	}
	return p.finish(withErrors(artifact, errorParts))
}

// rawResolution is what the stored raw message says about the media.
type rawResolution struct {
	chatJID     string
	kind        domain.MediaKind
	contentType string
	mime        string
	durationMs  *int64
	viewOnce    bool
}

// resolveRaw reads the persisted raw message (protojson of WebMessageInfo). Old media,
// from before the last restart, stays materializable through this path.
func (p *Processor) resolveRaw(messageID string) (rawResolution, bool) {
	stored, err := p.store.GetMessage(messageID)
	if err != nil || stored == nil {
		return rawResolution{}, false
	}
	raw, err := p.store.GetRawJSON(messageID)
	if err != nil || raw == "" {
		return rawResolution{}, false
	}
	var info waWeb.WebMessageInfo
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal([]byte(raw), &info); err != nil {
		p.log.Warn("invalid persisted raw message", "messageId", messageID, "error", err.Error())
		return rawResolution{}, false
	}
	msg := info.GetMessage()
	if msg == nil {
		return rawResolution{chatJID: stored.ChatJID, contentType: "undefined"}, true
	}
	// View once is detected on the wrapped message, before unwrapping removes the wrapper.
	evt := (&events.Message{RawMessage: msg}).UnwrapRaw()
	res := rawResolution{chatJID: stored.ChatJID, viewOnce: evt.IsViewOnce}
	inner := evt.Message
	var seconds *uint32
	switch {
	case inner.GetImageMessage() != nil:
		res.kind, res.mime = domain.KindImage, inner.GetImageMessage().GetMimetype()
	case inner.GetVideoMessage() != nil:
		res.kind, res.mime, seconds = domain.KindVideo, inner.GetVideoMessage().GetMimetype(), inner.GetVideoMessage().Seconds
	case inner.GetAudioMessage() != nil:
		res.kind, res.mime, seconds = domain.KindAudio, inner.GetAudioMessage().GetMimetype(), inner.GetAudioMessage().Seconds
	case inner.GetDocumentMessage() != nil:
		res.kind, res.mime = domain.KindDocument, inner.GetDocumentMessage().GetMimetype()
	case inner.GetStickerMessage() != nil:
		res.kind, res.mime = domain.KindSticker, inner.GetStickerMessage().GetMimetype()
	default:
		res.contentType = contentTypeName(inner)
	}
	if seconds != nil {
		ms := int64(*seconds) * 1000
		res.durationMs = &ms
	}
	return res, true
}

// contentTypeName is the JSON name of the first content field set in msg, like Baileys'
// getContentType, or "undefined" when there is none.
func contentTypeName(msg *waE2E.Message) string {
	name := "undefined"
	if msg == nil {
		return name
	}
	msg.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		switch fd.JSONName() {
		case "senderKeyDistributionMessage", "messageContextInfo":
			return true
		}
		name = fd.JSONName()
		return false
	})
	return name
}

var whitespaceRun = regexp.MustCompile(`\s+`)

// transcribeAudio converts to WAV 16 kHz mono, transcribes with whisper-cli and writes
// the text to transcriptPath. When audioOptional is true (video) and the audio extraction
// fails, it is not an error.
func (p *Processor) transcribeAudio(ctx context.Context, messageID, sourcePath, transcriptPath string, audioOptional bool) (*string, string) {
	if !fileExists(p.cfg.WhisperModel) {
		p.log.Warn("whisper model missing: run setup (it downloads the model) or point WHISPER_MODEL to a .bin", "model", p.cfg.WhisperModel)
		return nil, CodeWhisperModelMissing + ": " + p.cfg.WhisperModel
	}

	safeID := store.SanitizePathComponent(messageID)
	wavPath := filepath.Join(os.TempDir(), "whats-bridge-"+safeID+"-"+randomSuffix()+".wav")
	defer os.Remove(wavPath)

	if _, err := RunProcess(ctx, p.cfg.FFmpegBin,
		[]string{"-y", "-i", sourcePath, "-vn", "-ar", "16000", "-ac", "1", "-c:a", "pcm_s16le", wavPath},
		FFmpegTimeout); err != nil {
		if audioOptional {
			return nil, ""
		}
		return nil, CodeFFmpegAudioExtractFailed + ": " + err.Error()
	}

	outBase := filepath.Join(os.TempDir(), "whats-bridge-whisper-"+safeID+"-"+randomSuffix())
	txtPath := outBase + ".txt"
	defer os.Remove(txtPath)
	if _, err := RunProcess(ctx, p.cfg.WhisperBin,
		[]string{"-m", p.cfg.WhisperModel, "-f", wavPath, "-l", p.cfg.WhisperLanguage, "-otxt", "-of", outBase, "--no-prints"},
		WhisperTimeout); err != nil {
		return nil, CodeWhisperFailed + ": " + err.Error()
	}
	rawText, err := os.ReadFile(txtPath)
	if err != nil {
		return nil, CodeWhisperFailed + ": " + err.Error()
	}
	transcript := strings.TrimSpace(whitespaceRun.ReplaceAllString(string(rawText), " "))
	if err := os.WriteFile(transcriptPath, []byte(transcript), 0o600); err != nil {
		return nil, CodeWhisperFailed + ": " + err.Error()
	}
	return &transcript, ""
}

// extractFrames extracts up to MaxFrames keyframes, one every 3 s, into
// framesDir/frame-%03d.jpg.
func (p *Processor) extractFrames(ctx context.Context, videoPath, framesDir string) ([]string, string) {
	if err := os.MkdirAll(framesDir, 0o700); err != nil {
		return []string{}, CodeFFmpegFramesFailed + ": " + err.Error()
	}
	if _, err := RunProcess(ctx, p.cfg.FFmpegBin,
		[]string{"-y", "-i", videoPath, "-vf", "fps=1/3", "-frames:v", fmt.Sprint(MaxFrames), "-q:v", "3", filepath.Join(framesDir, "frame-%03d.jpg")},
		FFmpegTimeout); err != nil {
		return []string{}, CodeFFmpegFramesFailed + ": " + err.Error()
	}
	entries, err := os.ReadDir(framesDir)
	if err != nil {
		return []string{}, CodeFFmpegFramesFailed + ": " + err.Error()
	}
	names := []string{}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".jpg") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	if len(names) > MaxFrames {
		names = names[:MaxFrames]
	}
	paths := make([]string, 0, len(names))
	for _, n := range names {
		paths = append(paths, filepath.Join(framesDir, n))
	}
	return paths, ""
}

// finish persists the artifact (errors included) and logs the outcome. When the message left
// while the media was on its way, the files go too.
func (p *Processor) finish(artifact domain.MediaArtifact, state string) (domain.MediaArtifact, error) {
	artifact = normalize(artifact)
	// A known transcript is never lost: when retention deleted the file and the new
	// download fails (MEDIA_EXPIRED, for example), the text that existed stays.
	if artifact.Transcript == nil {
		previous, err := p.store.GetMedia(artifact.MessageID)
		if err != nil {
			return domain.MediaArtifact{}, err
		}
		if previous != nil && previous.Transcript != nil && *previous.Transcript != "" {
			t := *previous.Transcript
			artifact.Transcript = &t
		}
	}
	if err := p.store.SaveMedia(artifact); errors.Is(err, store.ErrMessageGone) {
		if err := store.RemoveMediaFiles(domain.MediaFiles{MessageID: artifact.MessageID, Path: artifact.Path}, p.cfg.MediaDir); err != nil {
			return domain.MediaArtifact{}, err
		}
		return failed(artifact.MessageID, artifact.Kind, artifact.Mime, artifact.ViewOnce, CodeRawUnavailable), nil
	} else if err != nil {
		return domain.MediaArtifact{}, err
	}
	if state == "ready" && artifact.Error == nil {
		p.log.Info("media materialized", "messageId", artifact.MessageID, "kind", string(artifact.Kind))
	} else {
		errText := ""
		if artifact.Error != nil {
			errText = *artifact.Error
		}
		p.log.Warn("media processed with a note", "messageId", artifact.MessageID, "kind", string(artifact.Kind), "state", state, "error", errText)
	}
	return artifact, nil
}

// withErrors sets the artifact error from the collected parts and picks the state.
func withErrors(a domain.MediaArtifact, parts []string) (domain.MediaArtifact, string) {
	if len(parts) == 0 {
		a.Error = nil
		return a, "ready"
	}
	joined := strings.Join(parts, "; ")
	a.Error = &joined
	if isSoftError(a.Error) {
		return a, "ready"
	}
	return a, "failed"
}

func failed(messageID string, kind domain.MediaKind, mime string, viewOnce bool, code string) domain.MediaArtifact {
	return domain.MediaArtifact{
		MessageID:  messageID,
		Kind:       kind,
		Mime:       mime,
		FramePaths: []string{},
		ViewOnce:   viewOnce,
		Error:      &code,
	}
}

func normalize(a domain.MediaArtifact) domain.MediaArtifact {
	if a.FramePaths == nil {
		a.FramePaths = []string{}
	}
	return a
}

func appendErr(parts []string, e string) []string {
	if e == "" {
		return parts
	}
	return append(parts, e)
}

// isSoftError reports whether the stored error is "soft": the media is fine, only an
// extra is missing. No error counts as soft.
func isSoftError(e *string) bool {
	if e == nil {
		return true
	}
	for _, prefix := range softErrorPrefixes {
		if strings.HasPrefix(*e, prefix) {
			return true
		}
	}
	return false
}

// isExpiredMediaError reports whether a download error means the media is gone from the
// WhatsApp servers (404 or 410).
func isExpiredMediaError(err error) bool {
	return errors.Is(err, ErrMediaExpired) ||
		errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith404) ||
		errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith410)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func randomSuffix() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
