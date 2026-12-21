package store

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/logx"
)

// RetentionInterval is how often the daemon runs retention (besides at boot).
const RetentionInterval = 6 * time.Hour

const (
	dayMs = int64(86_400_000)
	// mediaBatch is how many media items are pruned per query, so the database is never
	// held by one huge query.
	mediaBatch = 500
)

// RetentionPolicy is what retention reads: the windows in days (0 disables that cleanup)
// and the media folder, the only place it deletes files from.
type RetentionPolicy struct {
	MessagesDays int
	MediaDays    int
	MetricsDays  int
	MediaDir     string
}

// RetentionResult is what one retention run deleted.
type RetentionResult struct {
	Messages   int `json:"messages"`
	MediaFiles int `json:"mediaFiles"`
	Calls      int `json:"calls"`
	Drafts     int `json:"drafts"`
}

// SanitizePathComponent turns a JID or message id into a safe single path component:
// every character outside [A-Za-z0-9._-] becomes "_", and a result that is empty or made only
// of dots (".", "..") is replaced so it can never point outside its parent directory.
func SanitizePathComponent(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '_', c == '-':
			b.WriteRune(c)
		default:
			b.WriteByte('_')
		}
	}
	out := b.String()
	if strings.Trim(out, ".") == "" {
		return strings.Repeat("_", max(len(out), 1))
	}
	return out
}

// MediaPaths are where one media item lives on disk. The three paths are direct children
// of the same chat folder.
type MediaPaths struct {
	File       string
	Transcript string
	Frames     string
}

// ChatMediaDir is the folder of a chat's media inside mediaDir.
func ChatMediaDir(mediaDir, chatJID string) string {
	return filepath.Join(mediaDir, SanitizePathComponent(chatJID))
}

// MediaPathsIn builds the paths of messageID's media inside chatDir: the original
// (<id>.<ext>), <id>.transcript.txt and <id>.frames/. The id is sanitized, so none of them
// can leave chatDir. The media processor writes to these paths and every removal (revoke,
// retention) uses them too.
func MediaPathsIn(chatDir, messageID, ext string) MediaPaths {
	base := filepath.Join(chatDir, SanitizePathComponent(messageID))
	return MediaPaths{File: base + "." + ext, Transcript: base + ".transcript.txt", Frames: base + ".frames"}
}

// profilePhotos is the folder of the profile photos in the media folder. It cannot be the
// folder of a chat, which always has the server of its JID in the name.
const profilePhotos = "profile-photos"

// ProfilePhotoDir is the folder of the profile photo of a person or group.
func ProfilePhotoDir(mediaDir, jid string) string {
	return filepath.Join(mediaDir, profilePhotos, SanitizePathComponent(jid))
}

// removeProfilePhotosBefore deletes the profile photos saved before cutoff (epoch ms). They
// are not in the database: the next read of the profile downloads the photo again.
func removeProfilePhotosBefore(mediaDir string, cutoff int64) (removed int, err error) {
	if mediaDir == "" {
		return 0, nil
	}
	var failed error
	// A photo may leave at any moment: the next read of the profile replaces it.
	note := func(err error) {
		if !errors.Is(err, fs.ErrNotExist) {
			failed = errors.Join(failed, logx.WithoutPath(err))
		}
	}
	err = filepath.WalkDir(filepath.Join(mediaDir, profilePhotos), func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			note(err)
			return nil
		}
		info, err := d.Info()
		if err == nil && info.ModTime().UnixMilli() < cutoff {
			if err = os.Remove(path); err == nil {
				removed++
			}
		}
		note(err)
		return nil
	})
	return removed, errors.Join(err, failed)
}

// isInside reports whether target is strictly inside root. Nothing outside the media
// folder is ever deleted.
func isInside(target, root string) bool {
	if root == "" {
		return false
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(absRoot, absTarget)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// RemoveMediaFiles removes a media item's file, its keyframes folder and its
// .transcript.txt from disk. The transcript and keyframes are found next to the stored
// file, through MediaPathsIn. Paths outside mediaDir are skipped. Missing files are fine.
func RemoveMediaFiles(files domain.MediaFiles, mediaDir string) error {
	if files.Path == "" {
		return nil
	}
	paths := MediaPathsIn(filepath.Dir(files.Path), files.MessageID, "")
	for _, t := range []string{files.Path, paths.Transcript, paths.Frames} {
		if !isInside(t, mediaDir) {
			continue
		}
		if err := os.RemoveAll(t); err != nil {
			return err
		}
	}
	return nil
}

// RunRetention applies retention once at now (epoch ms). A window of 0 days disables that
// cleanup. Media files go after MediaDays (the transcript stays), messages after
// MessagesDays, call metrics and expired drafts after MetricsDays. The audit trail is
// never deleted: it is append-only by contract. File removal failures are logged and
// retried on the next run; database errors are returned.
func RunRetention(s *Store, log *slog.Logger, r RetentionPolicy, now int64) (RetentionResult, error) {
	if log == nil {
		log = slog.Default()
	}
	var result RetentionResult

	if r.MessagesDays > 0 {
		deleted, files, err := s.DeleteMessagesBefore(now - int64(r.MessagesDays)*dayMs)
		if err != nil {
			return result, err
		}
		result.Messages = deleted
		for _, f := range files {
			if err := RemoveMediaFiles(f, r.MediaDir); err != nil {
				log.Warn("retention: failed to remove media file", "error", err, "messageId", f.MessageID)
			}
		}
	}

	if r.MediaDays > 0 {
		cutoff := now - int64(r.MediaDays)*dayMs
		// Batch by batch. A file that does not go (permissions, for example) waits for the
		// next run; if a whole batch fails, stop instead of spinning on the same batch.
		for {
			batch, err := s.MediaFilesProcessedBefore(cutoff, mediaBatch)
			if err != nil {
				return result, err
			}
			pruned := 0
			for _, f := range batch {
				if err := RemoveMediaFiles(f, r.MediaDir); err != nil {
					log.Warn("retention: failed to remove media file", "error", err, "messageId", f.MessageID)
					continue
				}
				if err := s.MarkMediaPruned(f.MessageID); err != nil {
					return result, err
				}
				pruned++
			}
			result.MediaFiles += pruned
			if len(batch) < mediaBatch || pruned == 0 {
				break
			}
		}
	}

	if r.MediaDays > 0 {
		photos, err := removeProfilePhotosBefore(r.MediaDir, now-int64(r.MediaDays)*dayMs)
		if err != nil {
			log.Warn("retention: failed to remove profile photos", "error", err)
		}
		result.MediaFiles += photos
	}

	if r.MetricsDays > 0 {
		cutoff := now - int64(r.MetricsDays)*dayMs
		calls, err := s.DeleteCallsBefore(cutoff)
		if err != nil {
			return result, err
		}
		result.Calls = calls
		drafts, err := s.DeleteDraftsExpiredBefore(cutoff)
		if err != nil {
			return result, err
		}
		result.Drafts = drafts
	}

	if result.Messages+result.MediaFiles+result.Calls+result.Drafts > 0 {
		log.Info("retention applied", "messages", result.Messages, "mediaFiles", result.MediaFiles,
			"calls", result.Calls, "drafts", result.Drafts)
	} else {
		log.Debug("retention: nothing to delete")
	}
	return result, nil
}
