// Package mcp is the stdio MCP server of whats-bridge: it only translates a tool call
// into an HTTP call to the daemon and the response back. Every decision (contact
// resolution, blocklist, gate, human delay) belongs to the daemon. It never writes to
// stdout outside the MCP protocol.
package mcp

import (
	"context"
	"io"
	"os"
	"regexp"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// ServerName is the MCP implementation name announced to clients.
const ServerName = "whats-bridge"

// Options configures Run. Empty fields are resolved from the environment.
type Options struct {
	// Version is announced to the client; empty becomes "unknown".
	Version string
	// Stdin and Stdout carry the protocol; they default to os.Stdin and os.Stdout.
	Stdin  io.Reader
	Stdout io.Writer
	// BaseURL is the daemon address; empty reads WA_BRIDGE_URL, then DefaultBaseURL.
	BaseURL string
	// Token is the Bearer token; empty reads WA_BRIDGE_TOKEN or $WA_BRIDGE_HOME/token
	// on every call, so a token created after the shim started is picked up.
	Token string
	// AgentName goes in X-WA-Agent; empty reads WA_AGENT_NAME (unset is "unknown").
	AgentName string
	// AccountDescription becomes the server instructions; empty reads
	// WA_ACCOUNT_LABEL, then description or label from $WA_BRIDGE_HOME/account.json.
	AccountDescription string
}

// Run serves the MCP protocol on Stdin/Stdout until the client disconnects or ctx
// is canceled.
func Run(ctx context.Context, opts Options) error {
	in := opts.Stdin
	if in == nil {
		in = os.Stdin
	}
	out := opts.Stdout
	if out == nil {
		out = os.Stdout
	}
	server := newServer(opts)
	return server.Run(ctx, &sdk.IOTransport{Reader: readCloser(in), Writer: writeCloser(out)})
}

// newServer builds the MCP server with its 16 tools.
func newServer(opts Options) *sdk.Server {
	version := opts.Version
	if version == "" {
		version = "unknown"
	}
	baseURL := opts.BaseURL
	if baseURL == "" {
		baseURL = resolveBaseURL()
	}
	agent := opts.AgentName
	if agent == "" {
		agent = resolveAgentName()
	}
	token := resolveToken
	if opts.Token != "" {
		fixed := opts.Token
		token = func() string { return fixed }
	}
	label := opts.AccountDescription
	if label == "" {
		label = resolveAccountLabel()
	}

	server := sdk.NewServer(&sdk.Implementation{Name: ServerName, Version: version},
		&sdk.ServerOptions{Instructions: instructions(label)})
	registerTools(server, newDaemonClient(baseURL, agent, token))
	return server
}

var trailingDotsAndSpaces = regexp.MustCompile(`[.\s]+$`)

// instructions tells the agent, before any tool call, which WhatsApp account it is
// reading from and sending through. With several instances (one number per
// WA_BRIDGE_HOME and port) this is what keeps them apart.
func instructions(label string) string {
	if label == "" {
		return ""
	}
	return "WhatsApp account of this server: " + trailingDotsAndSpaces.ReplaceAllString(label, "") + ". " +
		"Reads and sends through these tools use ONLY this number. If more than one " +
		"whats-bridge server is configured, confirm this is the right number before sending."
}

// readCloser adapts a reader to the transport without closing the caller's stream
// unless it is closable already.
func readCloser(r io.Reader) io.ReadCloser {
	if rc, ok := r.(io.ReadCloser); ok {
		return rc
	}
	return io.NopCloser(r)
}

// nopWriteCloser is a writer whose Close does nothing.
type nopWriteCloser struct{ io.Writer }

// Close implements io.Closer.
func (nopWriteCloser) Close() error { return nil }

// writeCloser adapts a writer to the transport.
func writeCloser(w io.Writer) io.WriteCloser {
	if wc, ok := w.(io.WriteCloser); ok {
		return wc
	}
	return nopWriteCloser{w}
}
