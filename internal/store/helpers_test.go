package store

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

// openTest opens and migrates a store in a temporary folder.
func openTest(t *testing.T) *Store {
	t.Helper()
	return openAt(t, filepath.Join(t.TempDir(), "wa.db"))
}

// openAt opens and migrates a store at path, closing it at the end of the test.
func openAt(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.Migrate(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return s
}

// rawExec runs SQL on a database file with a plain connection (to fake legacy states).
func rawExec(t *testing.T, path, query string) {
	t.Helper()
	db, err := sql.Open("sqlite", DSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(query); err != nil {
		t.Fatalf("raw exec: %v", err)
	}
}

// must panics on error (failing the test) and returns v.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// ok fails the test on error.
func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// textMsg is a minimal received text message.
func textMsg(id, chat string, sender *string, text string, ts int64) domain.StoredMessage {
	return domain.StoredMessage{
		ID: id, ChatJID: chat, SenderJID: sender, SenderName: domain.Ptr("Ana"), FromMe: sender == nil,
		TS: ts, Type: domain.TypeText, Text: domain.Ptr(text), MediaState: domain.MediaNone,
	}
}

// str dereferences an optional string for comparisons ("<nil>" for nil).
func str(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}
