package media

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Timeouts for external tools.
const (
	// FFmpegTimeout caps any ffmpeg or ffprobe call.
	FFmpegTimeout = 60 * time.Second
	// WhisperTimeout caps a whisper-cli transcription (large models are slow).
	WhisperTimeout = 300 * time.Second
)

// stderrTail is how much of stderr goes into an error message.
const stderrTail = 2048

// RunProcess runs bin with an explicit argument list (never a shell), killing it after
// timeout. It returns stdout; on failure the error carries the tail of stderr.
func RunProcess(ctx context.Context, bin string, args []string, timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.WaitDelay = 5 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			err = fmt.Errorf("timed out after %s", timeout)
		}
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > stderrTail {
			msg = msg[len(msg)-stderrTail:]
		}
		if msg != "" {
			return stdout.Bytes(), fmt.Errorf("command failed: %s: %w: %s", filepath.Base(bin), err, msg)
		}
		return stdout.Bytes(), fmt.Errorf("command failed: %s: %w", filepath.Base(bin), err)
	}
	return stdout.Bytes(), nil
}

var ffmpegName = regexp.MustCompile(`(?i)ffmpeg`)

// FFprobeBin derives the ffprobe binary from the ffmpeg one, swapping the base name.
func FFprobeBin(ffmpegBin string) string {
	dir := filepath.Dir(ffmpegBin)
	base := filepath.Base(ffmpegBin)
	if loc := ffmpegName.FindStringIndex(base); loc != nil {
		base = base[:loc[0]] + "ffprobe" + base[loc[1]:]
	}
	if dir == "." {
		return base
	}
	return filepath.Join(dir, base)
}

// ProbeDurationMs reads the duration of a media file with ffprobe, in milliseconds. It
// returns nil when the probe fails or reports no positive duration.
func ProbeDurationMs(ctx context.Context, ffmpegBin, path string) *int64 {
	out, err := RunProcess(ctx, FFprobeBin(ffmpegBin),
		[]string{"-v", "error", "-show_entries", "format=duration", "-of", "default=noprint_wrappers=1:nokey=1", path},
		FFmpegTimeout)
	if err != nil {
		return nil
	}
	seconds, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil || math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds <= 0 {
		return nil
	}
	ms := int64(math.Round(seconds * 1000))
	return &ms
}

// HasAudioStream reports whether the media file has at least one audio track (ffprobe).
func HasAudioStream(ctx context.Context, ffmpegBin, path string) bool {
	out, err := RunProcess(ctx, FFprobeBin(ffmpegBin),
		[]string{"-v", "error", "-select_streams", "a", "-show_entries", "stream=index", "-of", "csv=p=0", path},
		FFmpegTimeout)
	return err == nil && strings.TrimSpace(string(out)) != ""
}
