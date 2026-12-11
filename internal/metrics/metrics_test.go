package metrics

import (
	"errors"
	"io"
	"log/slog"
	"reflect"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

// fakeStore keeps calls and audits in memory, newest first like the real store.
type fakeStore struct {
	mu     sync.Mutex
	calls  []domain.CallRecord
	audits []domain.AuditEvent
	fail   bool
}

func (f *fakeStore) InsertCall(c domain.CallRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("disk full")
	}
	f.calls = append([]domain.CallRecord{c}, f.calls...)
	return nil
}

func (f *fakeStore) RecentCalls(limit int) ([]domain.CallRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]domain.CallRecord(nil), f.calls[:min(limit, len(f.calls))]...), nil
}

func (f *fakeStore) CallsSince(since int64) ([]domain.CallRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []domain.CallRecord
	for _, c := range f.calls {
		if c.TS >= since {
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].TS > out[j].TS })
	return out, nil
}

func (f *fakeStore) RecentErrorCalls(since int64, limit int) ([]domain.CallRecord, error) {
	all, _ := f.CallsSince(since)
	var out []domain.CallRecord
	for _, c := range all {
		if c.Status == domain.CallError && len(out) < limit {
			out = append(out, c)
		}
	}
	return out, nil
}

func (f *fakeStore) AuditSince(since int64) ([]domain.AuditEvent, error) {
	var out []domain.AuditEvent
	for _, a := range f.audits {
		if a.TS >= since {
			out = append(out, a)
		}
	}
	return out, nil
}

// count returns how many calls reached the store.
func (f *fakeStore) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestPercentile(t *testing.T) {
	cases := []struct {
		in   []int64
		p    float64
		want float64
	}{
		{nil, 50, 0},
		{[]int64{7}, 95, 7},
		{[]int64{10, 20}, 50, 15},
		{[]int64{1, 2, 3, 4}, 95, 3.85},
		{[]int64{10, 20, 30}, 50, 20},
	}
	for _, c := range cases {
		if got := percentile(c.in, c.p); got < c.want-1e-9 || got > c.want+1e-9 {
			t.Errorf("percentile(%v, %v) = %v, want %v", c.in, c.p, got, c.want)
		}
	}
}

func TestBucketSize(t *testing.T) {
	cases := map[int64]int64{
		60 * 60 * 1000:       5 * 60 * 1000,
		twoHoursMs:           5 * 60 * 1000,
		24 * 60 * 60 * 1000:  60 * 60 * 1000,
		7 * 24 * 3600 * 1000: 24 * 60 * 60 * 1000,
	}
	for window, want := range cases {
		if got := bucketSizeMs(window); got != want {
			t.Errorf("bucketSizeMs(%d) = %d", window, got)
		}
	}
}

func TestBufferFlushesOnThresholdAndTimer(t *testing.T) {
	f := &fakeStore{}
	m := New(f, quiet)
	for i := 0; i < flushThreshold-1; i++ {
		m.RecordCall(domain.CallRecord{TS: int64(i), Agent: "a", Tool: "t", Status: domain.CallOK})
	}
	if f.count() != 0 {
		t.Fatalf("flushed before threshold")
	}
	m.RecordCall(domain.CallRecord{Agent: "a", Tool: "t", Status: domain.CallOK})
	if f.count() != flushThreshold {
		t.Fatalf("threshold flush: %d", f.count())
	}

	m.RecordCall(domain.CallRecord{Agent: "a", Tool: "t", Status: domain.CallOK})
	deadline := time.Now().Add(3 * time.Second)
	for f.count() != flushThreshold+1 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if f.count() != flushThreshold+1 {
		t.Fatalf("timer flush: %d", f.count())
	}

	m.RecordCall(domain.CallRecord{Agent: "a", Tool: "t", Status: domain.CallOK})
	if got, _ := m.RecentCalls(100); len(got) != flushThreshold+2 {
		t.Fatalf("RecentCalls flushes the buffer first: %d", len(got))
	}
	m.Close()
}

func TestRecordCallNeverFails(t *testing.T) {
	f := &fakeStore{fail: true}
	m := New(f, quiet)
	m.RecordCall(domain.CallRecord{Agent: "a"})
	m.Flush()
	if got, err := m.RecentCalls(10); err != nil || got == nil {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestRecentErrorCallsMatchesSummaryWindow(t *testing.T) {
	f := &fakeStore{}
	m := New(f, quiet)
	now := time.UnixMilli(10_000)
	m.now = func() time.Time { return now }
	m.RecordCall(domain.CallRecord{TS: 1_000, Tool: "wa_media", Status: domain.CallError})
	m.RecordCall(domain.CallRecord{TS: 8_000, Tool: "wa_search", Status: domain.CallOK})
	m.RecordCall(domain.CallRecord{TS: 8_500, Tool: "wa_send_text", Status: domain.CallDenied})
	m.RecordCall(domain.CallRecord{TS: 9_000, Tool: "wa_react", Status: domain.CallError})
	got, err := m.RecentErrorCalls(5_000, 10)
	if err != nil || len(got) != 1 || got[0].Tool != "wa_react" {
		t.Fatalf("got %+v, %v", got, err)
	}
	sum, err := m.Summary(5_000)
	if err != nil || sum.Totals.Errors != len(got) {
		t.Fatalf("summary errors %d, list %d (%v)", sum.Totals.Errors, len(got), err)
	}
}

func TestConcurrentRecordCall(t *testing.T) {
	f := &fakeStore{}
	m := New(f, quiet)
	var wg sync.WaitGroup
	for g := 0; g < 10; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 37; i++ {
				m.RecordCall(domain.CallRecord{Agent: "a", Tool: "t", Status: domain.CallOK})
			}
		}()
	}
	wg.Wait()
	m.Close()
	if f.count() != 370 {
		t.Fatalf("lost calls: %d", f.count())
	}
}

func TestSummary(t *testing.T) {
	now := int64(10 * 3_600_000)
	window := int64(3_600_000)
	f := &fakeStore{}
	calls := []domain.CallRecord{
		{TS: now - 100, Agent: "a", Tool: "wa_read_messages", DurationMs: 10, Status: domain.CallOK},
		{TS: now - 200, Agent: "a", Tool: "wa_read_messages", DurationMs: 20, Status: domain.CallOK},
		{TS: now - 300, Agent: "a", Tool: "wa_send_text", DurationMs: 30, Status: domain.CallError},
		{TS: now - 400, Agent: "b", Tool: "wa_send_text", DurationMs: 5, Status: domain.CallOK},
		{TS: now - window - 10, Agent: "a", Tool: "wa_list_chats", DurationMs: 1, Status: domain.CallOK},
	}
	for _, c := range calls {
		_ = f.InsertCall(c)
	}
	f.audits = []domain.AuditEvent{
		{TS: now - 50, Agent: "c", Action: domain.AuditSendCompleted, Outcome: domain.CallOK},
		{TS: now - 60, Agent: "b", Action: domain.AuditSendCompleted, Outcome: domain.CallOK},
		{TS: now - 70, Agent: "b", Action: domain.AuditSendCompleted, Outcome: domain.CallError},
		{TS: now - 80, Agent: "b", Action: domain.AuditSendCancelled, Outcome: domain.CallOK},
		{TS: now - 90, Agent: "b", Action: domain.AuditSendBlocked, Outcome: domain.CallDenied},
		{TS: now - 95, Agent: "b", Action: domain.AuditMediaMaterialized, Outcome: domain.CallOK},
		{TS: now - window - 5, Agent: "b", Action: domain.AuditSendCompleted, Outcome: domain.CallOK},
	}
	m := New(f, quiet)
	m.now = func() time.Time { return time.UnixMilli(now) }

	s, err := m.Summary(window)
	if err != nil {
		t.Fatal(err)
	}
	if s.Session.State != domain.SessionClose || s.Session.LastError == nil {
		t.Fatalf("no provider: %+v", s.Session)
	}
	wantTotals := domain.MetricsTotals{Calls: 4, Errors: 1, Sends: 2, Cancels: 1, Blocked: 1, MediaProcessed: 1, MessagesRead: 2}
	if s.Totals != wantTotals {
		t.Fatalf("totals = %+v", s.Totals)
	}
	if s.PreviousTotals != (domain.MetricsTotals{Calls: 1, Sends: 1}) {
		t.Fatalf("previous = %+v", s.PreviousTotals)
	}
	if len(s.ByAgent) != 3 || s.ByAgent[0].Agent != "a" || s.ByAgent[0].Calls != 3 || s.ByAgent[0].Errors != 1 ||
		s.ByAgent[0].P50Ms != 20 || s.ByAgent[0].P95Ms != 29 || *s.ByAgent[0].LastCallAt != now-100 {
		t.Fatalf("byAgent[0] = %+v", s.ByAgent[0])
	}
	if s.ByAgent[1].Agent != "b" || s.ByAgent[1].Sends != 1 || s.ByAgent[2].Agent != "c" || s.ByAgent[2].LastCallAt != nil || s.ByAgent[2].Sends != 1 {
		t.Fatalf("byAgent = %+v", s.ByAgent)
	}
	var tools []string
	for _, tm := range s.ByTool {
		tools = append(tools, tm.Tool)
	}
	if !reflect.DeepEqual(tools, []string{"wa_read_messages", "wa_send_text"}) || s.ByTool[1].Errors != 1 {
		t.Fatalf("byTool = %+v", s.ByTool)
	}
	if len(s.Timeline) != 13 {
		t.Fatalf("5 minute buckets over an hour, both ends included: %d", len(s.Timeline))
	}
	last := s.Timeline[len(s.Timeline)-1]
	if last.Calls != 0 {
		t.Fatalf("bucket at now is empty: %+v", last)
	}
	prev := s.Timeline[len(s.Timeline)-2]
	if prev.Calls != 4 || prev.Errors != 1 || prev.Sends != 2 {
		t.Fatalf("bucket before now: %+v", prev)
	}

	m.SetSessionProvider(func() domain.SessionState { return domain.SessionState{State: domain.SessionOpen} })
	if s, _ := m.Summary(window); s.Session.State != domain.SessionOpen {
		t.Fatalf("provider ignored")
	}
}

func TestSummaryEmptyListsAreNotNil(t *testing.T) {
	m := New(&fakeStore{}, quiet)
	s, err := m.Summary(3_600_000)
	if err != nil {
		t.Fatal(err)
	}
	if s.ByAgent == nil || s.ByTool == nil || s.Timeline == nil {
		t.Fatalf("nil list in %+v", s)
	}
}
