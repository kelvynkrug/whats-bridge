package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

// agentHeader identifies the CLI in the daemon's metrics and audit.
const agentHeader = "cli"

// healthResponse is GET /health, the only route without a token.
type healthResponse struct {
	OK      bool   `json:"ok"`
	Version string `json:"version"`
	Session struct {
		State domain.SessionStatus `json:"state"`
		Since int64                `json:"since"`
	} `json:"session"`
	Account struct {
		Label     *string `json:"label"`
		TokenPath string  `json:"tokenPath"`
	} `json:"account"`
}

// statusResponse is the part of GET /status the CLI prints. Node is set only by
// the earlier Node.js bridge, which reports "node" where whats-bridge reports "go".
type statusResponse struct {
	Version       string  `json:"version"`
	PID           int     `json:"pid"`
	Go            *string `json:"go"`
	Node          *string `json:"node"`
	StartedAt     int64   `json:"startedAt"`
	Service       *string `json:"service"`
	SchemaVersion int     `json:"schemaVersion"`
	WhisperModel  struct {
		Name    string `json:"name"`
		Present bool   `json:"present"`
	} `json:"whisperModel"`
	StateDirMode *string `json:"stateDirMode"`
}

// daemonClient calls the daemon of one instance over HTTP.
type daemonClient struct {
	base  string
	token string
	http  *http.Client
}

func (a *app) client(inst *instance, token string) *daemonClient {
	return &daemonClient{base: inst.URL(), token: token, http: a.httpClient}
}

// apiError is a non-2xx answer from the daemon.
type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("daemon answered %d %s: %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("daemon answered %d", e.Status)
}

func (c *daemonClient) do(ctx context.Context, method, path string, timeout time.Duration, out any) error {
	return c.doJSON(ctx, method, path, timeout, nil, out)
}

// doJSON is do with in sent as a JSON body, when it is not nil.
func (c *daemonClient) doJSON(ctx context.Context, method, path string, timeout time.Duration, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var reqBody io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		reqBody = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reqBody)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-WA-Agent", agentHeader)
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var env struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(body, &env)
		return &apiError{Status: resp.StatusCode, Code: env.Error.Code, Message: strings.TrimSpace(env.Error.Message)}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(body, out)
}

// health returns GET /health, or an error when nothing answers.
func (c *daemonClient) health(ctx context.Context) (*healthResponse, error) {
	var h healthResponse
	if err := c.do(ctx, http.MethodGet, "/health", 3*time.Second, &h); err != nil {
		return nil, err
	}
	return &h, nil
}

func (c *daemonClient) status(ctx context.Context) (*statusResponse, error) {
	var s statusResponse
	if err := c.do(ctx, http.MethodGet, "/status", 5*time.Second, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

func (c *daemonClient) session(ctx context.Context) (*domain.SessionState, error) {
	var s domain.SessionState
	if err := c.do(ctx, http.MethodGet, "/session", 5*time.Second, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

func (c *daemonClient) pair(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/session/pair", 10*time.Second, nil)
}

// pairCode asks for the code that links the device when typed on the phone.
func (c *daemonClient) pairCode(ctx context.Context, phone string) (string, error) {
	var out struct {
		Code string `json:"code"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/session/pair-code", 30*time.Second, map[string]string{"phone": phone}, &out); err != nil {
		return "", err
	}
	return out.Code, nil
}
