// Package importer copies the state directory of a Baileys-based bridge (its wa.db and
// media files) into a new, empty whats-bridge state directory.
//
// The source database is read through a snapshot taken with VACUUM INTO from a read-only
// connection, so the earlier bridge may keep running and the source is never written. Each
// message raw_json is converted from Baileys JSON into WebMessageInfo protojson, media
// files are hard linked (or copied) into the new media folder, pending drafts arrive
// expired, and the full text indexes are rebuilt at the end. Secrets of the source (auth/,
// token) are never read.
//
// The caller must hold the destination lock: Run only checks that the destination
// database is empty.
package importer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/rawmsg"
	"github.com/kelvynkrug/whats-bridge/internal/store"
)

// MinSourceSchema is the oldest source schema version (PRAGMA user_version) the
// importer reads. Older databases must be opened by the earlier bridge once to migrate them.
const MinSourceSchema = 6

// maxRefusedIDs is how many refused message ids the report lists.
const maxRefusedIDs = 20

// Options configures one import.
type Options struct {
	// From is the state directory of the earlier bridge (the one holding wa.db and media/).
	From string
	// DBPath is the destination wa.db. It must be absent or empty.
	DBPath string
	// MediaDir is the destination media folder.
	MediaDir string
	// Log receives progress and warnings. Nil discards them.
	Log *slog.Logger
	// DryRun reads and converts everything and fills the report without writing the
	// destination database or media folder.
	DryRun bool
}

// Report is the outcome of an import.
type Report struct {
	// DryRun tells the report comes from a run that wrote nothing.
	DryRun bool
	// SourceSchema is the schema version of the source database.
	SourceSchema int
	// Tables is how many rows each table received (or would receive), by table name.
	Tables map[string]int
	// DraftsExpired is how many pending drafts arrived as expired.
	DraftsExpired int
	// RawRefused is how many messages kept their row but lost raw_json because it could
	// not be converted.
	RawRefused int
	// RawRefusedIDs lists up to 20 of those message ids.
	RawRefusedIDs []string
	// Files is how many files (media, keyframes, transcripts) were transferred.
	Files int
	// Linked is how many of them were hard linked.
	Linked int
	// Copied is how many of them were copied.
	Copied int
	// Bytes is the total size of the transferred files.
	Bytes int64
	// BytesCopied is the part of Bytes that was duplicated on disk by copying.
	BytesCopied int64
	// MediaMissing is how many referenced files did not exist in the source. A missing
	// main file leaves its media row marked as pruned.
	MediaMissing int
	// MediaRefused is how many referenced paths resolved outside the source media
	// folder and were ignored (treated like missing files).
	MediaRefused int
	// Duration is how long the import took.
	Duration time.Duration
}

// tableOrder is the order tables are imported and listed in the report.
var tableOrder = []string{
	"chats", "messages", "contacts", "group_participants", "media",
	"drafts", "sends", "audit", "metrics_calls",
}

// String renders the report for the CLI.
func (r Report) String() string {
	var b strings.Builder
	if r.DryRun {
		b.WriteString("Dry run: nothing was written.\n")
	}
	fmt.Fprintf(&b, "Source schema version: %d\n", r.SourceSchema)
	b.WriteString("Rows per table:\n")
	for _, t := range tableOrder {
		line := fmt.Sprintf("  %-19s %d", t, r.Tables[t])
		if t == "drafts" && r.DraftsExpired > 0 {
			line += fmt.Sprintf(" (%d pending marked expired)", r.DraftsExpired)
		}
		b.WriteString(line + "\n")
	}
	fmt.Fprintf(&b, "Raw messages refused (kept without raw_json): %d\n", r.RawRefused)
	if len(r.RawRefusedIDs) > 0 {
		more := ""
		if r.RawRefused > len(r.RawRefusedIDs) {
			more = fmt.Sprintf(" and %d more", r.RawRefused-len(r.RawRefusedIDs))
		}
		fmt.Fprintf(&b, "  ids: %s%s\n", strings.Join(r.RawRefusedIDs, ", "), more)
	}
	fmt.Fprintf(&b, "Media files: %d (%d linked, %d copied), %s in total, %s copied\n",
		r.Files, r.Linked, r.Copied, humanBytes(r.Bytes), humanBytes(r.BytesCopied))
	fmt.Fprintf(&b, "Media files missing in the source: %d\n", r.MediaMissing)
	fmt.Fprintf(&b, "Media paths refused (outside the source media folder): %d\n", r.MediaRefused)
	fmt.Fprintf(&b, "Duration: %s\n", r.Duration.Round(time.Millisecond))
	return b.String()
}

// humanBytes formats a byte count with a binary unit.
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// ErrDestinationNotEmpty is returned when the destination database already has data.
var ErrDestinationNotEmpty = errors.New("destination database is not empty")

// ErrSourceTooOld is returned when the source database is older than MinSourceSchema.
var ErrSourceTooOld = errors.New("source database schema is too old")

// Run imports opts.From into the destination. On error nothing is committed to the
// destination database and the files it had transferred are removed.
func Run(ctx context.Context, opts Options) (Report, error) {
	start := time.Now()
	rep := Report{DryRun: opts.DryRun, Tables: make(map[string]int, len(tableOrder)), RawRefusedIDs: []string{}}
	log := opts.Log
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if opts.From == "" || opts.DBPath == "" || opts.MediaDir == "" {
		return rep, errors.New("import: From, DBPath and MediaDir are required")
	}

	srcHome, err := filepath.Abs(opts.From)
	if err != nil {
		return rep, fmt.Errorf("import: source folder: %w", err)
	}
	srcDB := filepath.Join(srcHome, "wa.db")
	srcInfo, err := os.Stat(srcDB)
	if err != nil {
		return rep, fmt.Errorf("import: no source database at %s: %w", srcDB, err)
	}
	if dstInfo, err := os.Stat(opts.DBPath); err == nil && os.SameFile(srcInfo, dstInfo) {
		return rep, errors.New("import: source and destination are the same database")
	}
	if err := checkDestinationEmpty(ctx, opts.DBPath); err != nil {
		return rep, err
	}

	tmpDir, err := os.MkdirTemp("", "whats-bridge-import-*")
	if err != nil {
		return rep, fmt.Errorf("import: temp folder: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	snapPath := filepath.Join(tmpDir, "snapshot.db")
	version, err := snapshotSource(ctx, srcDB, snapPath)
	if err != nil {
		return rep, err
	}
	rep.SourceSchema = version
	if version > store.SchemaLatest {
		log.Warn("source schema is newer than this importer knows; importing the known columns",
			"sourceSchema", version, "known", store.SchemaLatest)
	}

	snap, err := sql.Open("sqlite", store.DSN(snapPath, "_pragma=query_only(1)"))
	if err != nil {
		return rep, fmt.Errorf("import: open snapshot: %w", err)
	}
	defer snap.Close()

	media, err := newMediaMover(filepath.Join(srcHome, "media"), opts.MediaDir, opts.DryRun)
	if err != nil {
		return rep, err
	}
	imp := &importer{src: snap, media: media, rep: &rep, log: log}

	if opts.DryRun {
		if err := imp.copyAll(ctx); err != nil {
			return rep, err
		}
		media.fill(&rep)
		rep.Duration = time.Since(start)
		return rep, nil
	}

	if err := prepareDestination(opts.DBPath); err != nil {
		return rep, err
	}
	dst, err := sql.Open("sqlite", store.DSN(opts.DBPath, "_txlock=immediate"))
	if err != nil {
		return rep, fmt.Errorf("import: open destination: %w", err)
	}
	defer dst.Close()
	dst.SetMaxOpenConns(1)

	err = func() error {
		tx, err := dst.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		imp.tx = tx
		if err := imp.copyAll(ctx); err != nil {
			_ = tx.Rollback()
			return err
		}
		for _, q := range []string{
			`INSERT INTO messages_fts(messages_fts) VALUES ('rebuild')`,
			`INSERT INTO media_fts(media_fts) VALUES ('rebuild')`,
		} {
			if _, err := tx.ExecContext(ctx, q); err != nil {
				_ = tx.Rollback()
				return fmt.Errorf("rebuild search index: %w", err)
			}
		}
		return tx.Commit()
	}()
	if err != nil {
		media.rollback(log)
		return rep, fmt.Errorf("import: %w", err)
	}
	media.fill(&rep)
	rep.Duration = time.Since(start)
	log.Info("import finished", "messages", rep.Tables["messages"], "rawRefused", rep.RawRefused,
		"files", rep.Files, "mediaMissing", rep.MediaMissing, "durationMs", rep.Duration.Milliseconds())
	return rep, nil
}

// sqliteURIPath escapes a file path for an SQLite "file:" URI.
func sqliteURIPath(p string) string {
	r := strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23")
	return r.Replace(filepath.ToSlash(p))
}

// snapshotSource copies the source database into snapPath with VACUUM INTO, from a
// read-only connection, and returns the source schema version. It refuses sources older
// than MinSourceSchema.
func snapshotSource(ctx context.Context, srcDB, snapPath string) (int, error) {
	dsn := "file:" + sqliteURIPath(srcDB) + "?mode=ro&_pragma=busy_timeout(5000)"
	src, err := sql.Open("sqlite", dsn)
	if err != nil {
		return 0, fmt.Errorf("import: open source: %w", err)
	}
	defer src.Close()
	src.SetMaxOpenConns(1)

	var version int
	if err := src.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return 0, fmt.Errorf("import: read source schema version: %w", err)
	}
	if version < MinSourceSchema {
		return version, fmt.Errorf("%w: the source database is at schema version %d and the importer needs %d; "+
			"start the earlier bridge once (it migrates the database at boot) and run the import again",
			ErrSourceTooOld, version, MinSourceSchema)
	}
	if _, err := src.ExecContext(ctx, "VACUUM INTO ?", snapPath); err != nil {
		return version, fmt.Errorf("import: snapshot source: %w", err)
	}
	return version, nil
}

// importedTables are the destination tables that must be empty before an import.
var importedTables = tableOrder

// checkDestinationEmpty refuses a destination database that already holds rows in any
// imported table. A missing file, or one without those tables yet, is empty.
func checkDestinationEmpty(ctx context.Context, dbPath string) error {
	if _, err := os.Stat(dbPath); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("import: destination: %w", err)
	}
	dsn := "file:" + sqliteURIPath(dbPath) + "?mode=ro&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return fmt.Errorf("import: open destination: %w", err)
	}
	defer db.Close()
	for _, t := range importedTables {
		var exists int
		if err := db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, t).Scan(&exists); err != nil {
			return fmt.Errorf("import: inspect destination: %w", err)
		}
		if exists == 0 {
			continue
		}
		var any int
		if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM "`+t+`")`).Scan(&any); err != nil {
			return fmt.Errorf("import: inspect destination: %w", err)
		}
		if any != 0 {
			return fmt.Errorf("%w: table %s of %s already has rows; import into a new state folder",
				ErrDestinationNotEmpty, t, dbPath)
		}
	}
	return nil
}

// prepareDestination creates (if needed) and migrates the destination database.
func prepareDestination(dbPath string) error {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return fmt.Errorf("import: destination folder: %w", err)
	}
	s, err := store.Open(dbPath)
	if err != nil {
		return fmt.Errorf("import: open destination: %w", err)
	}
	if err := s.Migrate(); err != nil {
		_ = s.Close()
		return fmt.Errorf("import: migrate destination: %w", err)
	}
	return s.Close()
}

// importer carries the state of one run.
type importer struct {
	src   *sql.DB
	tx    *sql.Tx // nil on a dry run
	media *mediaMover
	rep   *Report
	log   *slog.Logger
}

// tableSpec is a table and the columns it brings, in the schema of migration 6.
type tableSpec struct {
	name string
	cols []string
	// fix adjusts a row before it is inserted.
	fix func(ctx context.Context, imp *importer, row []any) error
}

// tableSpecs lists every imported table in order: messages before media, because media
// rows may update messages.media_state.
var tableSpecs = []tableSpec{
	{name: "chats", cols: []string{"jid", "name", "is_group", "last_message_at", "unread_count"}},
	{name: "messages", cols: []string{"id", "chat_jid", "sender_jid", "sender_name", "from_me", "ts", "type",
		"text", "caption", "view_once", "quoted_text", "has_media", "media_state", "raw_json",
		"edited_at", "deleted_at"}, fix: fixMessage},
	{name: "contacts", cols: []string{"jid", "push_name", "alias", "phone_jid", "last_inbound_at", "last_outbound_at"}},
	{name: "group_participants", cols: []string{"group_jid", "jid", "phone_jid", "name", "is_admin", "updated_at"}},
	{name: "media", cols: []string{"message_id", "kind", "mime", "path", "bytes", "duration_ms", "transcript",
		"frames_json", "view_once", "error", "processed_at"}, fix: fixMedia},
	{name: "drafts", cols: []string{"confirm_token", "chat_jid", "payload_json", "agent", "trace_id",
		"created_at", "expires_at", "status"}, fix: fixDraft},
	{name: "sends", cols: []string{"send_id", "chat_jid", "agent", "trace_id", "started_at", "finished_at",
		"stage", "bubbles_total", "bubbles_sent", "cancelled", "message_ids_json", "first_contact"}},
	{name: "audit", cols: []string{"id", "ts", "trace_id", "agent", "action", "chat_jid", "outcome", "detail_json"}},
	{name: "metrics_calls", cols: []string{"id", "ts", "trace_id", "agent", "tool", "duration_ms", "status", "error"}},
}

// copyAll imports every table.
func (imp *importer) copyAll(ctx context.Context) error {
	for _, spec := range tableSpecs {
		n, err := imp.copyTable(ctx, spec)
		if err != nil {
			return fmt.Errorf("table %s: %w", spec.name, err)
		}
		imp.rep.Tables[spec.name] = n
		imp.log.Info("table imported", "table", spec.name, "rows", n, "dryRun", imp.tx == nil)
	}
	return nil
}

// copyTable reads every row of a table from the snapshot, fixes it and inserts it into
// the destination (when not a dry run). It returns how many rows it handled.
func (imp *importer) copyTable(ctx context.Context, spec tableSpec) (int, error) {
	cols := strings.Join(spec.cols, ", ")
	rows, err := imp.src.QueryContext(ctx, `SELECT `+cols+` FROM `+spec.name+` ORDER BY rowid`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()

	var insert *sql.Stmt
	if imp.tx != nil {
		insert, err = imp.tx.PrepareContext(ctx,
			`INSERT INTO `+spec.name+` (`+cols+`) VALUES (`+strings.TrimSuffix(strings.Repeat("?, ", len(spec.cols)), ", ")+`)`)
		if err != nil {
			return 0, err
		}
		defer insert.Close()
	}

	n := 0
	vals := make([]any, len(spec.cols))
	ptrs := make([]any, len(spec.cols))
	for rows.Next() {
		if n%1000 == 0 {
			if err := ctx.Err(); err != nil {
				return n, err
			}
		}
		for i := range vals {
			vals[i] = nil
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return n, err
		}
		if spec.fix != nil {
			if err := spec.fix(ctx, imp, vals); err != nil {
				return n, err
			}
		}
		if insert != nil {
			if _, err := insert.ExecContext(ctx, vals...); err != nil {
				return n, err
			}
		}
		n++
	}
	return n, rows.Err()
}

// asString reads a TEXT column value; ok is false for NULL.
func asString(v any) (string, bool) {
	switch t := v.(type) {
	case string:
		return t, true
	case []byte:
		return string(t), true
	}
	return "", false
}

// Column positions used by the fix functions.
const (
	msgID      = 0
	msgRawJSON = 13

	draftStatus = 7

	mediaMessageID = 0
	mediaPath      = 3
	mediaBytes     = 4
	mediaFrames    = 7
	mediaError     = 9
)

// fixMessage converts raw_json from Baileys JSON into WebMessageInfo protojson. A row
// that cannot be converted keeps everything else and gets raw_json NULL.
func fixMessage(_ context.Context, imp *importer, row []any) error {
	raw, ok := asString(row[msgRawJSON])
	if !ok || raw == "" {
		row[msgRawJSON] = nil
		return nil
	}
	converted, err := rawmsg.FromBaileys(raw)
	if err != nil {
		id, _ := asString(row[msgID])
		imp.rep.RawRefused++
		if len(imp.rep.RawRefusedIDs) < maxRefusedIDs {
			imp.rep.RawRefusedIDs = append(imp.rep.RawRefusedIDs, id)
		}
		imp.log.Warn("raw message refused; kept without raw_json", "messageId", id, "error", err.Error())
		row[msgRawJSON] = nil
		return nil
	}
	row[msgRawJSON] = converted
	return nil
}

// fixDraft turns a pending draft into an expired one: a confirm token never arrives alive.
func fixDraft(_ context.Context, imp *importer, row []any) error {
	if status, _ := asString(row[draftStatus]); status == "pending" {
		row[draftStatus] = "expired"
		imp.rep.DraftsExpired++
	}
	return nil
}

// fixMedia transfers the files of a media row and rewrites path and frames_json. A
// missing (or refused) main file leaves the row marked as pruned, the way retention marks
// it, and its message back to media_state pending.
func fixMedia(ctx context.Context, imp *importer, row []any) error {
	id, _ := asString(row[mediaMessageID])
	path, _ := asString(row[mediaPath])
	framesRaw, hasFrames := asString(row[mediaFrames])

	pruned := false
	if path != "" {
		newPath, ok, err := imp.media.transfer(path, id)
		if err != nil {
			return err
		}
		if ok {
			row[mediaPath] = newPath
			if err := imp.media.transferTranscript(path, id); err != nil {
				return err
			}
		} else {
			pruned = true
		}
	}

	if hasFrames && !pruned {
		frames, err := parseFrames(framesRaw)
		if err != nil {
			imp.log.Warn("invalid frames_json; frames dropped", "messageId", id)
			frames = nil
		}
		out := make([]string, 0, len(frames))
		for _, f := range frames {
			newPath, ok, err := imp.media.transfer(f, id)
			if err != nil {
				return err
			}
			if ok {
				out = append(out, newPath)
			}
		}
		encoded, err := encodeFrames(out)
		if err != nil {
			return err
		}
		row[mediaFrames] = encoded
	}

	if pruned {
		row[mediaPath] = ""
		row[mediaBytes] = int64(0)
		row[mediaFrames] = "[]"
		row[mediaError] = "PRUNED"
		if imp.tx != nil {
			if _, err := imp.tx.ExecContext(ctx,
				`UPDATE messages SET media_state = 'pending' WHERE id = ?`, id); err != nil {
				return err
			}
		}
	}
	return nil
}
