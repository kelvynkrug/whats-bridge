package outbound

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/media"
)

type fakeUploader struct {
	mu    sync.Mutex
	types []whatsmeow.MediaType
	data  [][]byte
	err   error
}

func (u *fakeUploader) Upload(_ context.Context, data []byte, mediaType whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.err != nil {
		return whatsmeow.UploadResponse{}, u.err
	}
	u.types = append(u.types, mediaType)
	u.data = append(u.data, data)
	return whatsmeow.UploadResponse{
		URL:           "https://mmg.whatsapp.net/x",
		DirectPath:    "/v/t62/x",
		MediaKey:      []byte("key"),
		FileEncSHA256: []byte("enc"),
		FileSHA256:    []byte("sha"),
		FileLength:    uint64(len(data)),
	}, nil
}

func writeFile(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestGuessMimeAndPTT(t *testing.T) {
	cases := map[string]string{
		"a.JPG": "image/jpeg", "a.jpeg": "image/jpeg", "a.png": "image/png", "a.webp": "image/webp", "a.gif": "image/gif",
		"a.mp4": "video/mp4", "a.mov": "video/quicktime", "a.mkv": "video/x-matroska",
		"a.ogg": "audio/ogg; codecs=opus", "a.opus": "audio/ogg; codecs=opus", "a.mp3": "audio/mpeg",
		"a.m4a": "audio/mp4", "a.wav": "audio/wav", "a.pdf": "application/pdf",
		"a.docx": "application/octet-stream", "noext": "application/octet-stream",
	}
	for in, want := range cases {
		if got := GuessMime(in); got != want {
			t.Errorf("GuessMime(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]bool{"v.ogg": true, "v.OPUS": true, "v.mp3": false, "v.m4a": false, "v.wav": false} {
		if IsPTT(in) != want {
			t.Errorf("IsPTT(%q) != %v", in, want)
		}
	}
}

func TestBuildDocumentFillsUploadFieldsCaptionQuoteAndMentions(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "relatorio final.docx", []byte("docx-bytes"))
	up := &fakeUploader{}
	b := NewBuilder("ffmpeg-not-installed-for-tests", up)
	quoted := &waE2E.ContextInfo{StanzaID: proto.String("Q1"), Participant: proto.String("p@s.whatsapp.net")}
	m, err := b.Build(context.Background(), path, Options{Caption: "segue", Quoted: quoted, Mentions: []string{"5511@s.whatsapp.net"}})
	if err != nil {
		t.Fatal(err)
	}
	doc := m.Message.GetDocumentMessage()
	if doc == nil || m.Type != domain.TypeDocument || m.MediaType != whatsmeow.MediaDocument {
		t.Fatalf("media = %+v", m)
	}
	if doc.GetFileName() != "relatorio final.docx" || doc.GetMimetype() != "application/octet-stream" || doc.GetCaption() != "segue" {
		t.Fatalf("doc = %v", doc)
	}
	if doc.GetURL() != "https://mmg.whatsapp.net/x" || doc.GetDirectPath() != "/v/t62/x" || string(doc.GetMediaKey()) != "key" ||
		string(doc.GetFileEncSHA256()) != "enc" || string(doc.GetFileSHA256()) != "sha" || doc.GetFileLength() != 10 || doc.GetMediaKeyTimestamp() == 0 {
		t.Fatalf("upload fields = %v", doc)
	}
	ci := doc.GetContextInfo()
	if ci.GetStanzaID() != "Q1" || ci.GetParticipant() != "p@s.whatsapp.net" || len(ci.GetMentionedJID()) != 1 {
		t.Fatalf("context = %v", ci)
	}
	if len(quoted.GetMentionedJID()) != 0 {
		t.Fatal("quoted context must not be modified")
	}
	if !bytes.Equal(m.Data, []byte("docx-bytes")) || !bytes.Equal(up.data[0], m.Data) {
		t.Fatal("uploaded bytes differ from the file")
	}
}

func TestBuildWithoutFFmpegStillBuilds(t *testing.T) {
	dir := t.TempDir()
	up := &fakeUploader{}
	b := NewBuilder("ffmpeg-not-installed-for-tests", up)
	img, err := b.Build(context.Background(), writeFile(t, dir, "a.png", []byte("png")), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if im := img.Message.GetImageMessage(); im == nil || im.JPEGThumbnail != nil || im.Width != nil || im.Caption != nil || im.ContextInfo != nil {
		t.Fatalf("image = %v", img.Message)
	}
	aud, err := b.Build(context.Background(), writeFile(t, dir, "v.opus", []byte("ogg")), Options{Caption: "ignored", Mentions: []string{"x@s.whatsapp.net"}})
	if err != nil {
		t.Fatal(err)
	}
	am := aud.Message.GetAudioMessage()
	if am == nil || !am.GetPTT() || !aud.PTT || am.Seconds != nil || am.Waveform != nil || am.GetMimetype() != "audio/ogg; codecs=opus" {
		t.Fatalf("audio = %v", aud.Message)
	}
	if len(am.GetContextInfo().GetMentionedJID()) != 1 {
		t.Fatal("audio must keep mentions")
	}
	mp3, err := b.Build(context.Background(), writeFile(t, dir, "song.mp3", []byte("mp3")), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if mp3.Message.GetAudioMessage().GetPTT() || mp3.PTT {
		t.Fatal("mp3 is not a voice note")
	}
	want := []whatsmeow.MediaType{whatsmeow.MediaImage, whatsmeow.MediaAudio, whatsmeow.MediaAudio}
	for i := range want {
		if up.types[i] != want[i] {
			t.Fatalf("upload types = %v", up.types)
		}
	}
}

func TestBuildErrors(t *testing.T) {
	b := NewBuilder("ffmpeg", &fakeUploader{})
	if _, err := b.Build(context.Background(), filepath.Join(t.TempDir(), "missing.pdf"), Options{}); err == nil {
		t.Fatal("expected error for missing file")
	}
	boom := errors.New("boom")
	b = NewBuilder("ffmpeg", &fakeUploader{err: boom})
	if _, err := b.Build(context.Background(), writeFile(t, t.TempDir(), "a.pdf", []byte("x")), Options{}); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
}

func TestBuildRefusesLargeAndNonRegularFiles(t *testing.T) {
	up := &fakeUploader{}
	b := NewBuilder("ffmpeg", up)
	big := filepath.Join(t.TempDir(), "big.pdf")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(MaxSendBytes + 1); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if _, err := b.Build(context.Background(), big, Options{}); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("err = %v", err)
	}
	if _, err := b.Build(context.Background(), t.TempDir(), Options{}); err == nil {
		t.Fatal("expected error for a directory")
	}
	if len(up.data) != 0 {
		t.Fatal("nothing is uploaded")
	}
}

func pcm(samples []int16) []byte {
	out := make([]byte, len(samples)*2)
	for i, s := range samples {
		binary.LittleEndian.PutUint16(out[i*2:], uint16(s))
	}
	return out
}

func TestWaveform(t *testing.T) {
	if Waveform(pcm(make([]int16, 10))) != nil {
		t.Fatal("too short must be nil")
	}
	silence := Waveform(pcm(make([]int16, 640)))
	if len(silence) != WaveformSamples || bytes.Count(silence, []byte{0}) != WaveformSamples {
		t.Fatalf("silence = %v", silence)
	}
	samples := make([]int16, 640)
	for i := range samples {
		block := i / 10
		v := int16(block * 500)
		if i%2 == 1 {
			v = -v
		}
		samples[i] = v
	}
	w := Waveform(pcm(samples))
	if len(w) != WaveformSamples || w[0] != 0 || w[63] != 100 || w[31] >= w[32] {
		t.Fatalf("waveform = %v", w)
	}
	for _, v := range w {
		if v > 100 {
			t.Fatalf("bar over 100: %v", w)
		}
	}
}

func requireFFmpeg(t *testing.T) string {
	t.Helper()
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := exec.LookPath(media.FFprobeBin(ff)); err != nil {
		t.Skip("ffprobe not installed")
	}
	return ff
}

func generate(t *testing.T, ff string, args ...string) {
	t.Helper()
	if out, err := exec.Command(ff, append([]string{"-v", "error", "-y"}, args...)...).CombinedOutput(); err != nil {
		t.Skipf("ffmpeg could not generate fixture: %v: %s", err, out)
	}
}

func isJPEG(b []byte) bool { return len(b) > 3 && b[0] == 0xFF && b[1] == 0xD8 }

func TestBuildWithRealFFmpeg(t *testing.T) {
	ff := requireFFmpeg(t)
	dir := t.TempDir()
	png := filepath.Join(dir, "img.png")
	generate(t, ff, "-f", "lavfi", "-i", "color=c=red:s=320x240", "-frames:v", "1", png)
	mp4 := filepath.Join(dir, "clip.mp4")
	generate(t, ff, "-f", "lavfi", "-i", "testsrc=size=160x120:rate=10", "-f", "lavfi", "-i", "sine=frequency=440",
		"-t", "3", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", mp4)
	ogg := filepath.Join(dir, "voice.ogg")
	generate(t, ff, "-f", "lavfi", "-i", "sine=frequency=300:duration=2", "-c:a", "libopus", ogg)

	b := NewBuilder(ff, &fakeUploader{})
	ctx := context.Background()

	img, err := b.Build(ctx, png, Options{Caption: "foto"})
	if err != nil {
		t.Fatal(err)
	}
	im := img.Message.GetImageMessage()
	if !isJPEG(im.GetJPEGThumbnail()) || im.GetWidth() != 320 || im.GetHeight() != 240 || im.GetCaption() != "foto" {
		t.Fatalf("image: w=%d h=%d thumb=%d caption=%q", im.GetWidth(), im.GetHeight(), len(im.GetJPEGThumbnail()), im.GetCaption())
	}

	vid, err := b.Build(ctx, mp4, Options{})
	if err != nil {
		t.Fatal(err)
	}
	vm := vid.Message.GetVideoMessage()
	if !isJPEG(vm.GetJPEGThumbnail()) || vm.GetSeconds() != 3 || vm.GetWidth() != 160 || vm.GetHeight() != 120 {
		t.Fatalf("video: seconds=%d w=%d h=%d thumb=%d", vm.GetSeconds(), vm.GetWidth(), vm.GetHeight(), len(vm.GetJPEGThumbnail()))
	}
	if !media.HasAudioStream(ctx, ff, mp4) {
		t.Fatal("clip has an audio track")
	}
	if media.HasAudioStream(ctx, ff, png) {
		t.Fatal("png has no audio track")
	}

	aud, err := b.Build(ctx, ogg, Options{})
	if err != nil {
		t.Fatal(err)
	}
	am := aud.Message.GetAudioMessage()
	if !am.GetPTT() || am.GetSeconds() != 2 || len(am.GetWaveform()) != WaveformSamples {
		t.Fatalf("audio: ptt=%v seconds=%d waveform=%d", am.GetPTT(), am.GetSeconds(), len(am.GetWaveform()))
	}
	if bytes.IndexByte(am.GetWaveform(), 100) < 0 {
		t.Fatalf("waveform has no peak at 100: %v", am.GetWaveform())
	}
}
