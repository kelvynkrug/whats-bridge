package audit

import (
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

type fakeStore struct {
	events []domain.AuditEvent
	fail   bool
}

func (f *fakeStore) InsertAudit(e domain.AuditEvent) error {
	if f.fail {
		return errors.New("disk full")
	}
	f.events = append(f.events, e)
	return nil
}

func (f *fakeStore) RecentAudit(limit int) ([]domain.AuditEvent, error) {
	return f.events[:min(limit, len(f.events))], nil
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestRecordSanitizesDetail(t *testing.T) {
	f := &fakeStore{}
	a := New(f, quiet)
	err := a.Record(domain.AuditEvent{TS: 1, Action: domain.AuditSendConfirmed, Outcome: domain.CallOK, Detail: map[string]any{
		"Token": "secret", "authorization": "Bearer x", "creds": 1, "apiKey": "k", "PASSWORD": "p",
		"text": "olá 😀", "Text": nil, "bubbles": 2,
	}})
	if err != nil {
		t.Fatal(err)
	}
	d := f.events[0].Detail
	for _, k := range []string{"Token", "authorization", "creds", "apiKey", "PASSWORD"} {
		if d[k] != "<redacted>" {
			t.Errorf("%s = %v", k, d[k])
		}
	}
	if d["text"] != "<6 chars>" {
		t.Errorf("text length counts UTF-16 units like JavaScript: %v", d["text"])
	}
	if d["Text"] != "<null>" || d["bubbles"] != 2 {
		t.Errorf("detail = %v", d)
	}
}

func TestRecordTruncatesLargeDetail(t *testing.T) {
	f := &fakeStore{}
	a := New(f, quiet)
	big := strings.Repeat("ç", 3000)
	if err := a.Record(domain.AuditEvent{Detail: map[string]any{"payload": big}}); err != nil {
		t.Fatal(err)
	}
	d := f.events[0].Detail
	if d["truncated"] != true || d["originalBytes"] != len(`{"payload":""}`)+len(big) {
		t.Fatalf("detail = %v", d["originalBytes"])
	}
	preview := d["preview"].(string)
	if len(preview) > maxDetailBytes || !strings.HasPrefix(preview, `{"payload":"ççç`) {
		t.Fatalf("preview len %d", len(preview))
	}

	small := map[string]any{"a": "<b>"}
	if got := limitDetailSize(small, maxDetailBytes); got["a"] != "<b>" || got["truncated"] != nil {
		t.Fatalf("small detail untouched: %v", got)
	}
}

func TestRecordPropagatesStoreErrors(t *testing.T) {
	a := New(&fakeStore{fail: true}, quiet)
	if err := a.Record(domain.AuditEvent{TraceID: "t", Action: domain.AuditSendFailed}); err == nil {
		t.Fatal("audit write failures must reach the caller")
	}
}

func TestRecentNeverNil(t *testing.T) {
	a := New(&fakeStore{}, quiet)
	got, err := a.Recent(10)
	if err != nil || got == nil {
		t.Fatalf("got %v, %v", got, err)
	}
}
