package send

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow/types"
)

// blocklistCacheTTL is how long blocklist.json is cached, so it can be edited without
// restarting the daemon.
const blocklistCacheTTL = 5 * time.Second

// Reasons reported by Blocklist.IsBlocked.
const (
	BlockReasonStatus     = "status@broadcast"
	BlockReasonNewsletter = "@newsletter"
	BlockReasonBroadcast  = "@broadcast"
	BlockReasonFile       = "blocklist.json"
)

// BlockResult is the outcome of a blocklist check. Reason is empty when not blocked.
type BlockResult struct {
	Blocked bool   `json:"blocked"`
	Reason  string `json:"reason,omitempty"`
}

// Blocklist decides which JIDs can never receive a send: built-in, non-negotiable
// defaults (status@broadcast, any @newsletter or @broadcast JID) plus the user's
// blocklist.json ({"jids": [...]} or a bare array), reloaded at most every 5 seconds. It
// is safe for concurrent use.
type Blocklist struct {
	// OnInvalid, when set, is told that blocklist.json exists but cannot be used. It is
	// called once per distinct problem, not on every reload.
	OnInvalid func(err error)

	path    string
	now     func() time.Time
	lastErr string

	mu       sync.Mutex
	loaded   bool
	cachedAt time.Time
	jids     map[string]struct{}
}

// NewBlocklist returns a blocklist backed by the blocklist.json at path.
func NewBlocklist(path string) *Blocklist {
	return &Blocklist{path: path, now: time.Now}
}

// IsBlocked reports whether jid is blocked, by the defaults or by blocklist.json. The
// comparison is case-insensitive and ignores a device suffix ("user:0@server" is
// "user@server"). It only sees the address given: Gate.IsBlocked also checks the other
// address (LID or phone) of the same person.
func (b *Blocklist) IsBlocked(jid string) BlockResult {
	lower := normalizeBlockJID(jid)
	switch {
	case lower == "status@broadcast":
		return BlockResult{Blocked: true, Reason: BlockReasonStatus}
	case strings.HasSuffix(lower, "@newsletter"):
		return BlockResult{Blocked: true, Reason: BlockReasonNewsletter}
	case strings.HasSuffix(lower, "@broadcast"):
		return BlockResult{Blocked: true, Reason: BlockReasonBroadcast}
	}
	if _, ok := b.userJIDs()[lower]; ok {
		return BlockResult{Blocked: true, Reason: BlockReasonFile}
	}
	return BlockResult{}
}

// userJIDs returns the user's blocked JIDs, cached for blocklistCacheTTL.
func (b *Blocklist) userJIDs() map[string]struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if b.loaded && now.Sub(b.cachedAt) < blocklistCacheTTL {
		return b.jids
	}
	jids, err := readUserBlocklist(b.path)
	b.jids = jids
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if msg != "" && msg != b.lastErr && b.OnInvalid != nil {
		b.OnInvalid(err)
	}
	b.lastErr = msg
	b.cachedAt = now
	b.loaded = true
	return b.jids
}

// readUserBlocklist parses blocklist.json: {"jids": [...]} or a bare array of entries. A
// missing file is an empty list. A file that cannot be used also yields an empty list
// (fail-open by design; the defaults always apply) together with the error, so the
// caller can warn. Entries that are not strings are ignored.
func readUserBlocklist(path string) (map[string]struct{}, error) {
	out := map[string]struct{}{}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	var entries []any
	if err := json.Unmarshal(data, &entries); err != nil {
		// A map keeps the key match exact ("jids" only), unlike struct decoding.
		var file map[string]json.RawMessage
		if err := json.Unmarshal(data, &file); err != nil {
			return out, fmt.Errorf("not a JSON object or array: %w", err)
		}
		raw, ok := file["jids"]
		if !ok {
			return out, errors.New(`missing the "jids" key`)
		}
		if err := json.Unmarshal(raw, &entries); err != nil {
			return out, fmt.Errorf(`"jids" is not an array: %w`, err)
		}
	}
	for _, e := range entries {
		if s, ok := e.(string); ok {
			out[normalizeBlockJID(s)] = struct{}{}
		}
	}
	return out, nil
}

var phoneEntryRe = regexp.MustCompile(`^\+?[\d\s().-]{8,}$`)

// normalizeBlockJID is the form blocklist entries and checked JIDs are compared in:
// lowercase, without a device or agent suffix. A bare phone number ("+55 11 99999-8888")
// becomes its phone JID. Any other string that does not parse as a JID is only lowercased.
func normalizeBlockJID(jid string) string {
	lower := strings.ToLower(strings.TrimSpace(jid))
	if !strings.Contains(lower, "@") && phoneEntryRe.MatchString(lower) {
		digits := strings.Map(func(r rune) rune {
			if r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, lower)
		return digits + "@" + types.DefaultUserServer
	}
	parsed, err := types.ParseJID(lower)
	if err != nil || parsed.Server == "" {
		return lower
	}
	return parsed.ToNonAD().String()
}
