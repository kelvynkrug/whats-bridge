package store

import (
	"strconv"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

// RecentErrorCalls lists the latest calls with status "error" since since, newest first.
// Denied calls stay out, the same rule as the errors total of the metrics summary.
func (s *Store) RecentErrorCalls(since int64, limit int) ([]domain.CallRecord, error) {
	return s.queryCalls(`SELECT id, ts, trace_id, agent, tool, duration_ms, status, error
       FROM metrics_calls WHERE status = 'error' AND ts >= ? ORDER BY ts DESC LIMIT `+strconv.Itoa(limit), since)
}
