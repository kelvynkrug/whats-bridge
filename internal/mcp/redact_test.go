package mcp

import (
	"strings"
	"testing"
)

const testPhone = "5551999998888@s.whatsapp.net"

func mustParse(t *testing.T, s string) any {
	t.Helper()
	v, ok := parseJSONValue([]byte(s))
	if !ok {
		t.Fatalf("invalid JSON %s", s)
	}
	return v
}

func compact(t *testing.T, v any) string {
	t.Helper()
	b, err := marshalCompact(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRedactChatsRemovesPhoneJIDAndKeepsTheRest(t *testing.T) {
	out := redactChats(mustParse(t, `{"chats":[{"jid":"1@lid","name":"Fulano","isGroup":false,"lastMessageAt":1,"unreadCount":0,"phoneJid":"`+testPhone+`"}]}`))
	want := `{"chats":[{"jid":"1@lid","name":"Fulano","isGroup":false,"lastMessageAt":1,"unreadCount":0}]}`
	got := compact(t, out)
	if got != want {
		t.Fatalf("got %s", got)
	}
	if strings.Contains(got, "5551999998888") {
		t.Fatal("phone leaked")
	}
}

func TestRedactMessagesRemovesSenderPhoneJIDAndKeepsTheRest(t *testing.T) {
	out := redactMessages(mustParse(t, `{"messages":[{"id":"m1","senderJid":"1@lid","senderPhoneJid":"`+testPhone+`","text":"oi"}],"next":null}`))
	if got, want := compact(t, out), `{"messages":[{"id":"m1","senderJid":"1@lid","text":"oi"}],"next":null}`; got != want {
		t.Fatalf("got %s", got)
	}
}

func TestPayloadWithoutTheListPassesThrough(t *testing.T) {
	if got := compact(t, redactChats(mustParse(t, `{"outra":1}`))); got != `{"outra":1}` {
		t.Fatalf("got %s", got)
	}
	if redactMessages(nil) != nil {
		t.Fatal("nil must pass through")
	}
	if got := compact(t, redactChats(mustParse(t, `{"chats":"x"}`))); got != `{"chats":"x"}` {
		t.Fatalf("got %s", got)
	}
	if got := compact(t, redactChats(mustParse(t, `{"chats":[1,null,{"phoneJid":"x"}]}`))); got != `{"chats":[1,null,{}]}` {
		t.Fatalf("got %s", got)
	}
}

func TestRedactDoesNotMutateInput(t *testing.T) {
	in := mustParse(t, `{"chats":[{"jid":"1","phoneJid":"p"}]}`)
	_ = redactChats(in)
	if got := compact(t, in); got != `{"chats":[{"jid":"1","phoneJid":"p"}]}` {
		t.Fatalf("input changed: %s", got)
	}
}

func TestEncoders(t *testing.T) {
	if got := encodeURIComponent("a b/c@d!~*'()é"); got != "a%20b%2Fc%40d!~*'()%C3%A9" {
		t.Fatalf("encodeURIComponent %q", got)
	}
	if got := formEncode("a b*~é"); got != "a+b*%7E%C3%A9" {
		t.Fatalf("formEncode %q", got)
	}
	if got := buildQuery([]queryParam{{"a", nil}, {"b", false}, {"c", int64(5)}}); got != "?b=false&c=5" {
		t.Fatalf("buildQuery %q", got)
	}
	if got := buildQuery(nil); got != "" {
		t.Fatalf("empty query %q", got)
	}
}
