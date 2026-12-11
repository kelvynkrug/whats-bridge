// Package outbound builds outgoing media messages: it reads a local file, detects its
// kind from the extension, uploads it and fills the media fields (thumbnail, dimensions,
// duration, waveform) the way the WhatsApp apps expect. It does not send anything; the
// send gate hands the message to the WhatsApp client.
package outbound

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/media"
)

// ThumbnailWidth is the width of the inline JPEG thumbnail of images and videos.
const ThumbnailWidth = 32

// WaveformSamples is the number of bars of a voice note waveform.
const WaveformSamples = 64

// MaxSendBytes caps the size of a file sent as media. The whole file is read into memory
// to encrypt and upload it, so the cap is about the daemon's RAM, well below WhatsApp's
// own limits.
const MaxSendBytes = 100 << 20

// waveformSampleRate is the PCM rate decoded to compute the waveform.
const waveformSampleRate = 8000

// Uploader encrypts and uploads media to the WhatsApp servers. The WhatsApp client
// implements it.
type Uploader interface {
	Upload(ctx context.Context, data []byte, mediaType whatsmeow.MediaType) (whatsmeow.UploadResponse, error)
}

// Options are the parts of the message that do not come from the file.
type Options struct {
	// Caption goes on images, videos and documents. Audio has no caption.
	Caption string
	// Quoted is the context of the quoted message (StanzaID, Participant,
	// QuotedMessage, RemoteJID), or nil. It is cloned, never modified.
	Quoted *waE2E.ContextInfo
	// Mentions fill ContextInfo.MentionedJID.
	Mentions []string
	// Guard, when set, sees the file already open, right before it is read, and refuses
	// it by returning an error. Checking the open descriptor leaves no window between
	// the check and the read.
	Guard func(os.FileInfo) error
}

// Media is a ready outgoing media message.
type Media struct {
	// Message is the message to send.
	Message *waE2E.Message
	// Type is the message type to record for the sent message.
	Type domain.MessageType
	// Mime is the detected mime type.
	Mime string
	// MediaType is the whatsmeow media type used for the upload.
	MediaType whatsmeow.MediaType
	// PTT is true for a voice note.
	PTT bool
	// Data is the plaintext file content that was uploaded.
	Data []byte
	// Upload is the upload response.
	Upload whatsmeow.UploadResponse
}

// Builder builds outgoing media messages.
type Builder struct {
	ffmpegBin string
	uploader  Uploader
	now       func() time.Time
}

// NewBuilder builds a Builder that uses ffmpegBin (and the ffprobe next to it) and
// uploads through uploader.
func NewBuilder(ffmpegBin string, uploader Uploader) *Builder {
	return &Builder{ffmpegBin: ffmpegBin, uploader: uploader, now: time.Now}
}

// mimeByExt maps file extensions to mime types; anything else is a document of
// application/octet-stream.
var mimeByExt = map[string]string{
	"jpg":  "image/jpeg",
	"jpeg": "image/jpeg",
	"png":  "image/png",
	"webp": "image/webp",
	"gif":  "image/gif",
	"mp4":  "video/mp4",
	"mov":  "video/quicktime",
	"mkv":  "video/x-matroska",
	"ogg":  "audio/ogg; codecs=opus",
	"opus": "audio/ogg; codecs=opus",
	"mp3":  "audio/mpeg",
	"m4a":  "audio/mp4",
	"wav":  "audio/wav",
	"pdf":  "application/pdf",
}

// GuessMime returns the mime type for a file path from its extension.
func GuessMime(path string) string {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), ".")
	if m, ok := mimeByExt[ext]; ok {
		return m
	}
	return "application/octet-stream"
}

// IsPTT reports whether an audio file goes as a voice note: .ogg and .opus files do.
func IsPTT(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".ogg" || ext == ".opus"
}

// Build reads the file at path, picks the kind from its mime type (image/, video/,
// audio/, anything else is a document) and returns the uploaded message.
func (b *Builder) Build(ctx context.Context, path string, opts Options) (*Media, error) {
	mime := GuessMime(path)
	switch {
	case strings.HasPrefix(mime, "image/"):
		return b.BuildImage(ctx, path, opts)
	case strings.HasPrefix(mime, "video/"):
		return b.BuildVideo(ctx, path, opts)
	case strings.HasPrefix(mime, "audio/"):
		return b.BuildAudio(ctx, path, opts)
	default:
		return b.BuildDocument(ctx, path, opts)
	}
}

// BuildImage builds an image message with a JPEG thumbnail and its dimensions.
func (b *Builder) BuildImage(ctx context.Context, path string, opts Options) (*Media, error) {
	mime := GuessMime(path)
	data, up, err := b.readAndUpload(ctx, path, whatsmeow.MediaImage, opts.Guard)
	if err != nil {
		return nil, err
	}
	msg := &waE2E.ImageMessage{
		URL:               proto.String(up.URL),
		DirectPath:        proto.String(up.DirectPath),
		MediaKey:          up.MediaKey,
		Mimetype:          proto.String(mime),
		FileEncSHA256:     up.FileEncSHA256,
		FileSHA256:        up.FileSHA256,
		FileLength:        proto.Uint64(up.FileLength),
		MediaKeyTimestamp: proto.Int64(b.now().Unix()),
		Caption:           optString(opts.Caption),
		JPEGThumbnail:     b.thumbnail(ctx, path, false),
		ContextInfo:       contextInfo(opts),
	}
	if w, h, ok := b.dimensions(ctx, path); ok {
		msg.Width, msg.Height = proto.Uint32(w), proto.Uint32(h)
	}
	return &Media{
		Message: &waE2E.Message{ImageMessage: msg}, Type: domain.TypeImage, Mime: mime,
		MediaType: whatsmeow.MediaImage, Data: data, Upload: up,
	}, nil
}

// BuildVideo builds a video message with a JPEG thumbnail of the first frame, its
// dimensions and its duration in seconds.
func (b *Builder) BuildVideo(ctx context.Context, path string, opts Options) (*Media, error) {
	mime := GuessMime(path)
	data, up, err := b.readAndUpload(ctx, path, whatsmeow.MediaVideo, opts.Guard)
	if err != nil {
		return nil, err
	}
	msg := &waE2E.VideoMessage{
		URL:               proto.String(up.URL),
		DirectPath:        proto.String(up.DirectPath),
		MediaKey:          up.MediaKey,
		Mimetype:          proto.String(mime),
		FileEncSHA256:     up.FileEncSHA256,
		FileSHA256:        up.FileSHA256,
		FileLength:        proto.Uint64(up.FileLength),
		MediaKeyTimestamp: proto.Int64(b.now().Unix()),
		Caption:           optString(opts.Caption),
		JPEGThumbnail:     b.thumbnail(ctx, path, true),
		Seconds:           b.seconds(ctx, path),
		ContextInfo:       contextInfo(opts),
	}
	if w, h, ok := b.dimensions(ctx, path); ok {
		msg.Width, msg.Height = proto.Uint32(w), proto.Uint32(h)
	}
	return &Media{
		Message: &waE2E.Message{VideoMessage: msg}, Type: domain.TypeVideo, Mime: mime,
		MediaType: whatsmeow.MediaVideo, Data: data, Upload: up,
	}, nil
}

// BuildAudio builds an audio message with its duration. A .ogg or .opus file goes as a
// voice note (PTT) with a 64-bar waveform. Audio carries no caption.
func (b *Builder) BuildAudio(ctx context.Context, path string, opts Options) (*Media, error) {
	mime := GuessMime(path)
	ptt := IsPTT(path)
	data, up, err := b.readAndUpload(ctx, path, whatsmeow.MediaAudio, opts.Guard)
	if err != nil {
		return nil, err
	}
	msg := &waE2E.AudioMessage{
		URL:               proto.String(up.URL),
		DirectPath:        proto.String(up.DirectPath),
		MediaKey:          up.MediaKey,
		Mimetype:          proto.String(mime),
		FileEncSHA256:     up.FileEncSHA256,
		FileSHA256:        up.FileSHA256,
		FileLength:        proto.Uint64(up.FileLength),
		MediaKeyTimestamp: proto.Int64(b.now().Unix()),
		Seconds:           b.seconds(ctx, path),
		PTT:               proto.Bool(ptt),
		ContextInfo:       contextInfo(opts),
	}
	if ptt {
		msg.Waveform = b.waveform(ctx, path)
	}
	return &Media{
		Message: &waE2E.Message{AudioMessage: msg}, Type: domain.TypeAudio, Mime: mime,
		MediaType: whatsmeow.MediaAudio, PTT: ptt, Data: data, Upload: up,
	}, nil
}

// BuildDocument builds a document message carrying the file name and mime type.
func (b *Builder) BuildDocument(ctx context.Context, path string, opts Options) (*Media, error) {
	mime := GuessMime(path)
	data, up, err := b.readAndUpload(ctx, path, whatsmeow.MediaDocument, opts.Guard)
	if err != nil {
		return nil, err
	}
	name := filepath.Base(path)
	if name == "" || name == "." || name == string(filepath.Separator) {
		name = "file"
	}
	msg := &waE2E.DocumentMessage{
		URL:               proto.String(up.URL),
		DirectPath:        proto.String(up.DirectPath),
		MediaKey:          up.MediaKey,
		Mimetype:          proto.String(mime),
		FileEncSHA256:     up.FileEncSHA256,
		FileSHA256:        up.FileSHA256,
		FileLength:        proto.Uint64(up.FileLength),
		MediaKeyTimestamp: proto.Int64(b.now().Unix()),
		FileName:          proto.String(name),
		Caption:           optString(opts.Caption),
		ContextInfo:       contextInfo(opts),
	}
	return &Media{
		Message: &waE2E.Message{DocumentMessage: msg}, Type: domain.TypeDocument, Mime: mime,
		MediaType: whatsmeow.MediaDocument, Data: data, Upload: up,
	}, nil
}

func (b *Builder) readAndUpload(ctx context.Context, path string, mediaType whatsmeow.MediaType, guard func(os.FileInfo) error) ([]byte, whatsmeow.UploadResponse, error) {
	data, err := readLimited(path, guard)
	if err != nil {
		return nil, whatsmeow.UploadResponse{}, err
	}
	up, err := b.uploader.Upload(ctx, data, mediaType)
	if err != nil {
		return nil, whatsmeow.UploadResponse{}, fmt.Errorf("upload media: %w", err)
	}
	return data, up, nil
}

// readLimited reads a regular file of at most MaxSendBytes. The size is checked on the
// open file and on what was read, so a file that grows after the check is still refused.
func readLimited(path string, guard func(os.FileInfo) error) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read media file: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("read media file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("media file is not a regular file: %s", path)
	}
	if guard != nil {
		if err := guard(info); err != nil {
			return nil, err
		}
	}
	tooLarge := fmt.Errorf("media file is larger than the %d MB limit", MaxSendBytes>>20)
	if info.Size() > MaxSendBytes {
		return nil, tooLarge
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxSendBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read media file: %w", err)
	}
	if len(data) > MaxSendBytes {
		return nil, tooLarge
	}
	return data, nil
}

// thumbnail renders a small JPEG of the image (or of the first frame of the video).
// It is best effort: on failure the message goes without a thumbnail.
func (b *Builder) thumbnail(ctx context.Context, path string, video bool) []byte {
	args := []string{"-v", "error"}
	if video {
		args = append(args, "-ss", "0")
	}
	args = append(args, "-i", path, "-frames:v", "1", "-vf", "scale="+strconv.Itoa(ThumbnailWidth)+":-1",
		"-f", "image2", "-c:v", "mjpeg", "-q:v", "5", "pipe:1")
	out, err := media.RunProcess(ctx, b.ffmpegBin, args, media.FFmpegTimeout)
	if err != nil || len(out) == 0 {
		return nil
	}
	return out
}

// dimensions reads the width and height of the first video stream (images included).
func (b *Builder) dimensions(ctx context.Context, path string) (uint32, uint32, bool) {
	out, err := media.RunProcess(ctx, media.FFprobeBin(b.ffmpegBin),
		[]string{"-v", "error", "-select_streams", "v:0", "-show_entries", "stream=width,height", "-of", "csv=s=x:p=0", path},
		media.FFmpegTimeout)
	if err != nil {
		return 0, 0, false
	}
	line := strings.TrimSpace(strings.SplitN(strings.TrimSpace(string(out)), "\n", 2)[0])
	ws, hs, ok := strings.Cut(line, "x")
	if !ok {
		return 0, 0, false
	}
	w, err1 := strconv.ParseUint(strings.TrimSpace(ws), 10, 32)
	h, err2 := strconv.ParseUint(strings.TrimSpace(hs), 10, 32)
	if err1 != nil || err2 != nil || w == 0 || h == 0 {
		return 0, 0, false
	}
	return uint32(w), uint32(h), true
}

// seconds is the duration rounded to whole seconds, or nil when ffprobe cannot tell.
func (b *Builder) seconds(ctx context.Context, path string) *uint32 {
	ms := media.ProbeDurationMs(ctx, b.ffmpegBin, path)
	if ms == nil {
		return nil
	}
	return proto.Uint32(uint32(math.Round(float64(*ms) / 1000)))
}

// waveform decodes the audio to mono PCM with ffmpeg and reduces it to 64 bars (0..100).
// It is best effort: on failure the voice note goes without a waveform.
func (b *Builder) waveform(ctx context.Context, path string) []byte {
	out, err := media.RunProcess(ctx, b.ffmpegBin,
		[]string{"-v", "error", "-i", path, "-vn", "-ac", "1", "-ar", strconv.Itoa(waveformSampleRate), "-f", "s16le", "-c:a", "pcm_s16le", "pipe:1"},
		media.FFmpegTimeout)
	if err != nil {
		return nil
	}
	return Waveform(out)
}

// Waveform reduces little-endian signed 16-bit mono PCM to WaveformSamples bars from 0
// to 100: the mean absolute amplitude of each block, scaled so the loudest bar is 100.
// It returns nil when there are fewer samples than bars.
func Waveform(pcm []byte) []byte {
	n := len(pcm) / 2
	if n < WaveformSamples {
		return nil
	}
	block := n / WaveformSamples
	means := make([]float64, WaveformSamples)
	peak := 0.0
	for i := range WaveformSamples {
		sum := 0.0
		for j := range block {
			off := (i*block + j) * 2
			v := int16(binary.LittleEndian.Uint16(pcm[off : off+2]))
			sum += math.Abs(float64(v) / 32768)
		}
		means[i] = sum / float64(block)
		peak = max(peak, means[i])
	}
	out := make([]byte, WaveformSamples)
	if peak == 0 {
		return out
	}
	for i, m := range means {
		out[i] = byte(math.Min(100, math.Floor(100*m/peak)))
	}
	return out
}

// contextInfo merges the quoted context and the mentions, or returns nil when neither.
func contextInfo(opts Options) *waE2E.ContextInfo {
	if opts.Quoted == nil && len(opts.Mentions) == 0 {
		return nil
	}
	var ci *waE2E.ContextInfo
	if opts.Quoted != nil {
		ci = proto.Clone(opts.Quoted).(*waE2E.ContextInfo)
	} else {
		ci = &waE2E.ContextInfo{}
	}
	if len(opts.Mentions) > 0 {
		ci.MentionedJID = append([]string{}, opts.Mentions...)
	}
	return ci
}

func optString(s string) *string {
	if s == "" {
		return nil
	}
	return proto.String(s)
}
