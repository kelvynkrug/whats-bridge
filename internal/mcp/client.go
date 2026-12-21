package mcp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/config"
)

const (
	// DefaultBaseURL is the daemon address used when WA_BRIDGE_URL is not set.
	DefaultBaseURL = "http://127.0.0.1:7790"
	// defaultTimeout bounds every daemon call except media.
	defaultTimeout = 30 * time.Second
	// mediaTimeout is the extended timeout for POST /media/:id, because local video
	// transcription is slow.
	mediaTimeout = 360 * time.Second
	// historyTimeout is the timeout for POST /chats/:jid/history, where the daemon waits
	// for the phone.
	historyTimeout = 75 * time.Second
	// maxResponseBytes caps how much of a daemon response is read.
	maxResponseBytes = 64 << 20
)

// toolKey is the context key that carries the name of the running MCP tool.
type toolKey struct{}

// withTool returns a context whose daemon calls carry X-WA-Tool: name. A context
// value, not shared state, because the client may run several tools at once.
func withTool(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, toolKey{}, name)
}

// toolFrom returns the running tool name, or "" outside a tool.
func toolFrom(ctx context.Context) string {
	name, _ := ctx.Value(toolKey{}).(string)
	return name
}

// clientError is a daemon or transport failure ready to be shown to the model, with
// the code and detail preserved.
type clientError struct {
	Code      any
	Message   string
	Detail    any
	HasDetail bool
}

// Error implements error.
func (e *clientError) Error() string { return e.Message }

// queryParam is one querystring entry; nil values are skipped, like undefined in the
// original client.
type queryParam struct {
	Key   string
	Value any
}

// request describes one call to the daemon.
type request struct {
	Method  string
	Path    string
	Query   []queryParam
	Body    jsonObject
	Timeout time.Duration
}

// daemonClient is a stateless HTTP client for the daemon: transport, auth and error
// translation only, no business logic.
type daemonClient struct {
	baseURL   string
	agentName string
	token     func() string
	http      *http.Client
	// defaultTimeout and mediaTimeout are fields so tests can shorten them.
	defaultTimeout time.Duration
	mediaTimeout   time.Duration
}

// newDaemonClient builds a client. token is called on every request, so a token file
// written after the shim started is picked up.
func newDaemonClient(baseURL, agentName string, token func() string) *daemonClient {
	return &daemonClient{
		baseURL:   baseURL,
		agentName: agentName,
		token:     token,
		http: &http.Client{
			// Never follow redirects: a redirect could take a tool call to a route
			// outside the ones it was written for.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		defaultTimeout: defaultTimeout,
		mediaTimeout:   mediaTimeout,
	}
}

// resolveBaseURL reads WA_BRIDGE_URL, falling back to DefaultBaseURL.
func resolveBaseURL() string {
	if u := strings.TrimSpace(os.Getenv("WA_BRIDGE_URL")); u != "" {
		return u
	}
	return DefaultBaseURL
}

// resolveAgentName reads WA_AGENT_NAME; an unset variable becomes "unknown", an empty
// one stays empty, as in the original client.
func resolveAgentName() string {
	if v, ok := os.LookupEnv("WA_AGENT_NAME"); ok {
		return v
	}
	return "unknown"
}

// resolveToken reads the Bearer token from WA_BRIDGE_TOKEN or $WA_BRIDGE_HOME/token,
// trimmed. It returns "" when neither has a value.
func resolveToken() string {
	if t := strings.TrimSpace(os.Getenv("WA_BRIDGE_TOKEN")); t != "" {
		return t
	}
	raw, err := os.ReadFile(filepath.Join(config.HomeDir(), "token"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// resolveAccountLabel describes this daemon's WhatsApp account for the agent:
// WA_ACCOUNT_LABEL, or description/label from $WA_BRIDGE_HOME/account.json. Read from
// disk, not HTTP, so the shim boots fast and without the daemon.
func resolveAccountLabel() string {
	if v := strings.TrimSpace(os.Getenv("WA_ACCOUNT_LABEL")); v != "" {
		return v
	}
	data, err := os.ReadFile(filepath.Join(config.HomeDir(), "account.json"))
	if err != nil {
		return ""
	}
	obj, ok := parseJSONValue(data)
	if !ok {
		return ""
	}
	o, ok := obj.(jsonObject)
	if !ok {
		return ""
	}
	for _, key := range []string{"description", "label"} {
		if v, ok := o.get(key); ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

// do calls the daemon and returns the decoded JSON body. Every failure is a
// *clientError, except a successful response that is not JSON.
func (c *daemonClient) do(ctx context.Context, req request) (any, error) {
	token := c.token()
	if token == "" {
		return nil, &clientError{
			Code: "NO_TOKEN",
			Message: "Daemon token not found (looked in $WA_BRIDGE_HOME/token, default " +
				"~/.whats-bridge/token). Start the daemon with `whats-bridge start`, " +
				"or set WA_BRIDGE_TOKEN / WA_BRIDGE_HOME in the MCP config.",
		}
	}

	timeout := req.Timeout
	if timeout == 0 {
		timeout = c.defaultTimeout
	}
	url := c.baseURL + req.Path + buildQuery(req.Query)

	var body io.Reader
	if req.Body != nil {
		encoded, err := marshalCompact(req.Body)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(encoded)
	}

	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(callCtx, req.Method, url, body)
	if err != nil {
		return nil, c.connectionError(err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+token)
	httpReq.Header.Set("X-WA-Agent", c.agentName)
	if tool := toolFrom(ctx); tool != "" {
		httpReq.Header.Set("X-WA-Tool", tool)
	}
	if req.Body != nil {
		httpReq.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(httpReq)
	if err != nil {
		if errors.Is(callCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			return nil, &clientError{
				Code:    "TIMEOUT",
				Message: fmt.Sprintf("Timed out after %dms calling the daemon at %s%s.", timeout.Milliseconds(), c.baseURL, req.Path),
			}
		}
		return nil, c.connectionError(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		if errors.Is(callCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			return nil, &clientError{
				Code:    "TIMEOUT",
				Message: fmt.Sprintf("Timed out after %dms calling the daemon at %s%s.", timeout.Milliseconds(), c.baseURL, req.Path),
			}
		}
		return nil, c.connectionError(err)
	}

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, daemonError(resp.StatusCode, req.Path, raw)
	}
	value, ok := parseJSONValue(raw)
	if !ok {
		return nil, fmt.Errorf("invalid JSON in daemon response for %s", req.Path)
	}
	return value, nil
}

// connectionError is the error shown when the daemon cannot be reached.
func (c *daemonClient) connectionError(err error) error {
	return &clientError{
		Code: "CONNECTION_REFUSED",
		Message: fmt.Sprintf("Could not connect to the daemon at %s. Is it down? ", c.baseURL) +
			"Start it with `whats-bridge start` and check with `whats-bridge status`.",
		Detail:    err.Error(),
		HasDetail: true,
	}
}

// daemonError turns a non-2xx response into a clientError, reading the daemon's
// standard {error:{code,message,detail}} body when there is one.
func daemonError(status int, path string, raw []byte) *clientError {
	out := &clientError{
		Code:    "HTTP_" + strconv.Itoa(status),
		Message: fmt.Sprintf("HTTP error %d on %s.", status, path),
	}
	value, ok := parseJSONValue(raw)
	if !ok {
		return out
	}
	body, ok := value.(jsonObject)
	if !ok {
		return out
	}
	errValue, _ := body.get("error")
	errObj, ok := errValue.(jsonObject)
	if !ok {
		return out
	}
	if code, ok := errObj.get("code"); ok && code != nil {
		out.Code = code
	}
	if msg, ok := errObj.get("message"); ok && msg != nil {
		if s, isString := msg.(string); isString {
			out.Message = s
		} else if encoded, err := marshalCompact(msg); err == nil {
			out.Message = string(encoded)
		}
	}
	if detail, ok := errObj.get("detail"); ok {
		out.Detail = detail
		out.HasDetail = true
	}
	return out
}

// buildQuery builds the querystring in the given order, skipping nil values, with the
// same encoding as URLSearchParams.
func buildQuery(params []queryParam) string {
	var b strings.Builder
	for _, p := range params {
		if p.Value == nil {
			continue
		}
		var s string
		switch v := p.Value.(type) {
		case string:
			s = v
		case bool:
			s = strconv.FormatBool(v)
		case int:
			s = strconv.Itoa(v)
		case int64:
			s = strconv.FormatInt(v, 10)
		default:
			s = fmt.Sprint(v)
		}
		if b.Len() > 0 {
			b.WriteByte('&')
		}
		b.WriteString(formEncode(p.Key))
		b.WriteByte('=')
		b.WriteString(formEncode(s))
	}
	if b.Len() == 0 {
		return ""
	}
	return "?" + b.String()
}

// formEncode is the application/x-www-form-urlencoded serializer used by
// URLSearchParams: alphanumerics and *-._ stay, space becomes +, the rest is
// percent-encoded as UTF-8.
func formEncode(s string) string {
	return percentEncode(s, "*-._", true)
}

// encodeURIComponent mirrors the JavaScript function of the same name.
func encodeURIComponent(s string) string {
	return percentEncode(s, "-_.!~*'()", false)
}

// percentEncode keeps ASCII alphanumerics and the bytes in keep, encoding the rest.
func percentEncode(s, keep string, spaceAsPlus bool) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
			b.WriteByte(c)
		case strings.IndexByte(keep, c) >= 0:
			b.WriteByte(c)
		case c == ' ' && spaceAsPlus:
			b.WriteByte('+')
		default:
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
		}
	}
	return b.String()
}

// pathSegment encodes one user-provided path segment. "." and ".." are refused: once
// normalized by the HTTP stack they would point the call at another route.
func pathSegment(field, value string) (string, error) {
	if value == "." || value == ".." {
		return "", &clientError{
			Code:    "BAD_REQUEST",
			Message: fmt.Sprintf("Invalid `%s`: %q.", field, value),
		}
	}
	return encodeURIComponent(value), nil
}
