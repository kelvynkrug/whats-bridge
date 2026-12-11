package media

import (
	"strings"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

// extByMime maps known mime types to file extensions.
var extByMime = map[string]string{
	"image/jpeg":             "jpg",
	"image/png":              "png",
	"image/webp":             "webp",
	"image/gif":              "gif",
	"video/mp4":              "mp4",
	"video/3gpp":             "3gp",
	"audio/ogg":              "ogg",
	"audio/ogg; codecs=opus": "ogg",
	"audio/mp4":              "m4a",
	"audio/mpeg":             "mp3",
	"audio/amr":              "amr",
	"audio/wav":              "wav",
	"application/pdf":        "pdf",
	"application/zip":        "zip",
	"application/msword":     "doc",
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document": "docx",
}

// fallbackExtByKind is the extension used when the mime type is unknown.
var fallbackExtByKind = map[domain.MediaKind]string{
	domain.KindImage:    "jpg",
	domain.KindVideo:    "mp4",
	domain.KindAudio:    "ogg",
	domain.KindDocument: "bin",
	domain.KindSticker:  "webp",
}

// ExtensionFromMime picks the file extension for mime, falling back to one per kind.
func ExtensionFromMime(mime string, kind domain.MediaKind) string {
	base := strings.ToLower(strings.TrimSpace(strings.SplitN(mime, ";", 2)[0]))
	if ext, ok := extByMime[base]; ok {
		return ext
	}
	if ext, ok := extByMime[strings.ToLower(mime)]; ok {
		return ext
	}
	return fallbackExtByKind[kind]
}
