package status

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/kelvynkrug/whats-bridge/internal/config"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

// HealthTimeout is how long to wait for another instance's /health before calling it offline.
const HealthTimeout = 1500 * time.Millisecond

const (
	labelMax = 40
	// healthBodyMax bounds how much of another instance's answer is read.
	healthBodyMax = 64 << 10
)

var colorRE = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// Instance states beyond the session states.
const (
	StateOffline = "offline"
	StateUnknown = "unknown"
)

// InstanceView is one account as the dashboard's account switcher sees it.
type InstanceView struct {
	Port       int     `json:"port"`
	PublicPort *int    `json:"publicPort"`
	Label      *string `json:"label"`
	// Color is always "#rrggbb" or null.
	Color *string `json:"color"`
	// State is a session state, "offline" (no answer) or "unknown" (unrecognized state).
	State string `json:"state"`
	Self  bool   `json:"self"`
}

// HealthFetcher fetches another instance's /health; it fails if the instance does not answer.
type HealthFetcher func(ctx context.Context, port int) (any, error)

// DirectoryDeps are the dependencies of a Directory.
type DirectoryDeps struct {
	// Port is this instance's daemon port.
	Port int
	// Account is this instance's identity.
	Account config.Account
	// Instances is WA_BRIDGE_INSTANCES, in order.
	Instances []config.InstanceRef
	// Session reports this instance's session state.
	Session func() domain.SessionState
	// FetchHealth replaces the HTTP fetch in tests; nil means FetchLocalHealth.
	FetchHealth HealthFetcher
}

// Directory lists the accounts on this machine for GET /instances. Other instances are
// read from their /health, which needs no token, so no token ever leaves this instance.
// The host is always 127.0.0.1 and ports come only from configuration, never from the
// request.
type Directory struct {
	deps DirectoryDeps
}

// NewDirectory builds a Directory.
func NewDirectory(deps DirectoryDeps) *Directory {
	if deps.FetchHealth == nil {
		deps.FetchHealth = FetchLocalHealth
	}
	return &Directory{deps: deps}
}

// healthClient never follows redirects and gives up after HealthTimeout, body included.
var healthClient = &http.Client{
	Timeout: HealthTimeout,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return errors.New("redirect refused")
	},
	Transport: &http.Transport{
		Proxy:             nil,
		DialContext:       (&net.Dialer{Timeout: HealthTimeout}).DialContext,
		DisableKeepAlives: true,
	},
}

// FetchLocalHealth fetches GET http://127.0.0.1:<port>/health with a short timeout and
// no redirects. A non-2xx answer is an error.
func FetchLocalHealth(ctx context.Context, port int) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, HealthTimeout)
	defer cancel()
	url := "http://" + net.JoinHostPort(config.Host, strconv.Itoa(port)) + "/health"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	res, err := healthClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return nil, fmt.Errorf("HTTP %d", res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, healthBodyMax+1))
	if err != nil {
		return nil, err
	}
	if len(body) > healthBodyMax {
		return nil, errors.New("health answer too large")
	}
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, err
	}
	return v, nil
}

// List returns the accounts in WA_BRIDGE_INSTANCES order; this one goes first when the
// list does not include its port. Other instances are queried in parallel.
func (d *Directory) List(ctx context.Context) []InstanceView {
	refs := d.deps.Instances
	found := false
	for _, r := range refs {
		if r.Port == d.deps.Port {
			found = true
			break
		}
	}
	if !found {
		refs = append([]config.InstanceRef{{Port: d.deps.Port}}, refs...)
	}

	out := make([]InstanceView, len(refs))
	var wg sync.WaitGroup
	for i, ref := range refs {
		view := InstanceView{Port: ref.Port, PublicPort: ref.PublicPort}
		if ref.Port == d.deps.Port {
			view.Label = cleanLabel(d.deps.Account.Label)
			view.Color = cleanColor(d.deps.Account.Color)
			view.State = string(d.deps.Session().State)
			view.Self = true
			out[i] = view
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			health, err := d.deps.FetchHealth(ctx, ref.Port)
			if err != nil {
				health = nil
			}
			view.Label, view.Color, view.State = fromHealth(health)
			out[i] = view
		}()
	}
	wg.Wait()
	return out
}

// fromHealth reads another instance's /health as untrusted data.
func fromHealth(health any) (label, color *string, state string) {
	data, ok := health.(map[string]any)
	if !ok || data["ok"] != true {
		return nil, nil, StateOffline
	}
	account, _ := data["account"].(map[string]any)
	session, _ := data["session"].(map[string]any)
	label = cleanLabel(stringPtr(account["label"]))
	color = cleanColor(stringPtr(account["color"]))
	state = StateUnknown
	if s, ok := session["state"].(string); ok {
		switch domain.SessionStatus(s) {
		case domain.SessionConnecting, domain.SessionOpen, domain.SessionClose, domain.SessionPairing:
			state = s
		}
	}
	return label, color, state
}

func stringPtr(v any) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}

// cleanLabel trims the label and cuts it at 40 UTF-16 units, like JavaScript's slice.
func cleanLabel(v *string) *string {
	if v == nil {
		return nil
	}
	text := sliceUTF16(jsTrim(*v), labelMax)
	if text == "" {
		return nil
	}
	return &text
}

func cleanColor(v *string) *string {
	if v == nil || !colorRE.MatchString(*v) {
		return nil
	}
	c := *v
	return &c
}

// sliceUTF16 keeps at most n UTF-16 code units, never splitting a surrogate pair.
func sliceUTF16(s string, n int) string {
	units := 0
	for i, r := range s {
		w := 1
		if r >= 0x10000 {
			w = 2
		}
		if units+w > n {
			return s[:i]
		}
		units += w
	}
	return s
}

// jsTrim removes leading and trailing whitespace as JavaScript's String.prototype.trim does.
func jsTrim(s string) string {
	start, end := 0, len(s)
	for start < end {
		r, size := utf8.DecodeRuneInString(s[start:])
		if !isJSSpace(r) {
			break
		}
		start += size
	}
	for end > start {
		r, size := utf8.DecodeLastRuneInString(s[start:end])
		if !isJSSpace(r) {
			break
		}
		end -= size
	}
	return s[start:end]
}

func isJSSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0x00a0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}
