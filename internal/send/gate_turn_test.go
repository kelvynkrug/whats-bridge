package send

import (
	"context"
	"testing"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/config"
)

const testGap = 2 * time.Second

func gapEnv(t *testing.T, gap, maxDelay time.Duration) *gateEnv {
	e := newGateEnv(t, func(c *config.Config) {
		c.SendGapMin, c.SendGapMax = gap, gap
		c.SendMaxDelay = maxDelay
	})
	e.knownContact(destJID, "Ana")
	e.knownContact(otherJID, "Caio")
	return e
}

func (e *gateEnv) confirm(to, text string) string {
	e.t.Helper()
	id, _, err := e.gate.Confirm(context.Background(), e.draft(to, text).ConfirmToken, false, nil, "test")
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

// One send at a time: a send to someone else waits queued for the running one, then for
// the gap after it ended.
func TestGateSendsOneAtATimeWithAGapBetweenRecipients(t *testing.T) {
	e := gapEnv(t, testGap, time.Minute)
	first := startSlowSend(t, e)
	second := e.confirm(otherJID, "oi")
	time.Sleep(100 * time.Millisecond)
	if st := e.send(second).Stage; st != "queued" {
		t.Fatalf("the second send must wait queued, stage %s", st)
	}
	if _, _, err := e.gate.Cancel(context.Background(), first); err != nil {
		t.Fatal(err)
	}
	e.waitSend(first)
	if st := e.waitSend(second); st != "done" {
		t.Fatalf("second send %s", st)
	}

	// The first send was cancelled before any bubble: it does not count as the last one.
	third := e.confirm(destJID, "tudo bem?")
	if st := e.waitSend(third); st != "done" {
		t.Fatalf("third send %s", st)
	}
	gap := *e.send(third).FinishedAt - *e.send(second).FinishedAt
	if gap < testGap.Milliseconds() {
		t.Fatalf("only %dms between two recipients", gap)
	}
}

// The same recipient again needs no gap (the per chat interval is a separate rule).
func TestGateSameRecipientHasNoGap(t *testing.T) {
	e := gapEnv(t, testGap, 200*time.Millisecond)
	first := e.confirm(destJID, "oi")
	e.waitSend(first)
	start := time.Now()
	second := e.confirm(destJID, "tudo bem?")
	e.waitSend(second)
	if elapsed := time.Since(start); elapsed >= testGap {
		t.Fatalf("same recipient waited %v", elapsed)
	}
}

// A queued send can be cancelled while it waits for the gap, at once.
func TestGateCancelWhileWaitingForTheGap(t *testing.T) {
	e := gapEnv(t, time.Minute, 200*time.Millisecond)
	e.waitSend(e.confirm(destJID, "oi"))
	waiting := e.confirm(otherJID, "oi")
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	if ok, _, err := e.gate.Cancel(context.Background(), waiting); err != nil || !ok {
		t.Fatalf("cancel %v %v", ok, err)
	}
	if st := e.waitSend(waiting); st != "cancelled" {
		t.Fatalf("stage %s", st)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("cancel took %v", elapsed)
	}
}
