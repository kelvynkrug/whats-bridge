package media

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/kelvynkrug/whats-bridge/internal/apperr"
	"github.com/kelvynkrug/whats-bridge/internal/config"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/store"
)

// fakeStore is an in-memory Store.
type fakeStore struct {
	mu       sync.Mutex
	messages map[string]domain.StoredMessage
	raw      map[string]string
	media    map[string]domain.MediaArtifact
	saves    int
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		messages: map[string]domain.StoredMessage{},
		raw:      map[string]string{},
		media:    map[string]domain.MediaArtifact{},
	}
}

func (s *fakeStore) GetMessage(id string) (*domain.StoredMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.messages[id]
	if !ok {
		return nil, nil
	}
	return &m, nil
}

func (s *fakeStore) GetRawJSON(id string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.raw[id], nil
}

func (s *fakeStore) GetMedia(id string) (*domain.MediaArtifact, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.media[id]
	if !ok {
		return nil, nil
	}
	a.FramePaths = append([]string{}, a.FramePaths...)
	return &a, nil
}

func (s *fakeStore) SaveMedia(a domain.MediaArtifact) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.messages[a.MessageID]; !ok {
		return store.ErrMessageGone
	}
	a.FramePaths = append([]string{}, a.FramePaths...)
	s.media[a.MessageID] = a
	s.saves++
	return nil
}

func (s *fakeStore) addMessage(t *testing.T, id, chat string, msg *waE2E.Message) {
	t.Helper()
	info := &waWeb.WebMessageInfo{
		Key:              &waCommon.MessageKey{RemoteJID: proto.String(chat), ID: proto.String(id), FromMe: proto.Bool(false)},
		Message:          msg,
		MessageTimestamp: proto.Uint64(1_700_000_000),
	}
	raw, err := protojson.MarshalOptions{UseEnumNumbers: true}.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.messages[id] = domain.StoredMessage{ID: id, ChatJID: chat, HasMedia: true}
	s.raw[id] = string(raw)
}

// fakeDownloader returns fixed bytes, optionally blocking until release is closed.
type fakeDownloader struct {
	calls   atomic.Int32
	data    []byte
	mime    string
	err     error
	release chan struct{}
}

func (d *fakeDownloader) Download(ctx context.Context, messageID string) ([]byte, string, bool, error) {
	d.calls.Add(1)
	if d.release != nil {
		<-d.release
	}
	if d.err != nil {
		return nil, "", false, d.err
	}
	return d.data, d.mime, false, nil
}

// fakeTools writes fake ffmpeg, ffprobe and whisper-cli scripts into a temp dir. Each
// appends its arguments to <dir>/<name>.log.
type fakeTools struct {
	dir       string
	ffmpeg    string
	whisper   string
	model     string
	frames    int
	hasAudio  bool
	duration  string
	transcrip string
}

func newFakeTools(t *testing.T) *fakeTools {
	t.Helper()
	ft := &fakeTools{dir: t.TempDir(), frames: 3, hasAudio: true, duration: "7.5", transcrip: "  hello \n\n  world  "}
	ft.model = filepath.Join(ft.dir, "model.bin")
	if err := os.WriteFile(ft.model, []byte("model"), 0o600); err != nil {
		t.Fatal(err)
	}
	ft.ffmpeg = filepath.Join(ft.dir, "ffmpeg")
	ft.whisper = filepath.Join(ft.dir, "whisper-cli")
	return ft
}

func (ft *fakeTools) write(t *testing.T) {
	t.Helper()
	ffmpeg := fmt.Sprintf(`#!/bin/sh
echo "$@" >> %[1]q/ffmpeg.log
last=""
for a in "$@"; do last="$a"; done
case "$*" in
  *fps=1/3*)
    dir=$(dirname "$last")
    i=1
    while [ $i -le %[2]d ]; do
      printf jpg > "$dir/$(printf 'frame-%%03d.jpg' $i)"
      i=$((i+1))
    done
    ;;
  *pcm_s16le*) printf wav > "$last" ;;
esac
exit 0
`, ft.dir, ft.frames)
	audio := ""
	if ft.hasAudio {
		audio = "echo 1"
	}
	ffprobe := fmt.Sprintf(`#!/bin/sh
echo "$@" >> %[1]q/ffprobe.log
case "$*" in
  *format=duration*) echo %[2]q ;;
  *stream=index*) %[3]s ;;
esac
exit 0
`, ft.dir, ft.duration, audio)
	whisper := fmt.Sprintf(`#!/bin/sh
echo "$@" >> %[1]q/whisper.log
out=""
prev=""
for a in "$@"; do
  if [ "$prev" = "-of" ]; then out="$a"; fi
  prev="$a"
done
printf %%s %[2]s > "$out.txt"
exit 0
`, ft.dir, shellQuote(ft.transcrip))
	for name, body := range map[string]string{"ffmpeg": ffmpeg, "ffprobe": ffprobe, "whisper-cli": whisper} {
		if err := os.WriteFile(filepath.Join(ft.dir, name), []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (ft *fakeTools) calls(name string) []string {
	b, err := os.ReadFile(filepath.Join(ft.dir, name+".log"))
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func newTestProcessor(t *testing.T, st Store, dl Downloader, ft *fakeTools, concurrency int) (*Processor, *config.Config) {
	t.Helper()
	cfg := &config.Config{
		MediaDir:         filepath.Join(t.TempDir(), "media"),
		MediaConcurrency: concurrency,
		FFmpegBin:        "ffmpeg-not-installed-for-tests",
		WhisperBin:       "whisper-not-installed-for-tests",
		WhisperModel:     filepath.Join(t.TempDir(), "missing.bin"),
		WhisperLanguage:  "pt",
	}
	if ft != nil {
		ft.write(t)
		cfg.FFmpegBin = ft.ffmpeg
		cfg.WhisperBin = ft.whisper
		cfg.WhisperModel = ft.model
	}
	p, err := NewProcessor(cfg, st, dl, nil)
	if err != nil {
		t.Fatal(err)
	}
	return p, cfg
}

var yes = domain.Ptr(true)

func errOf(a domain.MediaArtifact) string {
	if a.Error == nil {
		return ""
	}
	return *a.Error
}

func TestMaterializeImageWritesFileUnderChatDir(t *testing.T) {
	st := newFakeStore()
	st.addMessage(t, "IMG1", "5511999999999@s.whatsapp.net", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Mimetype: proto.String("image/jpeg")}})
	dl := &fakeDownloader{data: []byte("jpegdata")}
	p, cfg := newTestProcessor(t, st, dl, nil, 2)

	a, err := p.Materialize(context.Background(), "IMG1", MaterializeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(cfg.MediaDir, "5511999999999_s.whatsapp.net", "IMG1.jpg")
	if a.Path != want || a.Kind != domain.KindImage || a.Mime != "image/jpeg" || a.Bytes != 8 || a.Error != nil {
		t.Fatalf("artifact = %+v", a)
	}
	if a.FramePaths == nil {
		t.Fatal("FramePaths must never be nil")
	}
	if b, _ := os.ReadFile(want); string(b) != "jpegdata" {
		t.Fatalf("file content = %q", b)
	}
}

func TestMaterializeCacheHitDoesNotDownloadAgain(t *testing.T) {
	st := newFakeStore()
	st.addMessage(t, "IMG1", "chat@s.whatsapp.net", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Mimetype: proto.String("image/png")}})
	dl := &fakeDownloader{data: []byte("png")}
	p, _ := newTestProcessor(t, st, dl, nil, 2)
	first, err := p.Materialize(context.Background(), "IMG1", MaterializeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := p.Materialize(context.Background(), "IMG1", MaterializeOptions{Transcribe: yes, Frames: yes})
	if err != nil {
		t.Fatal(err)
	}
	if dl.calls.Load() != 1 {
		t.Fatalf("downloads = %d, want 1", dl.calls.Load())
	}
	if second.Path != first.Path || st.saves != 1 {
		t.Fatalf("second = %+v, saves = %d", second, st.saves)
	}
}

func TestMaterializeCachedFileMissingDownloadsAgain(t *testing.T) {
	st := newFakeStore()
	st.addMessage(t, "IMG1", "chat@s.whatsapp.net", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Mimetype: proto.String("image/png")}})
	dl := &fakeDownloader{data: []byte("png")}
	p, _ := newTestProcessor(t, st, dl, nil, 2)
	first, _ := p.Materialize(context.Background(), "IMG1", MaterializeOptions{})
	if err := os.Remove(first.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Materialize(context.Background(), "IMG1", MaterializeOptions{}); err != nil {
		t.Fatal(err)
	}
	if dl.calls.Load() != 2 {
		t.Fatalf("downloads = %d, want 2", dl.calls.Load())
	}
}

func TestMaterializeConcurrentCallsShareOneJobAndOneSlot(t *testing.T) {
	st := newFakeStore()
	st.addMessage(t, "IMG1", "chat@s.whatsapp.net", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Mimetype: proto.String("image/jpeg")}})
	dl := &fakeDownloader{data: []byte("x"), release: make(chan struct{})}
	p, _ := newTestProcessor(t, st, dl, nil, 4)

	const n = 10
	results := make([]domain.MediaArtifact, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { results[i], errs[i] = p.Materialize(context.Background(), "IMG1", MaterializeOptions{}) })
	}
	waitFor(t, func() bool { return dl.calls.Load() == 1 })
	time.Sleep(20 * time.Millisecond)
	if s := p.QueueStats(); s.Running != 1 || s.Queued != 0 || s.Max != 4 {
		t.Fatalf("stats while running = %+v", s)
	}
	close(dl.release)
	wg.Wait()
	if dl.calls.Load() != 1 {
		t.Fatalf("downloads = %d, want 1", dl.calls.Load())
	}
	for i := range n {
		if errs[i] != nil || results[i].Path != results[0].Path {
			t.Fatalf("result %d = %+v, %v", i, results[i], errs[i])
		}
	}
	if s := p.QueueStats(); s.Running != 0 || s.Queued != 0 {
		t.Fatalf("stats after = %+v", s)
	}
}

func TestMaterializeDifferentMessagesQueueFIFO(t *testing.T) {
	st := newFakeStore()
	for i := range 3 {
		st.addMessage(t, fmt.Sprintf("M%d", i), "chat@s.whatsapp.net", &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{Mimetype: proto.String("application/pdf")}})
	}
	dl := &fakeDownloader{data: []byte("pdf"), release: make(chan struct{})}
	p, _ := newTestProcessor(t, st, dl, nil, 1)
	var wg sync.WaitGroup
	for i := range 3 {
		wg.Go(func() { _, _ = p.Materialize(context.Background(), fmt.Sprintf("M%d", i), MaterializeOptions{}) })
	}
	waitFor(t, func() bool { s := p.QueueStats(); return s.Running == 1 && s.Queued == 2 })
	close(dl.release)
	wg.Wait()
	if dl.calls.Load() != 3 {
		t.Fatalf("downloads = %d", dl.calls.Load())
	}
}

func TestMaterializeCallerCancelDoesNotStopJob(t *testing.T) {
	st := newFakeStore()
	st.addMessage(t, "IMG1", "chat@s.whatsapp.net", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}})
	dl := &fakeDownloader{data: []byte("x"), release: make(chan struct{})}
	p, _ := newTestProcessor(t, st, dl, nil, 1)
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { _, err := p.Materialize(ctx, "IMG1", MaterializeOptions{}); errc <- err }()
	waitFor(t, func() bool { return dl.calls.Load() == 1 })
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	close(dl.release)
	waitFor(t, func() bool { a, _ := st.GetMedia("IMG1"); return a != nil })
}

func TestMaterializePrunedAudioWithTranscriptReturnsFromCache(t *testing.T) {
	st := newFakeStore()
	st.addMessage(t, "AUD1", "chat@s.whatsapp.net", &waE2E.Message{AudioMessage: &waE2E.AudioMessage{}})
	pruned := CodePruned
	st.media["AUD1"] = domain.MediaArtifact{MessageID: "AUD1", Kind: domain.KindAudio, Transcript: domain.Ptr("old text"), Error: &pruned}
	dl := &fakeDownloader{data: []byte("x")}
	p, _ := newTestProcessor(t, st, dl, nil, 1)
	a, err := p.Materialize(context.Background(), "AUD1", MaterializeOptions{Transcribe: yes})
	if err != nil {
		t.Fatal(err)
	}
	if dl.calls.Load() != 0 || a.Transcript == nil || *a.Transcript != "old text" || errOf(a) != CodePruned {
		t.Fatalf("artifact = %+v, downloads = %d", a, dl.calls.Load())
	}
	if a.FramePaths == nil {
		t.Fatal("FramePaths must never be nil")
	}
}

func TestMaterializeExpiredKeepsKnownTranscript(t *testing.T) {
	st := newFakeStore()
	st.addMessage(t, "VID1", "chat@s.whatsapp.net", &waE2E.Message{VideoMessage: &waE2E.VideoMessage{Mimetype: proto.String("video/mp4")}})
	pruned := CodePruned
	st.media["VID1"] = domain.MediaArtifact{MessageID: "VID1", Kind: domain.KindVideo, Transcript: domain.Ptr("spoken words"), Error: &pruned}
	for _, dlErr := range []error{whatsmeow.ErrMediaDownloadFailedWith410, whatsmeow.ErrMediaDownloadFailedWith404, fmt.Errorf("wrapped: %w", ErrMediaExpired)} {
		dl := &fakeDownloader{err: dlErr}
		p, _ := newTestProcessor(t, st, dl, nil, 1)
		a, err := p.Materialize(context.Background(), "VID1", MaterializeOptions{Transcribe: yes})
		if err != nil {
			t.Fatal(err)
		}
		if errOf(a) != CodeMediaExpired || a.Transcript == nil || *a.Transcript != "spoken words" || a.Kind != domain.KindVideo || a.Mime != "video/mp4" {
			t.Fatalf("artifact = %+v", a)
		}
		if saved, _ := st.GetMedia("VID1"); saved.Transcript == nil || *saved.Transcript != "spoken words" {
			t.Fatalf("saved transcript lost: %+v", saved)
		}
	}
}

func TestMaterializeDownloadFailed(t *testing.T) {
	st := newFakeStore()
	st.addMessage(t, "DOC1", "chat@s.whatsapp.net", &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{}})
	p, _ := newTestProcessor(t, st, &fakeDownloader{err: errors.New("socket closed")}, nil, 1)
	a, err := p.Materialize(context.Background(), "DOC1", MaterializeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if errOf(a) != "DOWNLOAD_FAILED: socket closed" || a.Mime != "application/octet-stream" || a.Path != "" {
		t.Fatalf("artifact = %+v", a)
	}
}

func TestMaterializeForgottenMessageLeavesNoFile(t *testing.T) {
	st := newFakeStore()
	st.addMessage(t, "AUD1", "chat@s.whatsapp.net", &waE2E.Message{AudioMessage: &waE2E.AudioMessage{Mimetype: proto.String("audio/ogg")}})
	dl := &fakeDownloader{data: []byte("x"), release: make(chan struct{})}
	p, cfg := newTestProcessor(t, st, dl, newFakeTools(t), 1)

	got := make(chan domain.MediaArtifact, 1)
	go func() {
		a, err := p.Materialize(context.Background(), "AUD1", MaterializeOptions{Transcribe: yes})
		if err != nil {
			t.Error(err)
		}
		got <- a
	}()
	for dl.calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	st.mu.Lock()
	delete(st.messages, "AUD1")
	st.mu.Unlock()
	close(dl.release)

	if a := <-got; errOf(a) != CodeRawUnavailable || a.Path != "" || a.Transcript != nil {
		t.Errorf("artifact = %+v", a)
	}
	if left, err := os.ReadDir(store.ChatMediaDir(cfg.MediaDir, "chat@s.whatsapp.net")); err != nil || len(left) != 0 {
		t.Errorf("files left: %v %v", left, err)
	}
	if len(st.media) != 0 {
		t.Errorf("media stored: %+v", st.media)
	}
}

func TestMaterializeRawUnavailableAndUnsupported(t *testing.T) {
	st := newFakeStore()
	st.addMessage(t, "TXT1", "chat@s.whatsapp.net", &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("hi")}})
	st.messages["BAD"] = domain.StoredMessage{ID: "BAD", ChatJID: "chat@s.whatsapp.net"}
	st.raw["BAD"] = "{not json"
	dl := &fakeDownloader{data: []byte("x")}
	p, _ := newTestProcessor(t, st, dl, nil, 1)

	for _, id := range []string{"MISSING", "BAD"} {
		a, err := p.Materialize(context.Background(), id, MaterializeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if errOf(a) != CodeRawUnavailable || a.Kind != domain.KindDocument {
			t.Fatalf("%s: artifact = %+v", id, a)
		}
	}
	a, err := p.Materialize(context.Background(), "TXT1", MaterializeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if errOf(a) != "UNSUPPORTED_MEDIA_TYPE: extendedTextMessage" {
		t.Fatalf("artifact = %+v", a)
	}
	if dl.calls.Load() != 0 {
		t.Fatalf("downloads = %d", dl.calls.Load())
	}
}

func TestMaterializeDetectsViewOnceWrapper(t *testing.T) {
	st := newFakeStore()
	inner := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Mimetype: proto.String("image/jpeg")}}
	st.addMessage(t, "VO1", "chat@s.whatsapp.net", &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: inner}})
	p, _ := newTestProcessor(t, st, &fakeDownloader{data: []byte("x")}, nil, 1)
	a, err := p.Materialize(context.Background(), "VO1", MaterializeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !a.ViewOnce || a.Kind != domain.KindImage {
		t.Fatalf("artifact = %+v", a)
	}
}

func TestMaterializeAudioTranscribes(t *testing.T) {
	st := newFakeStore()
	st.addMessage(t, "AUD1", "chat@s.whatsapp.net", &waE2E.Message{AudioMessage: &waE2E.AudioMessage{Mimetype: proto.String("audio/ogg; codecs=opus"), Seconds: proto.Uint32(4), PTT: proto.Bool(true)}})
	ft := newFakeTools(t)
	p, cfg := newTestProcessor(t, st, &fakeDownloader{data: []byte("ogg")}, ft, 1)
	a, err := p.Materialize(context.Background(), "AUD1", MaterializeOptions{Transcribe: yes})
	if err != nil {
		t.Fatal(err)
	}
	if a.Error != nil || a.Transcript == nil || *a.Transcript != "hello world" || a.DurationMs == nil || *a.DurationMs != 4000 {
		t.Fatalf("artifact = %+v", a)
	}
	if !strings.HasSuffix(a.Path, "AUD1.ogg") {
		t.Fatalf("path = %s", a.Path)
	}
	txt, err := os.ReadFile(filepath.Join(cfg.MediaDir, "chat_s.whatsapp.net", "AUD1.transcript.txt"))
	if err != nil || string(txt) != "hello world" {
		t.Fatalf("transcript file = %q, %v", txt, err)
	}
	ff := ft.calls("ffmpeg")
	if len(ff) != 1 || !strings.Contains(ff[0], "-vn -ar 16000 -ac 1 -c:a pcm_s16le") {
		t.Fatalf("ffmpeg calls = %v", ff)
	}
	wh := ft.calls("whisper")
	if len(wh) != 1 || !strings.Contains(wh[0], "-m "+ft.model) || !strings.Contains(wh[0], "-l pt -otxt -of") || !strings.HasSuffix(wh[0], "--no-prints") {
		t.Fatalf("whisper calls = %v", wh)
	}
	if ft.calls("ffprobe") != nil {
		t.Fatal("ffprobe must not run when the message has seconds")
	}
}

func TestMaterializeWhisperModelMissingIsSoft(t *testing.T) {
	st := newFakeStore()
	st.addMessage(t, "AUD1", "chat@s.whatsapp.net", &waE2E.Message{AudioMessage: &waE2E.AudioMessage{Mimetype: proto.String("audio/mpeg")}})
	ft := newFakeTools(t)
	p, cfg := newTestProcessor(t, st, &fakeDownloader{data: []byte("mp3")}, ft, 1)
	cfg.WhisperModel = filepath.Join(t.TempDir(), "nope.bin")
	a, err := p.Materialize(context.Background(), "AUD1", MaterializeOptions{Transcribe: yes})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(errOf(a), CodeWhisperModelMissing+": ") || a.Path == "" || a.DurationMs == nil || *a.DurationMs != 7500 {
		t.Fatalf("artifact = %+v", a)
	}
	// A soft error with the file on disk is a cache hit that retries the extra.
	cfg.WhisperModel = ft.model
	b, err := p.Materialize(context.Background(), "AUD1", MaterializeOptions{Transcribe: yes})
	if err != nil {
		t.Fatal(err)
	}
	if b.Error != nil || b.Transcript == nil || *b.Transcript != "hello world" {
		t.Fatalf("retry artifact = %+v", b)
	}
}

func TestMaterializeCachedAudioCompletesTranscriptWithoutDownload(t *testing.T) {
	st := newFakeStore()
	st.addMessage(t, "AUD1", "chat@s.whatsapp.net", &waE2E.Message{AudioMessage: &waE2E.AudioMessage{Mimetype: proto.String("audio/ogg"), Seconds: proto.Uint32(2)}})
	ft := newFakeTools(t)
	dl := &fakeDownloader{data: []byte("ogg")}
	p, _ := newTestProcessor(t, st, dl, ft, 1)
	if _, err := p.Materialize(context.Background(), "AUD1", MaterializeOptions{}); err != nil {
		t.Fatal(err)
	}
	a, err := p.Materialize(context.Background(), "AUD1", MaterializeOptions{Transcribe: yes})
	if err != nil {
		t.Fatal(err)
	}
	if dl.calls.Load() != 1 || a.Transcript == nil || *a.Transcript != "hello world" {
		t.Fatalf("artifact = %+v, downloads = %d", a, dl.calls.Load())
	}
}

func TestMaterializeVideoFramesCapped(t *testing.T) {
	st := newFakeStore()
	st.addMessage(t, "VID1", "chat@s.whatsapp.net", &waE2E.Message{VideoMessage: &waE2E.VideoMessage{Mimetype: proto.String("video/mp4"), Seconds: proto.Uint32(90)}})
	ft := newFakeTools(t)
	ft.frames = 20
	p, cfg := newTestProcessor(t, st, &fakeDownloader{data: []byte("mp4")}, ft, 1)
	a, err := p.Materialize(context.Background(), "VID1", MaterializeOptions{Transcribe: yes, Frames: yes})
	if err != nil {
		t.Fatal(err)
	}
	if a.Error != nil || len(a.FramePaths) != MaxFrames || a.Transcript == nil || *a.Transcript != "hello world" {
		t.Fatalf("artifact = %+v", a)
	}
	framesDir := filepath.Join(cfg.MediaDir, "chat_s.whatsapp.net", "VID1.frames")
	if a.FramePaths[0] != filepath.Join(framesDir, "frame-001.jpg") || a.FramePaths[11] != filepath.Join(framesDir, "frame-012.jpg") {
		t.Fatalf("frames = %v", a.FramePaths)
	}
	var framesCall string
	for _, c := range ft.calls("ffmpeg") {
		if strings.Contains(c, "fps=1/3") {
			framesCall = c
		}
	}
	if !strings.Contains(framesCall, "-vf fps=1/3 -frames:v 12 -q:v 3") {
		t.Fatalf("frames call = %q", framesCall)
	}
}

func TestMaterializeVideoWithoutAudioHasNoTranscriptAndNoError(t *testing.T) {
	st := newFakeStore()
	st.addMessage(t, "VID1", "chat@s.whatsapp.net", &waE2E.Message{VideoMessage: &waE2E.VideoMessage{Mimetype: proto.String("video/mp4")}})
	ft := newFakeTools(t)
	ft.hasAudio = false
	p, _ := newTestProcessor(t, st, &fakeDownloader{data: []byte("mp4")}, ft, 1)
	a, err := p.Materialize(context.Background(), "VID1", MaterializeOptions{Transcribe: yes})
	if err != nil {
		t.Fatal(err)
	}
	if a.Error != nil || a.Transcript != nil || a.DurationMs == nil || *a.DurationMs != 7500 || ft.calls("whisper") != nil {
		t.Fatalf("artifact = %+v", a)
	}
}

func TestMaterializeSanitizesPathComponents(t *testing.T) {
	st := newFakeStore()
	st.addMessage(t, "../../evil", "../..", &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{Mimetype: proto.String("application/pdf")}})
	p, cfg := newTestProcessor(t, st, &fakeDownloader{data: []byte("pdf")}, nil, 1)
	a, err := p.Materialize(context.Background(), "../../evil", MaterializeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(cfg.MediaDir, a.Path)
	if err != nil || strings.Split(rel, string(filepath.Separator))[0] == ".." || strings.Count(rel, string(filepath.Separator)) != 1 {
		t.Fatalf("path %q escapes %q", a.Path, cfg.MediaDir)
	}
	if a.Path != filepath.Join(cfg.MediaDir, ".._..", ".._.._evil.pdf") {
		t.Fatalf("path = %s", a.Path)
	}
}

func TestExtensionFromMime(t *testing.T) {
	cases := []struct {
		mime string
		kind domain.MediaKind
		want string
	}{
		{"image/jpeg", domain.KindImage, "jpg"},
		{"audio/ogg; codecs=opus", domain.KindAudio, "ogg"},
		{"AUDIO/MPEG", domain.KindAudio, "mp3"},
		{"application/vnd.openxmlformats-officedocument.wordprocessingml.document", domain.KindDocument, "docx"},
		{"application/x-weird", domain.KindDocument, "bin"},
		{"", domain.KindSticker, "webp"},
		{"video/quicktime", domain.KindVideo, "mp4"},
	}
	for _, c := range cases {
		if got := ExtensionFromMime(c.mime, c.kind); got != c.want {
			t.Errorf("ExtensionFromMime(%q, %s) = %q, want %q", c.mime, c.kind, got, c.want)
		}
	}
}

func TestFFprobeBin(t *testing.T) {
	cases := map[string]string{
		"ffmpeg":                   "ffprobe",
		"/opt/homebrew/bin/ffmpeg": "/opt/homebrew/bin/ffprobe",
		"/usr/local/bin/FFmpeg-7":  "/usr/local/bin/ffprobe-7",
		"/tmp/x/my-ffmpeg-ffmpeg":  "/tmp/x/my-ffprobe-ffmpeg",
	}
	for in, want := range cases {
		if got := FFprobeBin(in); got != want {
			t.Errorf("FFprobeBin(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRunProcessTimeoutAndStderr(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "tool")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho bad things >&2\nexit 3\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := RunProcess(context.Background(), script, nil, time.Second); err == nil || !strings.Contains(err.Error(), "bad things") {
		t.Fatalf("err = %v", err)
	}
	slow := filepath.Join(dir, "slow")
	if err := os.WriteFile(slow, []byte("#!/bin/sh\nexec sleep 5\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := RunProcess(context.Background(), slow, nil, 100*time.Millisecond); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("timeout did not kill the process")
	}
}

// ctxDownloader blocks until its ctx ends and records the deadline it got.
type ctxDownloader struct {
	calls       atomic.Int32
	hadDeadline atomic.Bool
}

func (d *ctxDownloader) Download(ctx context.Context, _ string) ([]byte, string, bool, error) {
	d.calls.Add(1)
	if dl, ok := ctx.Deadline(); ok && time.Until(dl) <= DownloadTimeout {
		d.hadDeadline.Store(true)
	}
	<-ctx.Done()
	return nil, "", false, ctx.Err()
}

func isShuttingDown(err error) bool {
	e, ok := apperr.As(err)
	return ok && e.Code == "SHUTTING_DOWN"
}

func TestMaterializeDownloadHasDeadline(t *testing.T) {
	st := newFakeStore()
	st.addMessage(t, "IMG1", "chat@s.whatsapp.net", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}})
	dl := &ctxDownloader{}
	p, _ := newTestProcessor(t, st, dl, nil, 1)
	go func() { _, _ = p.Materialize(context.Background(), "IMG1", MaterializeOptions{}) }()
	waitFor(t, func() bool { return dl.calls.Load() == 1 })
	if !dl.hadDeadline.Load() {
		t.Fatal("download runs without a deadline")
	}
	if err := p.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestCloseCancelsRunningAndQueuedJobs(t *testing.T) {
	st := newFakeStore()
	st.addMessage(t, "IMG1", "chat@s.whatsapp.net", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}})
	st.addMessage(t, "IMG2", "chat@s.whatsapp.net", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}})
	dl := &ctxDownloader{}
	p, _ := newTestProcessor(t, st, dl, nil, 1)

	errc := make(chan error, 2)
	for _, id := range []string{"IMG1", "IMG2"} {
		go func() { _, err := p.Materialize(context.Background(), id, MaterializeOptions{}); errc <- err }()
	}
	waitFor(t, func() bool { return dl.calls.Load() == 1 && p.QueueStats().Queued == 1 })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	for range 2 {
		if err := <-errc; !isShuttingDown(err) {
			t.Fatalf("err = %v, want SHUTTING_DOWN", err)
		}
	}
	if st.saves != 0 {
		t.Fatalf("a cancelled job was saved as a failure (%d saves)", st.saves)
	}
	if _, err := p.Materialize(context.Background(), "IMG1", MaterializeOptions{}); !isShuttingDown(err) {
		t.Fatalf("after Close: err = %v", err)
	}
}

func TestCloseIsBoundedByCallerContext(t *testing.T) {
	st := newFakeStore()
	st.addMessage(t, "IMG1", "chat@s.whatsapp.net", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}})
	dl := &fakeDownloader{data: []byte("x"), release: make(chan struct{})}
	p, _ := newTestProcessor(t, st, dl, nil, 1)
	go func() { _, _ = p.Materialize(context.Background(), "IMG1", MaterializeOptions{}) }()
	waitFor(t, func() bool { return dl.calls.Load() == 1 })

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := p.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close with a stuck job: %v", err)
	}
	close(dl.release)
	if err := p.Close(context.Background()); err != nil {
		t.Fatalf("Close after the job ended: %v", err)
	}
}

func TestCloseKillsWhisper(t *testing.T) {
	st := newFakeStore()
	st.addMessage(t, "AUD1", "chat@s.whatsapp.net", &waE2E.Message{AudioMessage: &waE2E.AudioMessage{Mimetype: proto.String("audio/ogg")}})
	ft := newFakeTools(t)
	p, _ := newTestProcessor(t, st, &fakeDownloader{data: []byte("ogg")}, ft, 1)
	slow := fmt.Sprintf("#!/bin/sh\necho \"$@\" >> %q/whisper.log\nexec sleep 60\n", ft.dir)
	if err := os.WriteFile(ft.whisper, []byte(slow), 0o700); err != nil {
		t.Fatal(err)
	}

	errc := make(chan error, 1)
	go func() {
		_, err := p.Materialize(context.Background(), "AUD1", MaterializeOptions{Transcribe: yes})
		errc <- err
	}()
	waitFor(t, func() bool { return ft.calls("whisper") != nil })

	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := p.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("whisper was not killed: Close took %s", took)
	}
	if err := <-errc; !isShuttingDown(err) {
		t.Fatalf("err = %v", err)
	}
}
