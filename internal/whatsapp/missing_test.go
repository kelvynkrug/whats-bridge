package whatsapp

import (
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

func missingHarness(t *testing.T, timeout time.Duration) (*harness, chan domain.MissingMessage) {
	t.Helper()
	h := newHarness(t, 7)
	h.c.missingTimeout = timeout
	missing := make(chan domain.MissingMessage, 10)
	h.c.OnMissing(func(m domain.MissingMessage) { missing <- m })
	return h, missing
}

func unavailable(id, chat string, ts time.Time) *events.UndecryptableMessage {
	return &events.UndecryptableMessage{Info: textEvent(id, chat, ana, "", ts).Info, IsUnavailable: true}
}

func TestMessageOnlyOnThePhoneIsReported(t *testing.T) {
	h, missing := missingHarness(t, 10*time.Millisecond)
	h.client.lids[jid("555@lid")] = jid(ana)
	ts := time.UnixMilli(5000)
	h.client.emit(unavailable("m1", ana, ts))
	h.client.emit(unavailable("m1", ana, ts))
	select {
	case m := <-missing:
		if m.ID != "m1" || m.ChatJID != "555@lid" || m.TS != 5000 || str(m.SenderName) != "Ana" {
			t.Fatalf("missing %+v", m)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the message was never reported")
	}
	select {
	case m := <-missing:
		t.Fatalf("reported twice: %+v", m)
	case <-time.After(50 * time.Millisecond):
	}
	if m, _ := h.store.GetMessage("m1"); m != nil {
		t.Fatal("an empty message must not be stored, or the content could not be")
	}

	// The phone was off and answers later.
	if !h.live(t, textEvent("m1", ana, ana, "Como funciona?", ts)) {
		t.Fatal("the late answer must be stored")
	}
	if ids := h.receivedIDs(); len(ids) != 1 || ids[0] != "m1" {
		t.Fatalf("received %v", ids)
	}
}

func TestMessageSentByThePhoneInTimeIsNotReported(t *testing.T) {
	h, missing := missingHarness(t, 50*time.Millisecond)
	now := time.Now()
	h.client.emit(unavailable("live", ana, now))
	h.live(t, textEvent("live", ana, ana, "oi", now))
	h.client.emit(unavailable("history", ana, now))
	h.client.emit(historyEvent(conversation(ana, "", now, historyMsg("history", ana, "oi", now, false))))
	select {
	case m := <-missing:
		t.Fatalf("reported %+v", m)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestMessagesHiddenOnPurposeAreNotExpected(t *testing.T) {
	h, _ := missingHarness(t, time.Hour)
	now := time.Now()
	for id, change := range map[string]func(*events.UndecryptableMessage){
		"view once": func(e *events.UndecryptableMessage) { e.UnavailableType = events.UnavailableTypeViewOnce },
		"dropped":   func(e *events.UndecryptableMessage) { e.UnavailableType = events.UnavailableTypeSenderDrop },
		"hidden":    func(e *events.UndecryptableMessage) { e.DecryptFailMode = events.DecryptFailHide },
		"edit":      func(e *events.UndecryptableMessage) { e.Info.Edit = types.EditAttributeMessageEdit },
		"reaction":  func(e *events.UndecryptableMessage) { e.Info.Type = "reaction" },
		"own":       func(e *events.UndecryptableMessage) { e.Info.IsFromMe = true },
		"status":    func(e *events.UndecryptableMessage) { e.Info.Chat = types.StatusBroadcastJID },
	} {
		e := unavailable(id, ana, now)
		change(e)
		h.client.emit(e)
	}
	if len(h.c.missing) != 0 {
		t.Fatalf("waiting for %d messages", len(h.c.missing))
	}
	h.client.emit(&events.UndecryptableMessage{Info: textEvent("undecryptable", ana, ana, "", now).Info})
	if len(h.c.missing) != 1 {
		t.Fatal("a message that could not be decrypted must be expected")
	}
}

func TestEmptyAnswerFromThePhoneIsReported(t *testing.T) {
	h, missing := missingHarness(t, 50*time.Millisecond)
	now := time.Now()
	h.client.emit(unavailable("m1", ana, now))
	h.client.emit(&events.Message{Info: textEvent("m1", ana, ana, "", now).Info})
	select {
	case m := <-missing:
		if m.ID != "m1" {
			t.Fatalf("missing %+v", m)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("an answer without content must not stop the report")
	}
}

func TestMissingMessageOfAPreviousClientIsNotReported(t *testing.T) {
	h, missing := missingHarness(t, 30*time.Millisecond)
	h.client.emit(unavailable("m1", ana, time.Now()))
	h.c.mu.Lock()
	h.c.client = newFakeClient("new")
	h.c.mu.Unlock()
	select {
	case m := <-missing:
		t.Fatalf("reported %+v", m)
	case <-time.After(200 * time.Millisecond):
	}
}
