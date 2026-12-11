package importer

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// linkFile creates a hard link. Tests replace it to force the copy path.
var linkFile = os.Link

// mediaMover transfers media files from the source media folder into the destination one,
// keeping the <chat>/<file> layout.
type mediaMover struct {
	// srcRoots are the source media folder as given and with symlinks resolved: stored
	// paths are compared against both.
	srcRoots []string
	// srcReal is the source media folder with symlinks resolved, used to check where a
	// file really is.
	srcReal string
	dst     string
	dryRun  bool

	// created lists the destination files written, removed again if the import fails.
	created []string

	files, linked, copied int
	bytes, bytesCopied    int64
	missing, refused      int
}

// newMediaMover prepares a mover from src (the source media folder) to dst.
func newMediaMover(src, dst string, dryRun bool) (*mediaMover, error) {
	absDst, err := filepath.Abs(dst)
	if err != nil {
		return nil, fmt.Errorf("import: media folder: %w", err)
	}
	m := &mediaMover{srcRoots: []string{filepath.Clean(src)}, srcReal: filepath.Clean(src), dst: absDst, dryRun: dryRun}
	if real, err := filepath.EvalSymlinks(src); err == nil {
		m.srcReal = real
		if real != m.srcRoots[0] {
			m.srcRoots = append(m.srcRoots, real)
		}
	}
	return m, nil
}

// errOutside marks a path that resolves outside the source media folder.
var errOutside = errors.New("path outside the source media folder")

// within returns target relative to root when target is strictly inside root.
func within(root, target string) (string, bool) {
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", false
	}
	return rel, true
}

// resolve maps a stored source path to its path relative to the source media folder. It
// returns os.ErrNotExist for a missing file and errOutside for a path (or symlink target)
// outside the folder.
func (m *mediaMover) resolve(p string) (rel string, srcPath string, err error) {
	clean := filepath.Clean(p)
	if !filepath.IsAbs(clean) {
		clean = filepath.Join(m.srcRoots[0], clean)
	}
	found := false
	for _, root := range m.srcRoots {
		if r, ok := within(root, clean); ok {
			rel, found = r, true
			break
		}
	}
	if !found {
		return "", "", errOutside
	}
	srcPath = filepath.Join(m.srcRoots[0], rel)
	real, err := filepath.EvalSymlinks(srcPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return rel, srcPath, os.ErrNotExist
		}
		return rel, srcPath, err
	}
	if _, ok := within(m.srcReal, real); !ok {
		return "", "", errOutside
	}
	info, err := os.Stat(real)
	if err != nil {
		return rel, srcPath, err
	}
	if !info.Mode().IsRegular() {
		return "", "", errOutside
	}
	return rel, real, nil
}

// transfer brings a file referenced by the database (media path or keyframe). ok is
// false when the file is missing or refused; both are counted, never fatal.
func (m *mediaMover) transfer(p, messageID string) (newPath string, ok bool, err error) {
	rel, src, err := m.resolve(p)
	switch {
	case errors.Is(err, errOutside):
		m.refused++
		return "", false, nil
	case errors.Is(err, os.ErrNotExist):
		m.missing++
		return "", false, nil
	case err != nil:
		return "", false, fmt.Errorf("media %s: %w", messageID, err)
	}
	dst := filepath.Join(m.dst, rel)
	if err := m.put(src, dst); err != nil {
		return "", false, fmt.Errorf("media %s: %w", messageID, err)
	}
	return dst, true, nil
}

// transferTranscript brings the <messageId>.transcript.txt that sits next to a media file,
// when there is one. Its absence is normal and not counted.
func (m *mediaMover) transferTranscript(mediaPath, messageID string) error {
	p := filepath.Join(filepath.Dir(mediaPath), messageID+".transcript.txt")
	rel, src, err := m.resolve(p)
	if err != nil {
		if errors.Is(err, errOutside) || errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("transcript %s: %w", messageID, err)
	}
	if err := m.put(src, filepath.Join(m.dst, rel)); err != nil {
		return fmt.Errorf("transcript %s: %w", messageID, err)
	}
	return nil
}

// put hard links src at dst, or copies it when linking fails (another file system, for
// example). On a dry run it only counts.
func (m *mediaMover) put(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	m.files++
	m.bytes += info.Size()
	if m.dryRun {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := linkFile(src, dst); err == nil {
		m.created = append(m.created, dst)
		m.linked++
		return nil
	}
	n, err := copyFile(src, dst)
	if err != nil {
		_ = os.Remove(dst)
		return err
	}
	m.created = append(m.created, dst)
	m.copied++
	m.bytesCopied += n
	return nil
}

// copyFile copies src into a new file dst (mode 0600) and returns the bytes written.
func copyFile(src, dst string) (int64, error) {
	in, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return n, err
}

// rollback removes the files this run created, after a failed import.
func (m *mediaMover) rollback(log *slog.Logger) {
	for _, f := range m.created {
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Warn("could not remove an imported media file after the failure", "error", err.Error())
		}
	}
	m.created = nil
}

// fill copies the media counters into the report.
func (m *mediaMover) fill(r *Report) {
	r.Files, r.Linked, r.Copied = m.files, m.linked, m.copied
	r.Bytes, r.BytesCopied = m.bytes, m.bytesCopied
	r.MediaMissing, r.MediaRefused = m.missing, m.refused
}

// parseFrames reads a frames_json value (a JSON array of paths).
func parseFrames(raw string) ([]string, error) {
	if raw == "" {
		return nil, nil
	}
	var frames []string
	if err := json.Unmarshal([]byte(raw), &frames); err != nil {
		return nil, err
	}
	return frames, nil
}

// encodeFrames writes frames_json like JSON.stringify: no HTML escaping, never null.
func encodeFrames(frames []string) (string, error) {
	if frames == nil {
		frames = []string{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(frames); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}
