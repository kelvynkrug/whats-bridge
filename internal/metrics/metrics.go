// Package metrics records every tool and route call in metrics_calls and aggregates them
// into the dashboard's MetricsSummary.
//
// RecordCall runs on every HTTP response, so it is cheap and never fails: calls are
// buffered in memory and flushed every 500ms or every 50 records, with a final flush on
// Close.
package metrics

import (
	"log/slog"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

const (
	// flushInterval is the longest a call waits in the buffer.
	flushInterval = 500 * time.Millisecond
	// flushThreshold is the buffer size that forces an immediate flush.
	flushThreshold = 50

	twoHoursMs       = int64(2 * 60 * 60 * 1000)
	fortyEightHourMs = int64(48 * 60 * 60 * 1000)
)

// Store is what Metrics needs from the store.
type Store interface {
	InsertCall(c domain.CallRecord) error
	RecentCalls(limit int) ([]domain.CallRecord, error)
	CallsSince(since int64) ([]domain.CallRecord, error)
	RecentErrorCalls(since int64, limit int) ([]domain.CallRecord, error)
	AuditSince(since int64) ([]domain.AuditEvent, error)
}

// Metrics collects and aggregates usage metrics. It is safe for concurrent use.
type Metrics struct {
	store Store
	log   *slog.Logger
	now   func() time.Time

	mu              sync.Mutex
	buffer          []domain.CallRecord
	timer           *time.Timer
	sessionProvider func() domain.SessionState

	// flushMu serializes flushes so records reach the store in order.
	flushMu sync.Mutex
}

// New creates the metrics collector. log may be nil.
func New(store Store, log *slog.Logger) *Metrics {
	if log == nil {
		log = slog.Default()
	}
	return &Metrics{store: store, log: log, now: time.Now}
}

// SetSessionProvider registers who knows the real session state; Summary().Session is only
// honest after this.
func (m *Metrics) SetSessionProvider(fn func() domain.SessionState) {
	m.mu.Lock()
	m.sessionProvider = fn
	m.mu.Unlock()
}

// RecordCall buffers one call. It never fails: a metrics failure must not break a route.
func (m *Metrics) RecordCall(c domain.CallRecord) {
	m.mu.Lock()
	m.buffer = append(m.buffer, c)
	full := len(m.buffer) >= flushThreshold
	if !full && m.timer == nil {
		m.timer = time.AfterFunc(flushInterval, m.Flush)
	}
	m.mu.Unlock()
	if full {
		m.Flush()
	}
}

// Flush writes the pending buffer to the store; failures are logged, never returned.
func (m *Metrics) Flush() {
	m.flushMu.Lock()
	defer m.flushMu.Unlock()

	m.mu.Lock()
	if m.timer != nil {
		m.timer.Stop()
		m.timer = nil
	}
	pending := m.buffer
	m.buffer = nil
	m.mu.Unlock()

	for _, c := range pending {
		if err := m.store.InsertCall(c); err != nil {
			m.log.Error("metrics: failed to store call", "error", err, "tool", c.Tool)
		}
	}
}

// Close flushes what is still buffered. Call it on shutdown.
func (m *Metrics) Close() { m.Flush() }

// RecentCalls lists the latest calls, newest first, including what was only buffered.
func (m *Metrics) RecentCalls(limit int) ([]domain.CallRecord, error) {
	m.Flush()
	calls, err := m.store.RecentCalls(limit)
	return domain.NonNil(calls), err
}

// RecentErrorCalls lists the latest calls with status "error" in the last windowMs, newest
// first: the same calls the errors total of Summary(windowMs) counts.
func (m *Metrics) RecentErrorCalls(windowMs int64, limit int) ([]domain.CallRecord, error) {
	m.Flush()
	calls, err := m.store.RecentErrorCalls(m.now().UnixMilli()-windowMs, limit)
	return domain.NonNil(calls), err
}

// Summary builds the MetricsSummary for the window, in the shape the dashboard consumes.
func (m *Metrics) Summary(windowMs int64) (domain.MetricsSummary, error) {
	m.Flush()
	generatedAt := m.now().UnixMilli()
	since := generatedAt - windowMs

	// One query covers the current and the previous window (for the dashboard deltas).
	callsBoth, err := m.store.CallsSince(since - windowMs)
	if err != nil {
		return domain.MetricsSummary{}, err
	}
	auditsBoth, err := m.store.AuditSince(since - windowMs)
	if err != nil {
		return domain.MetricsSummary{}, err
	}
	var calls, prevCalls []domain.CallRecord
	for _, c := range callsBoth {
		if c.TS >= since {
			calls = append(calls, c)
		} else {
			prevCalls = append(prevCalls, c)
		}
	}
	var audits, prevAudits []domain.AuditEvent
	for _, a := range auditsBoth {
		if a.TS >= since {
			audits = append(audits, a)
		} else {
			prevAudits = append(prevAudits, a)
		}
	}

	m.mu.Lock()
	provider := m.sessionProvider
	m.mu.Unlock()
	session := noSessionProvider()
	if provider != nil {
		session = provider()
	}

	return domain.MetricsSummary{
		WindowMs:       windowMs,
		GeneratedAt:    generatedAt,
		Totals:         computeTotals(calls, audits),
		PreviousTotals: computeTotals(prevCalls, prevAudits),
		ByAgent:        computeByAgent(calls, audits),
		ByTool:         computeByTool(calls),
		Timeline:       computeTimeline(calls, audits, since, generatedAt),
		Session:        session,
	}, nil
}

// noSessionProvider is an honest session state for when no provider was registered.
func noSessionProvider() domain.SessionState {
	return domain.SessionState{
		State:     domain.SessionClose,
		LastError: domain.Ptr("session provider not registered"),
	}
}

// bucketSizeMs is the timeline bucket size, adapted to the window.
func bucketSizeMs(windowMs int64) int64 {
	switch {
	case windowMs <= twoHoursMs:
		return 5 * 60 * 1000
	case windowMs <= fortyEightHourMs:
		return 60 * 60 * 1000
	}
	return 24 * 60 * 60 * 1000
}

// percentile computes a percentile by linear interpolation over an ascending list.
func percentile(sortedAsc []int64, p float64) float64 {
	switch len(sortedAsc) {
	case 0:
		return 0
	case 1:
		return float64(sortedAsc[0])
	}
	rank := p / 100 * float64(len(sortedAsc)-1)
	lowerIdx := int(math.Floor(rank))
	upperIdx := int(math.Ceil(rank))
	lower := float64(sortedAsc[lowerIdx])
	upper := float64(sortedAsc[upperIdx])
	return lower + (upper-lower)*(rank-float64(lowerIdx))
}

// percentileMs is percentile rounded to whole milliseconds (the contract field is integer).
func percentileMs(durations []int64, p float64) float64 {
	return percentile(durations, p)
}

// sortedDurations returns the calls' durations in ascending order.
func sortedDurations(calls []domain.CallRecord) []int64 {
	d := make([]int64, len(calls))
	for i, c := range calls {
		d[i] = c.DurationMs
	}
	sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
	return d
}

// isCompletedSend reports whether an audit event is a successful send.
func isCompletedSend(a domain.AuditEvent) bool {
	return a.Action == domain.AuditSendCompleted && a.Outcome == domain.CallOK
}

// computeTotals aggregates the window. MessagesRead is an approximation: it counts
// successful wa_read_messages calls, not the messages returned (that lives in the route).
func computeTotals(calls []domain.CallRecord, audits []domain.AuditEvent) domain.MetricsTotals {
	var t domain.MetricsTotals
	t.Calls = len(calls)
	for _, c := range calls {
		if c.Status == domain.CallError {
			t.Errors++
		}
		if c.Tool == "wa_read_messages" && c.Status == domain.CallOK {
			t.MessagesRead++
		}
	}
	for _, a := range audits {
		switch {
		case isCompletedSend(a):
			t.Sends++
		case a.Action == domain.AuditSendCancelled:
			t.Cancels++
		case a.Action == domain.AuditSendBlocked:
			t.Blocked++
		case a.Action == domain.AuditMediaMaterialized:
			t.MediaProcessed++
		}
	}
	return t
}

// computeByAgent aggregates calls, errors, sends and latency percentiles per agent.
func computeByAgent(calls []domain.CallRecord, audits []domain.AuditEvent) []domain.AgentMetrics {
	var agents []string
	seen := map[string]bool{}
	add := func(a string) {
		if !seen[a] {
			seen[a] = true
			agents = append(agents, a)
		}
	}
	for _, c := range calls {
		add(c.Agent)
	}
	for _, a := range audits {
		add(a.Agent)
	}

	out := make([]domain.AgentMetrics, 0, len(agents))
	for _, agent := range agents {
		var agentCalls []domain.CallRecord
		am := domain.AgentMetrics{Agent: agent}
		for _, c := range calls {
			if c.Agent != agent {
				continue
			}
			agentCalls = append(agentCalls, c)
			if c.Status == domain.CallError {
				am.Errors++
			}
			if am.LastCallAt == nil || c.TS > *am.LastCallAt {
				am.LastCallAt = domain.Ptr(c.TS)
			}
		}
		for _, a := range audits {
			if a.Agent == agent && isCompletedSend(a) {
				am.Sends++
			}
		}
		am.Calls = len(agentCalls)
		d := sortedDurations(agentCalls)
		am.P50Ms = percentileMs(d, 50)
		am.P95Ms = percentileMs(d, 95)
		out = append(out, am)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Calls > out[j].Calls })
	return out
}

// computeByTool aggregates calls, errors and p95 per tool.
func computeByTool(calls []domain.CallRecord) []domain.ToolMetrics {
	var tools []string
	byTool := map[string][]domain.CallRecord{}
	for _, c := range calls {
		if _, ok := byTool[c.Tool]; !ok {
			tools = append(tools, c.Tool)
		}
		byTool[c.Tool] = append(byTool[c.Tool], c)
	}
	out := make([]domain.ToolMetrics, 0, len(tools))
	for _, tool := range tools {
		tc := byTool[tool]
		tm := domain.ToolMetrics{Tool: tool, Calls: len(tc), P95Ms: percentileMs(sortedDurations(tc), 95)}
		for _, c := range tc {
			if c.Status == domain.CallError {
				tm.Errors++
			}
		}
		out = append(out, tm)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Calls > out[j].Calls })
	return out
}

// computeTimeline builds the time series with adaptive buckets, empty buckets included.
func computeTimeline(calls []domain.CallRecord, audits []domain.AuditEvent, since, now int64) []domain.TimelineBucket {
	bucketMs := bucketSizeMs(now - since)
	floorTo := func(ts int64) int64 { return int64(math.Floor(float64(ts)/float64(bucketMs))) * bucketMs }
	start := floorTo(since)
	end := floorTo(now)

	out := make([]domain.TimelineBucket, 0, (end-start)/bucketMs+1)
	index := map[int64]int{}
	for ts := start; ts <= end; ts += bucketMs {
		index[ts] = len(out)
		out = append(out, domain.TimelineBucket{BucketTS: ts})
	}
	for _, c := range calls {
		i, ok := index[floorTo(c.TS)]
		if !ok {
			continue
		}
		out[i].Calls++
		if c.Status == domain.CallError {
			out[i].Errors++
		}
	}
	for _, a := range audits {
		if !isCompletedSend(a) {
			continue
		}
		if i, ok := index[floorTo(a.TS)]; ok {
			out[i].Sends++
		}
	}
	return out
}
