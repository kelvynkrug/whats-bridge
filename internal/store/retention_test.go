package store

import (
	"bytes"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

const (
	retentionNow  = int64(1_800_000_000_000)
	retentionChat = "5551999998888@s.whatsapp.net"
)

var quietLog = slog.New(slog.NewTextHandler(io.Discard, nil))

// retentionMsg is a received audio message at ts.
func retentionMsg(id string, ts int64) domain.StoredMessage {
	return domain.StoredMessage{
		ID: id, ChatJID: retentionChat, SenderJID: domain.Ptr(retentionChat), SenderName: domain.Ptr("Ana"),
		TS: ts, Type: domain.TypeAudio, Text: domain.Ptr("[Áudio enviado]"), HasMedia: true, MediaState: domain.MediaPending,
	}
}

// materialized creates a media file, its transcript and keyframes on disk and returns the artifact.
func materialized(t *testing.T, mediaDir, id, transcript string) domain.MediaArtifact {
	t.Helper()
	chatDir := filepath.Join(mediaDir, "chat")
	ok(t, os.MkdirAll(filepath.Join(chatDir, id+".frames"), 0o700))
	path := filepath.Join(chatDir, id+".ogg")
	ok(t, os.WriteFile(path, []byte("audio"), 0o600))
	ok(t, os.WriteFile(filepath.Join(chatDir, id+".transcript.txt"), []byte(transcript), 0o600))
	frame := filepath.Join(chatDir, id+".frames", "frame-001.jpg")
	ok(t, os.WriteFile(frame, []byte("jpg"), 0o600))
	return domain.MediaArtifact{
		MessageID: id, Kind: domain.KindAudio, Mime: "audio/ogg", Path: path, Bytes: 5,
		DurationMs: domain.Ptr[int64](1000), Transcript: domain.Ptr(transcript), FramePaths: []string{frame},
	}
}

// exists reports whether path exists.
func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// retentionCfg is a retention policy over mediaDir.
func retentionCfg(mediaDir string, messages, media, metrics int) RetentionPolicy {
	return RetentionPolicy{MessagesDays: messages, MediaDays: media, MetricsDays: metrics, MediaDir: mediaDir}
}

func TestRetentionDisabledWindows(t *testing.T) {
	s := openTest(t)
	ok(t, s.UpsertMessage(retentionMsg("antiga", retentionNow-1000*dayMs), "{}"))
	res := must(RunRetention(s, quietLog, retentionCfg(t.TempDir(), 0, 0, 0), retentionNow))
	if res != (RetentionResult{}) {
		t.Fatalf("res = %+v", res)
	}
	if must(s.GetMessage("antiga")) == nil {
		t.Fatalf("message deleted with retention off")
	}
}

func TestRetentionTakesOldWordsFromTheFile(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "wa.db")
	s := openAt(t, dbPath)
	for id, m := range map[string]struct {
		word string
		days int64
	}{"old": {forgottenWord, 181}, "new": {keptWord, 179}} {
		ok(t, s.UpsertMessage(textMsg(id, retentionChat, domain.Ptr(retentionChat), m.word, retentionNow-m.days*dayMs), "{}"))
	}
	res := must(RunRetention(s, quietLog, retentionCfg("", 180, 0, 0), retentionNow))
	_ = must(s.w.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`))
	if res.Messages != 1 || inFile(t, dbPath, forgottenWord) != 0 || inFile(t, dbPath, keptWord) == 0 {
		t.Fatalf("res %+v, old word %d times, new word %d times", res, inFile(t, dbPath, forgottenWord), inFile(t, dbPath, keptWord))
	}
}

func TestRetentionPrunesMediaKeepsTranscript(t *testing.T) {
	s := openTest(t)
	mediaDir := filepath.Join(t.TempDir(), "media")
	ok(t, s.UpsertMessage(retentionMsg("a1", retentionNow-40*dayMs), "{}"))
	artifact := materialized(t, mediaDir, "a1", "combinado o treino de quinta")
	processed := time.UnixMilli(retentionNow - 40*dayMs)
	s.now = func() time.Time { return processed }
	ok(t, s.SaveMedia(artifact))

	cfg := retentionCfg(mediaDir, 0, 30, 0)
	res := must(RunRetention(s, quietLog, cfg, retentionNow))
	if res.MediaFiles != 1 {
		t.Fatalf("res = %+v", res)
	}
	for _, p := range []string{artifact.Path, filepath.Join(mediaDir, "chat", "a1.transcript.txt"), filepath.Join(mediaDir, "chat", "a1.frames")} {
		if exists(p) {
			t.Errorf("%s still on disk", p)
		}
	}
	pruned := must(s.GetMedia("a1"))
	if pruned.Path != "" || str(pruned.Error) != "PRUNED" || str(pruned.Transcript) != "combinado o treino de quinta" || len(pruned.FramePaths) != 0 {
		t.Fatalf("pruned = %+v", pruned)
	}
	if got := must(s.GetMessage("a1")).MediaState; got != domain.MediaPending {
		t.Fatalf("wa_media can download again: %s", got)
	}
	if got := searchIDs(t, s, SearchMessagesOptions{Query: "treino quinta", Limit: 5}); len(got) != 1 || got[0] != "a1" {
		t.Fatalf("transcript still searchable: %v", got)
	}
	if again := must(RunRetention(s, quietLog, cfg, retentionNow)); again.MediaFiles != 0 {
		t.Fatalf("pruned media must not come back: %+v", again)
	}
}

func TestRetentionRemovesOldProfilePhotos(t *testing.T) {
	s := openTest(t)
	mediaDir := filepath.Join(t.TempDir(), "media")
	save := func(jid string, days int64) string {
		dir := ProfilePhotoDir(mediaDir, jid)
		ok(t, os.MkdirAll(dir, 0o700))
		path := filepath.Join(dir, "1.jpg")
		ok(t, os.WriteFile(path, []byte("photo"), 0o600))
		at := time.UnixMilli(retentionNow - days*dayMs)
		ok(t, os.Chtimes(path, at, at))
		return path
	}
	old, recent := save(retentionChat, 40), save("9@lid", 10)
	others := []string{filepath.Join(ChatMediaDir(mediaDir, retentionChat), "a1.jpg"), filepath.Join(filepath.Dir(mediaDir), "token")}
	for _, path := range others {
		ok(t, os.MkdirAll(filepath.Dir(path), 0o700))
		ok(t, os.WriteFile(path, nil, 0o600))
		at := time.UnixMilli(retentionNow - 40*dayMs)
		ok(t, os.Chtimes(path, at, at))
	}
	must(RunRetention(s, quietLog, retentionCfg(mediaDir, 0, 0, 0), retentionNow))
	if !exists(old) {
		t.Fatal("photo deleted with retention off")
	}
	res := must(RunRetention(s, quietLog, retentionCfg(mediaDir, 0, 30, 0), retentionNow))
	if res.MediaFiles != 1 || exists(old) || !exists(recent) {
		t.Fatalf("res = %+v, old %v, recent %v", res, exists(old), exists(recent))
	}
	for _, path := range others {
		if !exists(path) {
			t.Errorf("%s is not a profile photo and was deleted", path)
		}
	}
}

func TestRetentionLogOfProfilePhotos(t *testing.T) {
	s := openTest(t)
	run := func(mediaDir string) string {
		var out bytes.Buffer
		must(RunRetention(s, slog.New(slog.NewTextHandler(&out, nil)), retentionCfg(mediaDir, 0, 30, 0), retentionNow))
		return out.String()
	}
	if got := run(t.TempDir()); got != "" {
		t.Errorf("without photos: %s", got)
	}
	if os.Getuid() == 0 {
		t.Skip("root ignores the permissions of a folder")
	}
	mediaDir := t.TempDir()
	dir := ProfilePhotoDir(mediaDir, retentionChat)
	ok(t, os.MkdirAll(dir, 0o700))
	path := filepath.Join(dir, "1.jpg")
	ok(t, os.WriteFile(path, nil, 0o600))
	at := time.UnixMilli(retentionNow - 40*dayMs)
	ok(t, os.Chtimes(path, at, at))
	ok(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if got := run(mediaDir); !strings.Contains(got, "permission denied") || strings.Contains(got, "5551999998888") {
		t.Errorf("logged %q", got)
	}
}

func TestRetentionDeletesOldMessagesWithFiles(t *testing.T) {
	s := openTest(t)
	mediaDir := filepath.Join(t.TempDir(), "media")
	ok(t, s.UpsertMessage(retentionMsg("velha", retentionNow-400*dayMs), "{}"))
	ok(t, s.UpsertMessage(retentionMsg("nova", retentionNow-10*dayMs), "{}"))
	artifact := materialized(t, mediaDir, "velha", "texto antigo")
	ok(t, s.SaveMedia(artifact))

	res := must(RunRetention(s, quietLog, retentionCfg(mediaDir, 365, 0, 0), retentionNow))
	if res.Messages != 1 {
		t.Fatalf("res = %+v", res)
	}
	if must(s.GetMessage("velha")) != nil || must(s.GetMedia("velha")) != nil || exists(artifact.Path) {
		t.Fatalf("old message, media row and file must go")
	}
	if must(s.GetMessage("nova")) == nil {
		t.Fatalf("recent message must stay")
	}
}

func TestRetentionCallsAndDraftsNeverAudit(t *testing.T) {
	s := openTest(t)
	old := retentionNow - 60*dayMs
	ok(t, s.InsertCall(domain.CallRecord{TS: old, TraceID: "t", Agent: "a", Tool: "/chats", DurationMs: 1, Status: domain.CallOK}))
	ok(t, s.InsertCall(domain.CallRecord{TS: retentionNow, TraceID: "t", Agent: "a", Tool: "/chats", DurationMs: 1, Status: domain.CallOK}))
	ok(t, s.InsertDraft(DraftRecord{ConfirmToken: "tok-velho", ChatJID: retentionChat, PayloadJSON: `{"text":"oi"}`, CreatedAt: old, ExpiresAt: old + 300_000, Status: DraftExpired}))
	ok(t, s.InsertAudit(domain.AuditEvent{TS: old, TraceID: "t", Agent: "a", Action: domain.AuditSendConfirmed, ChatJID: domain.Ptr(retentionChat), Outcome: domain.CallOK, Detail: map[string]any{}}))

	res := must(RunRetention(s, quietLog, retentionCfg(t.TempDir(), 0, 0, 30), retentionNow))
	if res.Calls != 1 || res.Drafts != 1 {
		t.Fatalf("res = %+v", res)
	}
	if must(s.GetDraft("tok-velho")) != nil {
		t.Fatalf("old draft must go")
	}
	if n := len(must(s.CallsSince(0))); n != 1 {
		t.Fatalf("calls left %d", n)
	}
	if n := len(must(s.AuditSince(0))); n != 1 {
		t.Fatalf("audit is never deleted, left %d", n)
	}
}

func TestRetentionNeverDeletesOutsideMediaDir(t *testing.T) {
	s := openTest(t)
	dir := t.TempDir()
	outside := filepath.Join(dir, "fora.ogg")
	ok(t, os.WriteFile(outside, []byte("x"), 0o600))
	ok(t, s.UpsertMessage(retentionMsg("fora", retentionNow-400*dayMs), "{}"))
	ok(t, s.SaveMedia(domain.MediaArtifact{MessageID: "fora", Kind: domain.KindAudio, Mime: "audio/ogg", Path: outside, Bytes: 1}))
	_ = must(RunRetention(s, quietLog, retentionCfg(filepath.Join(dir, "media"), 365, 0, 0), retentionNow))
	if !exists(outside) {
		t.Fatalf("file outside the media folder was deleted")
	}
}

func TestIsInside(t *testing.T) {
	cases := []struct {
		target, root string
		want         bool
	}{
		{"/m/chat/a.ogg", "/m", true},
		{"/m", "/m", false},
		{"/m/../x.ogg", "/m", false},
		{"/other/a.ogg", "/m", false},
		{"/m2/a.ogg", "/m", false},
		{"/m/.._../a.ogg", "/m", true},
		{"/m/..x", "/m", true},
		{"/m/a.ogg", "", false},
	}
	for _, c := range cases {
		if got := isInside(c.target, c.root); got != c.want {
			t.Errorf("isInside(%q, %q) = %v", c.target, c.root, got)
		}
	}
}

func TestSanitizePathComponent(t *testing.T) {
	cases := map[string]string{
		"5511999999999@s.whatsapp.net": "5511999999999_s.whatsapp.net",
		"120363000000000000@g.us":      "120363000000000000_g.us",
		"../x":                         ".._x",
		"a/b\\c":                       "a_b_c",
		"..":                           "__",
		".":                            "_",
		"":                             "_",
		"ação":                         "a__o",
		"3EB0ABC_def-1.2":              "3EB0ABC_def-1.2",
	}
	for in, want := range cases {
		if got := SanitizePathComponent(in); got != want {
			t.Errorf("SanitizePathComponent(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMediaPathsStayInChatDir(t *testing.T) {
	chatDir := filepath.Join("/m", "chat")
	for _, id := range []string{"3EB0ABC", "../other/x", "..", "a/b\\c", "id with spaces", "x\n.frames", "../../../etc/passwd"} {
		p := MediaPathsIn(chatDir, id, "ogg")
		for _, path := range []string{p.File, p.Transcript, p.Frames} {
			if filepath.Dir(path) != chatDir {
				t.Errorf("id %q: %s leaves %s", id, path, chatDir)
			}
		}
	}
	p := MediaPathsIn(chatDir, "3EB0ABC", "ogg")
	want := MediaPaths{File: "/m/chat/3EB0ABC.ogg", Transcript: "/m/chat/3EB0ABC.transcript.txt", Frames: "/m/chat/3EB0ABC.frames"}
	if p != want {
		t.Fatalf("paths = %+v", p)
	}
}

// TestRemoveMediaFilesUnsafeIDs materializes media under the sanitized names the processor
// writes and checks removal finds every file, never touching another chat's files.
func TestRemoveMediaFilesUnsafeIDs(t *testing.T) {
	for _, id := range []string{"../other/x", "..", "a/b\\c", "id?with*chars", "ação"} {
		mediaDir := filepath.Join(t.TempDir(), "media")
		chatDir := ChatMediaDir(mediaDir, "../..")
		paths := MediaPathsIn(chatDir, id, "ogg")
		ok(t, os.MkdirAll(paths.Frames, 0o700))
		ok(t, os.WriteFile(paths.File, []byte("a"), 0o600))
		ok(t, os.WriteFile(paths.Transcript, []byte("t"), 0o600))
		ok(t, os.WriteFile(filepath.Join(paths.Frames, "frame-001.jpg"), []byte("j"), 0o600))

		// Files a raw (unsanitized) id would reach.
		other := filepath.Join(mediaDir, "other")
		ok(t, os.MkdirAll(filepath.Join(other, "x.frames"), 0o700))
		ok(t, os.WriteFile(filepath.Join(other, "x.transcript.txt"), []byte("keep"), 0o600))

		ok(t, RemoveMediaFiles(domain.MediaFiles{MessageID: id, Path: paths.File}, mediaDir))
		for _, p := range []string{paths.File, paths.Transcript, paths.Frames} {
			if exists(p) {
				t.Errorf("id %q: %s still on disk", id, p)
			}
		}
		for _, p := range []string{filepath.Join(other, "x.frames"), filepath.Join(other, "x.transcript.txt")} {
			if !exists(p) {
				t.Errorf("id %q: %s outside its chat folder was removed", id, p)
			}
		}
	}
}
