package events

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

func msg(id, chatJID string, fromMe bool) domain.StoredMessage {
	m := domain.StoredMessage{
		ID: id, ChatJID: chatJID, SenderName: domain.Ptr("Ana"), FromMe: fromMe, TS: 1000,
		Type: domain.TypeText, Text: domain.Ptr("oi"), MediaState: domain.MediaNone,
	}
	if !fromMe {
		m.SenderJID = domain.Ptr(chatJID)
	}
	return m
}

type parsedEvent struct {
	id   string
	data MessageEventData
}

var (
	idLine   = regexp.MustCompile(`(?m)^id: (.+)$`)
	dataLine = regexp.MustCompile(`(?m)^data: (.+)$`)
)

func messageEvents(t *testing.T, raw []byte) []parsedEvent {
	t.Helper()
	var out []parsedEvent
	for _, chunk := range strings.Split(string(raw), "\n\n") {
		if !strings.Contains(chunk, "event: message") {
			continue
		}
		var e parsedEvent
		if m := idLine.FindStringSubmatch(chunk); m != nil {
			e.id = m[1]
		}
		m := dataLine.FindStringSubmatch(chunk)
		if m == nil {
			t.Fatalf("event without data: %q", chunk)
		}
		if err := json.Unmarshal([]byte(m[1]), &e.data); err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

func ids(events []parsedEvent) []string {
	out := []string{}
	for _, e := range events {
		out = append(out, e.id)
	}
	return out
}

func attach(t *testing.T, h *Hub, f Filter, hello any) *Client {
	t.Helper()
	c, ok := h.Attach(f, hello, nil)
	if !ok {
		t.Fatal("attach refused")
	}
	return c
}

func TestAttachSendsRetryAndReady(t *testing.T) {
	h := NewHub(Options{})
	c := attach(t, h, Filter{}, map[string]string{"version": "1.2.3"})
	want := "retry: 5000\n\nevent: ready\ndata: {\"version\":\"1.2.3\"}\n\n"
	if got := string(c.buffered()); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	h.CloseAll()
}

func TestMessageEventHasIDAndChatName(t *testing.T) {
	h := NewHub(Options{})
	c := attach(t, h, Filter{}, struct{}{})
	m := msg("m1", "a@s.whatsapp.net", false)
	m.SenderPhoneJID = domain.Ptr("5551@s.whatsapp.net")
	h.PublishMessage(m, domain.Ptr("Ana"))
	evs := messageEvents(t, c.buffered())
	if len(evs) != 1 || evs[0].id != "m1" || *evs[0].data.Message.Text != "oi" || *evs[0].data.ChatName != "Ana" {
		t.Fatalf("unexpected events: %+v", evs)
	}
	if strings.Contains(string(c.buffered()), "senderPhoneJid") {
		t.Fatal("senderPhoneJid must not leave through the stream")
	}
	if !strings.Contains(string(c.buffered()), `"editedAt":null`) {
		t.Fatal("editedAt must always be present")
	}
	h.CloseAll()
}

func TestMessageEventOmitsUnsafeID(t *testing.T) {
	h := NewHub(Options{})
	c := attach(t, h, Filter{}, struct{}{})
	for _, id := range []string{"A\nevent: x", "A\revent: x", "A\x00B"} {
		h.PublishMessage(msg(id, "a@s.whatsapp.net", false), nil)
	}
	raw := string(c.buffered())
	if idLine.MatchString(raw) || strings.Contains(raw, "\nevent: x") || strings.Contains(raw, "\revent: x") || strings.Contains(raw, "\x00") {
		t.Fatalf("unsafe id reached the stream: %q", raw)
	}
	if evs := messageEvents(t, c.buffered()); len(evs) != 3 {
		t.Fatalf("want 3 events, got %d", len(evs))
	}
	h.CloseAll()
}

func TestFilters(t *testing.T) {
	h := NewHub(Options{})
	all := attach(t, h, Filter{}, struct{}{})
	onlyAna := attach(t, h, Filter{ChatJID: "a@s.whatsapp.net"}, struct{}{})
	withOwn := attach(t, h, Filter{IncludeFromMe: true}, struct{}{})

	h.PublishMessage(msg("m1", "a@s.whatsapp.net", false), nil)
	h.PublishMessage(msg("m2", "b@s.whatsapp.net", false), nil)
	h.PublishMessage(msg("m3", "a@s.whatsapp.net", true), nil)

	check := func(name string, c *Client, want []string) {
		t.Helper()
		if got := ids(messageEvents(t, c.buffered())); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("%s: got %v want %v", name, got, want)
		}
	}
	check("all", all, []string{"m1", "m2"})
	check("onlyAna", onlyAna, []string{"m1"})
	check("withOwn", withOwn, []string{"m1", "m2", "m3"})
	h.CloseAll()
}

func TestDetachAndCloseAll(t *testing.T) {
	h := NewHub(Options{})
	a := attach(t, h, Filter{}, struct{}{})
	b := attach(t, h, Filter{}, struct{}{})
	a.Detach()
	h.PublishMessage(msg("m1", "x@s.whatsapp.net", false), nil)
	if n := len(messageEvents(t, a.buffered())); n != 0 {
		t.Fatalf("detached client got %d events", n)
	}
	if n := len(messageEvents(t, b.buffered())); n != 1 {
		t.Fatalf("attached client got %d events", n)
	}

	var out bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- b.Pump(context.Background(), &out, nil) }()
	h.CloseAll()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("pump after CloseAll: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("pump did not end after CloseAll")
	}
	if len(messageEvents(t, out.Bytes())) != 1 {
		t.Fatal("queued event must be written before the stream ends")
	}
	if h.Size() != 0 {
		t.Fatalf("size = %d", h.Size())
	}
}

func TestSlowClientIsDropped(t *testing.T) {
	h := NewHub(Options{})
	killed := false
	c, _ := h.Attach(Filter{}, struct{}{}, func() { killed = true })
	c.mu.Lock()
	c.inflight = 2_000_000
	c.mu.Unlock()
	h.PublishMessage(msg("m1", "x@s.whatsapp.net", false), nil)
	if !killed {
		t.Fatal("kill was not called")
	}
	if h.Size() != 0 {
		t.Fatalf("size = %d", h.Size())
	}
	if err := c.Pump(context.Background(), &bytes.Buffer{}, nil); !errors.Is(err, ErrDropped) {
		t.Fatalf("pump err = %v", err)
	}
}

func TestClientLimit(t *testing.T) {
	h := NewHub(Options{MaxClients: 1})
	if !h.HasRoom() {
		t.Fatal("empty hub must have room")
	}
	attach(t, h, Filter{}, struct{}{})
	if h.HasRoom() {
		t.Fatal("full hub has room")
	}
	if _, ok := h.Attach(Filter{}, struct{}{}, nil); ok {
		t.Fatal("attach past the limit")
	}
	h.CloseAll()
}

// syncBuffer is a goroutine-safe writer for the pump tests.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestHeartbeatAndContextEnd(t *testing.T) {
	h := NewHub(Options{Heartbeat: 10 * time.Millisecond})
	c := attach(t, h, Filter{}, struct{}{})
	ctx, cancel := context.WithCancel(context.Background())
	out := &syncBuffer{}
	done := make(chan error, 1)
	go func() { done <- c.Pump(ctx, out, nil) }()
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(out.String(), ": ping\n\n") {
		if time.Now().After(deadline) {
			t.Fatal("no heartbeat")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if h.Size() != 0 {
		t.Fatal("pump must detach on return")
	}
}

func TestConcurrentPublish(t *testing.T) {
	h := NewHub(Options{})
	c := attach(t, h, Filter{}, struct{}{})
	out := &syncBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Pump(ctx, out, nil) }()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				h.PublishMessage(msg("m", "x@s.whatsapp.net", false), nil)
			}
		}()
	}
	wg.Wait()
	deadline := time.Now().Add(2 * time.Second)
	for strings.Count(out.String(), "event: message") < 400 {
		if time.Now().After(deadline) {
			t.Fatalf("got %d events", strings.Count(out.String(), "event: message"))
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
}

func TestMissingEvent(t *testing.T) {
	h := NewHub(Options{})
	all := attach(t, h, Filter{}, struct{}{})
	other := attach(t, h, Filter{ChatJID: "b@s.whatsapp.net"}, struct{}{})
	h.PublishMissing(domain.MissingMessage{ID: "m1", ChatJID: "a@lid", TS: 1000}, domain.Ptr("Ana"))

	want := "event: missing\ndata: {\"message\":{\"id\":\"m1\",\"chatJid\":\"a@lid\",\"senderName\":null,\"ts\":1000},\"chatName\":\"Ana\"}\n\n"
	if raw := string(all.buffered()); !strings.HasSuffix(raw, "\n\n"+want) {
		t.Fatalf("got %q", raw)
	}
	if strings.Contains(string(other.buffered()), "missing") {
		t.Fatal("the chat filter must apply")
	}
	h.CloseAll()
}
