// Package api is the daemon's HTTP server: every route of docs/http-api.md, Bearer auth, a trace id per request, call metrics on every
// response, the SSE stream and the embedded dashboard.
package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/apperr"
	"github.com/kelvynkrug/whats-bridge/internal/config"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/events"
	"github.com/kelvynkrug/whats-bridge/internal/logx"
	"github.com/kelvynkrug/whats-bridge/web"
)

// DashboardAgent is the agent the dashboard identifies as. Its polling stays out of the
// metrics; what it does on the send gate is recorded like any other agent's.
const DashboardAgent = "dashboard"

const (
	agentHeader = "X-WA-Agent"
	agentMaxLen = 48
	toolHeader  = "X-WA-Tool"
	traceHeader = "X-Trace-Id"
	// searchMaxLimit caps GET /search results per call.
	searchMaxLimit = 100
	// unmatchedRoute is the metrics name of a request no route matched; the raw URI
	// would let any caller write arbitrary rows.
	unmatchedRoute = "unmatched"
	// dashboardCSP allows only the dashboard's own files, plus data: images for the
	// pairing QR and the generated favicon.
	dashboardCSP = "frame-ancestors 'none'; default-src 'self'; img-src 'self' data:"
)

var (
	agentRE = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	toolRE  = regexp.MustCompile(`^wa_[a-z_]{1,40}$`)
)

// Deps are the server's dependencies, built by the daemon bootstrap.
type Deps struct {
	// Version is the daemon version reported by /health and the SSE hello.
	Version string
	// Token is the Bearer token every route but /health and the dashboard requires.
	Token string
	// AutoReplyToken is the autoreply mode's own token, accepted only on POST /auto/reply
	// and refused everywhere else. Empty when the mode was never enabled.
	AutoReplyToken string
	// Account is this instance's identity, public on /health (never the token itself).
	Account config.Account

	Store     Store
	WhatsApp  WhatsApp
	Media     MediaProcessor
	Gate      Gate
	Metrics   Metrics
	Audit     Audit
	Events    *events.Hub
	Status    StatusSource
	Instances InstanceLister
	// AutoReply is the autoreply mode; nil answers AUTOREPLY_DISABLED on its routes.
	AutoReply AutoReply
	Log       *slog.Logger

	// Dashboard holds the static dashboard; nil means the embedded web.FS().
	Dashboard fs.FS
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// Server is the HTTP API.
type Server struct {
	deps    Deps
	handler http.Handler
	mux     *http.ServeMux
	names   map[string]string
	static  *staticFiles
	http    *http.Server
	ctx     context.Context
	cancel  context.CancelFunc
}

// New builds the server with every route of the contract.
func New(deps Deps) (*Server, error) {
	if deps.Log == nil {
		deps.Log = slog.New(slog.DiscardHandler)
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Dashboard == nil {
		deps.Dashboard = web.FS()
	}
	if deps.Events == nil {
		deps.Events = events.NewHub(events.Options{})
	}
	static, err := newStaticFiles(deps.Dashboard)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{deps: deps, static: static, ctx: ctx, cancel: cancel}
	s.mux, s.names = s.routes()
	s.handler = s.middleware(s.mux)
	s.http = &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		ErrorLog:          slog.NewLogLogger(deps.Log.Handler(), slog.LevelWarn),
		// Request contexts descend from the server's: Shutdown cancels it, so a long
		// handler stops instead of holding the shutdown until its deadline.
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	// Open SSE streams would hold Shutdown forever: end them first.
	s.http.RegisterOnShutdown(deps.Events.CloseAll)
	return s, nil
}

// Handler returns the full HTTP handler, for tests and embedding.
func (s *Server) Handler() http.Handler { return s.handler }

// Serve accepts connections on l until Shutdown. It returns nil after a clean shutdown.
func (s *Server) Serve(l net.Listener) error {
	err := s.http.Serve(l)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Shutdown closes the SSE streams, stops accepting requests and waits for the active
// ones until ctx ends. Background work started by requests (pairing) is cancelled.
func (s *Server) Shutdown(ctx context.Context) error {
	s.cancel()
	return s.http.Shutdown(ctx)
}

// ShouldRecordCall says whether a call goes into the metrics. Left out: what the
// dashboard reads (it polls every 10s), its static files, the healthcheck and the /events
// stream (a long connection would count as a slow call). The dashboard's calls to the send
// gate are recorded: a human sending from it is usage like an agent's.
func ShouldRecordCall(route, agent string) bool {
	if agent == DashboardAgent {
		return strings.HasPrefix(route, "/send/") || strings.HasPrefix(route, "/gate/drafts/")
	}
	if route == "/health" || route == "/events" {
		return false
	}
	return !isDashboardPath(route)
}

// SanitizeTool accepts only tool names of the MCP server (wa_*); anything else is "".
func SanitizeTool(raw string) string {
	if toolRE.MatchString(raw) {
		return raw
	}
	return ""
}

// sanitizeAgent keeps up to 48 characters of [A-Za-z0-9._-], else "unknown".
func sanitizeAgent(raw string) string {
	if raw == "" {
		return "unknown"
	}
	if len(raw) > agentMaxLen {
		raw = raw[:agentMaxLen]
	}
	if agentRE.MatchString(raw) {
		return raw
	}
	return "unknown"
}

// validBearer compares the Bearer token in constant time; hashing both sides first
// avoids a branch on the length.
func validBearer(header, token string) bool {
	const prefix = "Bearer "
	if !strings.HasPrefix(header, prefix) {
		return false
	}
	a := sha256.Sum256([]byte(header[len(prefix):]))
	b := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

// ------------------------------------------------------------------ request state

type callKey struct{}

// callState is the per-request state shared by the middleware and the handlers.
type callState struct {
	agent    string
	tool     string
	route    string
	apiError *string
}

func stateFrom(ctx context.Context) *callState {
	if st, ok := ctx.Value(callKey{}).(*callState); ok {
		return st
	}
	return &callState{agent: "unknown"}
}

// AgentFrom returns the sanitized X-WA-Agent of the request ("unknown" by default).
func AgentFrom(ctx context.Context) string { return stateFrom(ctx).agent }

// ToolFrom returns the sanitized X-WA-Tool of the request, or "".
func ToolFrom(ctx context.Context) string { return stateFrom(ctx).tool }

// statusWriter records the status code; it unwraps for http.ResponseController.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(p)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// middleware sets the trace id, the agent and tool, enforces auth, turns panics into
// 500 and records metrics after the response.
func (s *Server) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		traceID := logx.NewTraceID()
		st := &callState{
			agent: sanitizeAgent(strings.Join(r.Header.Values(agentHeader), ", ")),
			tool:  SanitizeTool(strings.Join(r.Header.Values(toolHeader), ", ")),
		}
		ctx := logx.WithTraceID(r.Context(), traceID)
		ctx = context.WithValue(ctx, callKey{}, st)
		r = r.WithContext(ctx)
		if _, pattern := s.mux.Handler(r); pattern != "" {
			st.route = s.names[pattern]
		}
		sw := &statusWriter{ResponseWriter: w}
		sw.Header().Set(traceHeader, traceID)
		setSecurityHeaders(sw.Header(), r.URL.EscapedPath())

		defer func() {
			if rec := recover(); rec != nil {
				if rec == http.ErrAbortHandler { //nolint:errorlint // recover() returns the exact value passed to panic
					panic(rec)
				}
				s.writeError(sw, r, fmt.Errorf("panic: %v", rec))
			}
			code := sw.status
			if code == 0 {
				code = http.StatusOK
			}
			route := st.route
			if route == "" {
				if code == http.StatusUnauthorized {
					return
				}
				route = unmatchedRoute
			}
			if !ShouldRecordCall(route, st.agent) || s.deps.Metrics == nil {
				return
			}
			callStatus := domain.CallOK
			switch {
			case code == http.StatusUnauthorized || code == http.StatusForbidden || code == http.StatusTooManyRequests:
				callStatus = domain.CallDenied
			case code >= 400:
				callStatus = domain.CallError
			}
			tool := st.tool
			if tool == "" {
				tool = route
			}
			s.deps.Metrics.RecordCall(domain.CallRecord{
				TS:         s.deps.Now().UnixMilli(),
				TraceID:    traceID,
				Agent:      st.agent,
				Tool:       tool,
				DurationMs: int64(math.Round(float64(time.Since(started).Nanoseconds()) / 1e6)),
				Status:     callStatus,
				Error:      st.apiError,
			})
		}()

		if err := s.authorize(r.URL.EscapedPath(), r.Header.Get("Authorization"), st); err != nil {
			s.writeError(sw, r, err)
			return
		}
		next.ServeHTTP(sw, r)
	})
}

// setSecurityHeaders keeps browsers from sniffing any response, and keeps the dashboard
// out of frames (it holds the token, so a framing page could click through it).
func setSecurityHeaders(h http.Header, path string) {
	h.Set("X-Content-Type-Options", "nosniff")
	if isDashboardPath(path) {
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", dashboardCSP)
		h.Set("Referrer-Policy", "no-referrer")
	}
}

func isDashboardPath(path string) bool {
	return path == "/dashboard" || strings.HasPrefix(path, "/dashboard/")
}

// isPublicPath is /health and the dashboard shell. A browser cannot attach a header to a
// document navigation, so the static files go without a token; they hold no real data,
// and every data route stays behind the token.
func isPublicPath(path string) bool {
	return path == "/health" || isDashboardPath(path)
}

// ------------------------------------------------------------------ responses

// writeJSON encodes v like JSON.stringify: no HTML escaping, no trailing newline, and
// every nil slice as [].
func writeJSON(w http.ResponseWriter, code int, v any) {
	b, err := encodeJSON(v)
	if err != nil {
		code = http.StatusInternalServerError
		b = []byte(`{"error":{"code":"INTERNAL","message":"internal error"}}`)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(code)
	_, _ = w.Write(b)
}

func encodeJSON(v any) ([]byte, error) {
	v = fillNilSlices(v)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

type errorBody struct {
	Error errorPayload `json:"error"`
}

type errorPayload struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Detail  any    `json:"detail,omitempty"`
}

// writeError writes the error envelope. Errors that are not *apperr.Error become 500
// INTERNAL without leaking their text.
func (s *Server) writeError(w http.ResponseWriter, r *http.Request, err error) {
	payload := errorPayload{Code: "INTERNAL", Message: "internal error"}
	code := http.StatusInternalServerError
	if e, ok := apperr.As(err); ok {
		code, payload.Code, payload.Message, payload.Detail = e.Status, e.Code, e.Message, e.Detail
	} else if r.Context().Err() != nil && s.ctx.Err() != nil {
		// The request was cut by the shutdown, not by a bug.
		code, payload.Code, payload.Message = http.StatusServiceUnavailable, "SHUTTING_DOWN", "the daemon is shutting down; try again after it restarts"
	} else if r.Context().Err() != nil {
		s.deps.Log.DebugContext(r.Context(), "request cancelled by the client", "err", err)
	} else {
		s.deps.Log.ErrorContext(r.Context(), "unhandled API error", "err", err)
	}
	msg := payload.Message
	stateFrom(r.Context()).apiError = &msg
	writeJSON(w, code, errorBody{Error: payload})
}

// notFound mirrors the original framework's answer for an unknown route or method.
func (s *Server) notFound(w http.ResponseWriter, r *http.Request) {
	msg := "Route " + r.Method + ":" + r.RequestURI + " not found"
	writeJSON(w, http.StatusNotFound, map[string]any{
		"message":    msg,
		"error":      "Not Found",
		"statusCode": http.StatusNotFound,
	})
}
