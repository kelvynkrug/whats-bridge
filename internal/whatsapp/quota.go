package whatsapp

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

// MEX query ids, the same Baileys uses (lib/Types/Mex.js). They are WhatsApp internals
// and may change; a failing query degrades to the local limits.
const (
	// MessageCappingQueryID is MESSAGE_CAPPING_INFO: the new-conversation quota.
	MessageCappingQueryID = "24503548349331633"
	// ReachoutTimelockQueryID is REACHOUT_TIMELOCK: the account's reachout restriction.
	ReachoutTimelockQueryID = "23983697327930364"
)

// NewChatQuota asks WhatsApp how many new conversations the account may still start in
// the current cycle. It returns nil when the cycle already ended. whatsmeow drops the
// capping notification Baileys used, so the gate asks on demand before confirming a first
// contact.
func (c *Conn) NewChatQuota(ctx context.Context) (*domain.NewChatQuota, error) {
	cl, err := c.requireClient()
	if err != nil {
		c.setQuota(nil, false)
		return nil, err
	}
	data, err := cl.SendMexIQ(ctx, MessageCappingQueryID, map[string]any{
		"input": map[string]any{"type": "INDIVIDUAL_NEW_CHAT_MSG"},
	})
	if err != nil {
		c.setQuota(nil, false)
		return nil, err
	}
	var wrapper map[string]map[string]any
	if err := json.Unmarshal(data, &wrapper); err != nil {
		c.setQuota(nil, false)
		return nil, err
	}
	info, ok := wrapper["xwa2_message_capping_info"]
	if !ok || info == nil {
		c.setQuota(nil, false)
		return nil, errors.New("unexpected message capping response")
	}
	q := ToNewChatQuota(info, c.nowMs())
	c.setQuota(&q, true)
	c.log.Info("WhatsApp new chat quota fetched", "used", q.Used, "total", q.Total, "status", q.Status)
	if q.CycleEndsAt != nil && *q.CycleEndsAt <= c.nowMs() {
		return nil, nil
	}
	return &q, nil
}

func (c *Conn) setQuota(q *domain.NewChatQuota, known bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.quota = q
	c.quotaKnown = known
}

// LastNewChatQuota is the result of the last NewChatQuota call, for the status page. ok is
// false when the quota is unknown: never asked, or the last query failed. A quota whose
// cycle ended is nil with ok true.
func (c *Conn) LastNewChatQuota() (quota *domain.NewChatQuota, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.quotaKnown {
		return nil, false
	}
	if c.quota == nil || (c.quota.CycleEndsAt != nil && *c.quota.CycleEndsAt <= c.nowMs()) {
		return nil, true
	}
	q := *c.quota
	return &q, true
}

// ToNewChatQuota normalizes a message capping payload: numbers come as numbers or text,
// and the cycle end in seconds or milliseconds.
func ToNewChatQuota(info map[string]any, receivedAt int64) domain.NewChatQuota {
	q := domain.NewChatQuota{ReceivedAt: receivedAt}
	if n, ok := quotaNumber(info["total_quota"]); ok {
		q.Total = domain.Ptr(int(n))
	}
	if n, ok := quotaNumber(info["used_quota"]); ok {
		q.Used = domain.Ptr(int(n))
	}
	if s, ok := info["capping_status"].(string); ok {
		q.Status = domain.Ptr(s)
	}
	if n, ok := quotaNumber(info["cycle_end_timestamp"]); ok {
		end := int64(n)
		if n < 1e12 {
			end = int64(n * 1000)
		}
		q.CycleEndsAt = &end
	}
	return q
}

func quotaNumber(v any) (float64, bool) {
	var n float64
	switch t := v.(type) {
	case float64:
		n = t
	case json.Number:
		f, err := t.Float64()
		if err != nil {
			return 0, false
		}
		n = f
	case string:
		if strings.TrimSpace(t) == "" {
			return 0, false
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		if err != nil {
			return 0, false
		}
		n = f
	default:
		return 0, false
	}
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, false
	}
	return n, true
}

// ReachoutBlocked reports whether WhatsApp restricts the account from starting
// conversations (reachout timelock), and until when (epoch ms, nil when open ended). The
// gate treats it as a hard block for first contacts.
func (c *Conn) ReachoutBlocked() (bool, *int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.reachoutActive {
		return false, nil
	}
	if c.reachoutEnds.IsZero() {
		return true, nil
	}
	if !c.reachoutEnds.After(c.now()) {
		return false, nil
	}
	ends := c.reachoutEnds.UnixMilli()
	return true, &ends
}

func (c *Conn) setReachout(active bool, ends time.Time) {
	c.mu.Lock()
	c.reachoutActive = active
	c.reachoutEnds = ends
	c.mu.Unlock()
	if active {
		c.log.Warn("WhatsApp restricted new conversations for this account", "until", ends)
	}
}

// refreshReachout asks WhatsApp for the reachout timelock after connecting: the
// notification only arrives on changes, so a restart would forget an active one.
func (c *Conn) refreshReachout(cl waClient) {
	ctx, cancel := c.timeoutCtx(30 * time.Second)
	defer cancel()
	data, err := cl.SendMexIQ(ctx, ReachoutTimelockQueryID, map[string]any{})
	if err != nil {
		c.log.Debug("failed to fetch reachout timelock", "error", err)
		return
	}
	var wrapper map[string]*struct {
		IsActive            bool   `json:"is_active"`
		TimeEnforcementEnds string `json:"time_enforcement_ends"`
	}
	if err := json.Unmarshal(data, &wrapper); err != nil {
		c.log.Debug("unexpected reachout timelock response", "error", err)
		return
	}
	r := wrapper["xwa2_fetch_account_reachout_timelock"]
	if r == nil {
		return
	}
	var ends time.Time
	if secs, err := strconv.ParseInt(r.TimeEnforcementEnds, 10, 64); err == nil && secs > 0 {
		ends = time.Unix(secs, 0)
	}
	c.setReachout(r.IsActive, ends)
}
