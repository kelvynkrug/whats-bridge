package waproto

import (
	"testing"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func TestSetTimerReachesTheContent(t *testing.T) {
	image := func() *waE2E.Message { return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}} }
	cases := map[string]*waE2E.Message{
		"plain text": {Conversation: proto.String("oi")},
		"quoted text": {ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("oi"),
			ContextInfo: &waE2E.ContextInfo{StanzaID: proto.String("q1")}}},
		"image":     image(),
		"view once": {ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: image()}},
		"document with caption": {DocumentWithCaptionMessage: &waE2E.FutureProofMessage{
			Message: &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{}}}},
	}
	for name, m := range cases {
		SetTimer(m, 86400, 1700000000)
		inner, _ := Unwrap(m)
		seconds, setAt, ok := Timer(inner)
		if !ok || seconds != 86400 || setAt != 1700000000 {
			t.Errorf("%s: timer %d %d %v", name, seconds, setAt, ok)
		}
	}
	quoted := cases["quoted text"].GetExtendedTextMessage()
	if quoted.GetText() != "oi" || quoted.GetContextInfo().GetStanzaID() != "q1" {
		t.Errorf("the quote must stay: %v", quoted)
	}
}

func TestTimerOfMessagesThatSayNothing(t *testing.T) {
	for name, m := range map[string]*waE2E.Message{
		"nil":        nil,
		"plain text": {Conversation: proto.String("oi")},
		"no timer":   {ExtendedTextMessage: &waE2E.ExtendedTextMessage{ContextInfo: &waE2E.ContextInfo{}}},
		"revoke":     {ProtocolMessage: &waE2E.ProtocolMessage{Type: waE2E.ProtocolMessage_REVOKE.Enum()}},
	} {
		if _, _, ok := Timer(m); ok {
			t.Errorf("%s: says something about the timer", name)
		}
	}
}
