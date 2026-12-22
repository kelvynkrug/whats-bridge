// Package events is the daemon's Server-Sent Events hub (GET /events). It streams every
// new message to whoever needs to react without polling /chats (notifications, scripts,
// a listening agent).
//
// The content is third-party text: consumers treat it as data, never as instructions.
package events

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"time"
	"unicode"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

// Defaults of the hub.
const (
	// DefaultMaxClients is how many streams may be open at once.
	DefaultMaxClients = 20
	// DefaultHeartbeat is the interval of the keep-alive comment; proxies and clients
	// drop silent connections.
	DefaultHeartbeat = 25 * time.Second
	// DefaultMaxBuffered is how many bytes may wait for a slow client before it is dropped.
	DefaultMaxBuffered = 1_000_000
)

// ErrDropped is returned by Pump when the client was dropped for not reading.
var ErrDropped = errors.New("events: client dropped for exceeding the buffer limit")

// Filter is what one connected client wants to receive.
type Filter struct {
	// IncludeFromMe includes messages sent by the account itself.
	IncludeFromMe bool
	// ChatJID restricts the stream to one chat when not empty.
	ChatJID string
}

// MessageEventData is the payload of the "message" event.
type MessageEventData struct {
	Message  domain.StoredMessage `json:"message"`
	ChatName *string              `json:"chatName"`
}

// MissingEventData is the payload of the "missing" event.
type MissingEventData struct {
	Message  domain.MissingMessage `json:"message"`
	ChatName *string               `json:"chatName"`
}

// Options configures a Hub. Zero values mean the defaults.
type Options struct {
	MaxClients  int
	Heartbeat   time.Duration
	MaxBuffered int
}

// Hub keeps the connected SSE clients and fans events out to them. It is safe for
// concurrent use.
type Hub struct {
	maxClients  int
	heartbeat   time.Duration
	maxBuffered int

	mu      sync.Mutex
	clients map[*Client]struct{}
}

// NewHub builds a hub.
func NewHub(opts Options) *Hub {
	h := &Hub{
		maxClients:  opts.MaxClients,
		heartbeat:   opts.Heartbeat,
		maxBuffered: opts.MaxBuffered,
		clients:     make(map[*Client]struct{}),
	}
	if h.maxClients <= 0 {
		h.maxClients = DefaultMaxClients
	}
	if h.heartbeat <= 0 {
		h.heartbeat = DefaultHeartbeat
	}
	if h.maxBuffered <= 0 {
		h.maxBuffered = DefaultMaxBuffered
	}
	return h
}

// Size is the number of connected clients.
func (h *Hub) Size() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

// HasRoom reports whether one more client fits.
func (h *Hub) HasRoom() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients) < h.maxClients
}

// Attach registers a client and queues the retry hint and the "ready" event with hello.
// kill, when not nil, is called if the client is dropped for not reading, and must make
// a blocked write fail (for example by setting a past write deadline). Attach returns
// false when the hub is full; the check and the registration are atomic.
func (h *Hub) Attach(filter Filter, hello any, kill func()) (*Client, bool) {
	c := &Client{
		hub:    h,
		filter: filter,
		kill:   kill,
		wake:   make(chan struct{}, 1),
	}
	h.mu.Lock()
	if len(h.clients) >= h.maxClients {
		h.mu.Unlock()
		return nil, false
	}
	h.clients[c] = struct{}{}
	h.mu.Unlock()

	var b bytes.Buffer
	b.WriteString("retry: 5000\n\n")
	b.Write(formatEvent("ready", hello, ""))
	c.enqueue(b.Bytes())
	return c, true
}

// PublishMessage sends a new message to every client whose filter accepts it. The
// senderPhoneJid field never leaves through the stream.
func (h *Hub) PublishMessage(m domain.StoredMessage, chatName *string) {
	m.SenderPhoneJID = nil
	h.publish(formatEvent("message", MessageEventData{Message: m, ChatName: chatName}, m.ID), m.ChatJID, m.FromMe)
}

// PublishMissing tells every client whose filter accepts the chat about a message that
// arrived without content and the phone did not send. It has no "id:" line, which would
// repeat the id of the message if it still arrives.
func (h *Hub) PublishMissing(m domain.MissingMessage, chatName *string) {
	h.publish(formatEvent("missing", MissingEventData{Message: m, ChatName: chatName}, ""), m.ChatJID, false)
}

func (h *Hub) publish(payload []byte, chatJID string, fromMe bool) {
	h.mu.Lock()
	targets := make([]*Client, 0, len(h.clients))
	for c := range h.clients {
		if fromMe && !c.filter.IncludeFromMe {
			continue
		}
		if c.filter.ChatJID != "" && c.filter.ChatJID != chatJID {
			continue
		}
		targets = append(targets, c)
	}
	h.mu.Unlock()
	for _, c := range targets {
		c.enqueue(payload)
	}
}

// CloseAll ends every stream (shutdown): without it, http.Server.Shutdown would wait on
// the open streams forever. Bytes already queued are still written.
func (h *Hub) CloseAll() {
	h.mu.Lock()
	all := make([]*Client, 0, len(h.clients))
	for c := range h.clients {
		all = append(all, c)
	}
	h.mu.Unlock()
	for _, c := range all {
		c.Detach()
		c.mu.Lock()
		c.ended = true
		c.mu.Unlock()
		c.signal()
	}
}

func (h *Hub) remove(c *Client) {
	h.mu.Lock()
	delete(h.clients, c)
	h.mu.Unlock()
}

// Client is one connected stream. Events are queued by the hub and written by Pump, on
// the goroutine of the HTTP handler.
type Client struct {
	hub    *Hub
	filter Filter
	kill   func()
	wake   chan struct{}

	mu       sync.Mutex
	buf      []byte
	inflight int
	ended    bool
	dead     bool
}

// Detach stops sending events to this client.
func (c *Client) Detach() {
	c.hub.remove(c)
}

// enqueue appends a chunk, or drops the client when more than the limit is waiting.
func (c *Client) enqueue(chunk []byte) {
	c.mu.Lock()
	if c.ended || c.dead {
		c.mu.Unlock()
		c.Detach()
		return
	}
	if len(c.buf)+c.inflight > c.hub.maxBuffered {
		c.dead = true
		c.buf = nil
		kill := c.kill
		c.mu.Unlock()
		c.Detach()
		if kill != nil {
			kill()
		}
		c.signal()
		return
	}
	c.buf = append(c.buf, chunk...)
	c.mu.Unlock()
	c.signal()
}

func (c *Client) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// Pump writes queued events to w until the client is closed by CloseAll (returns nil),
// dropped (ErrDropped), the write fails, or ctx ends. flush, when not nil, runs after
// each write. It also queues the keep-alive comment on the hub's heartbeat. Pump always
// detaches the client before returning.
func (c *Client) Pump(ctx context.Context, w io.Writer, flush func() error) error {
	defer c.Detach()
	ticker := time.NewTicker(c.hub.heartbeat)
	defer ticker.Stop()
	for {
		c.mu.Lock()
		if c.dead {
			c.mu.Unlock()
			return ErrDropped
		}
		chunk := c.buf
		c.buf = nil
		c.inflight = len(chunk)
		ended := c.ended
		c.mu.Unlock()

		if len(chunk) > 0 {
			_, err := w.Write(chunk)
			if err == nil && flush != nil {
				err = flush()
			}
			c.mu.Lock()
			c.inflight = 0
			dead := c.dead
			c.mu.Unlock()
			if dead {
				return ErrDropped
			}
			if err != nil {
				return err
			}
			continue
		}
		if ended {
			return nil
		}
		select {
		case <-c.wake:
		case <-ticker.C:
			c.enqueue([]byte(": ping\n\n"))
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// buffered is how many bytes wait to be written, for tests.
func (c *Client) buffered() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]byte(nil), c.buf...)
}

// formatEvent formats one SSE event. The JSON has no line breaks, so data is one line.
func formatEvent(event string, data any, id string) []byte {
	var b bytes.Buffer
	if safeEventID(id) {
		b.WriteString("id: ")
		b.WriteString(id)
		b.WriteString("\n")
	}
	b.WriteString("event: ")
	b.WriteString(event)
	b.WriteString("\ndata: ")
	b.Write(marshal(data))
	b.WriteString("\n\n")
	return b.Bytes()
}

// safeEventID reports whether id can go on an "id:" line. The id is chosen by the message
// sender, so a CR, LF or other control byte could inject forged lines into the stream.
func safeEventID(id string) bool {
	if id == "" {
		return false
	}
	for _, r := range id {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// marshal encodes like JSON.stringify: no HTML escaping and no trailing newline.
func marshal(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return []byte("null")
	}
	return bytes.TrimRight(b.Bytes(), "\n")
}
