package send

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/config"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

var errTest = errors.New("network down")

// longText makes a plan of several seconds even before the first bubble.
var longText = strings.Repeat("this is a long message that takes a while to type. ", 6)

func slowEnv(t *testing.T) *gateEnv {
	e := newGateEnv(t, func(c *config.Config) { c.SendMaxDelay = time.Minute })
	e.knownContact(destJID, "Ana")
	return e
}

// startSlowSend confirms a long send and waits until its human delay is running.
func startSlowSend(t *testing.T, e *gateEnv) string {
	t.Helper()
	d := e.draft(destJID, longText)
	sendID, _, err := e.gate.Confirm(context.Background(), d.ConfirmToken, false, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return e.send(sendID).Stage == "typing" })
	return sendID
}

func TestGateCancelInterruptsARunningSendImmediately(t *testing.T) {
	e := slowEnv(t)
	sendID := startSlowSend(t, e)

	snap, err := e.gate.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Sends) != 1 || snap.Sends[0].SendID != sendID || snap.Sends[0].Stage != "typing" {
		t.Fatalf("running sends %+v", snap.Sends)
	}

	start := time.Now()
	cancelled, stage, err := e.gate.Cancel(context.Background(), sendID)
	if err != nil || !cancelled || stage != "typing" {
		t.Fatalf("cancel %v %s %v", cancelled, stage, err)
	}
	if st := e.waitSend(sendID); st != "cancelled" {
		t.Fatalf("stage %s", st)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("cancel took %v", elapsed)
	}
	if !e.send(sendID).Cancelled || len(e.conn.sentTexts()) != 0 {
		t.Fatalf("nothing may be sent after cancel: %v", e.conn.sentTexts())
	}
	waitFor(t, func() bool { return hasItem(e.conn.snapshotCalls(), "offline") })

	// Already finished: nothing to cancel, the final stage comes back.
	cancelled, stage, err = e.gate.Cancel(context.Background(), sendID)
	if err != nil || cancelled || stage != "cancelled" {
		t.Fatalf("second cancel %v %s %v", cancelled, stage, err)
	}
	_, _, err = e.gate.Cancel(context.Background(), "nope")
	wantCode(t, err, "NOT_FOUND")
}

func TestGateShutdownCancelsRunningSendsAndRefusesConfirms(t *testing.T) {
	e := slowEnv(t)
	sendID := startSlowSend(t, e)
	e.knownContact(otherJID, "Caio")
	pending := e.draft(otherJID, "after shutdown")

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	if err := e.gate.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("shutdown took %v", elapsed)
	}
	// Shutdown waited for the send goroutine: the outcome is already recorded.
	if st := e.send(sendID).Stage; st != "cancelled" {
		t.Fatalf("stage %s", st)
	}
	if !hasItem(e.conn.snapshotCalls(), "offline") {
		t.Fatal("the send must end offline")
	}
	events, err := e.store.RecentAudit(10)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ev := range events {
		if ev.Action == domain.AuditSendCancelled && ev.Detail["reason"] == "shutdown" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no shutdown cancel in the audit: %+v", events)
	}

	_, _, err = e.gate.Confirm(context.Background(), pending.ConfirmToken, false, nil, "test")
	wantCode(t, err, "SHUTTING_DOWN")
	if st := e.draftStatus(pending.ConfirmToken); st != "pending" {
		t.Fatalf("status %s", st)
	}
}

// N parallel confirms with the hourly limit at N-1: the mutex makes the count and the
// insert atomic, so exactly one is refused.
func TestGateParallelConfirmsRespectTheHourlyLimit(t *testing.T) {
	const n = 8
	e := newGateEnv(t, func(c *config.Config) { c.SendsPerHour = n - 1 })
	tokens := make([]string, n)
	for i := range n {
		jid := fmt.Sprintf("55519000000%02d@s.whatsapp.net", i)
		e.knownContact(jid, fmt.Sprintf("Contact %d", i))
		tokens[i] = e.draft(jid, "hi").ConfirmToken
	}

	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make([]error, n)
	ids := make([]string, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			ids[i], _, errs[i] = e.gate.Confirm(context.Background(), tokens[i], false, nil, "test")
		}()
	}
	close(start)
	wg.Wait()

	refused := 0
	for i, err := range errs {
		if err != nil {
			wantRateLimited(t, err, ScopeHour)
			refused++
			if st := e.draftStatus(tokens[i]); st != "pending" {
				t.Fatalf("refused token burned: %s", st)
			}
			continue
		}
		e.waitSend(ids[i])
	}
	if refused != 1 {
		t.Fatalf("%d confirms refused, want 1", refused)
	}
	if got := len(e.conn.sentTexts()); got != n-1 {
		t.Fatalf("%d sends went out", got)
	}
}

// Two drafts for the same chat at the same time: exactly one wins.
func TestGateParallelDraftsOnePerChat(t *testing.T) {
	const n = 6
	e := newGateEnv(t, nil)
	e.knownContact(destJID, "Ana")
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = e.gate.Draft(context.Background(), domain.DraftInput{To: destJID, Text: domain.Ptr("hi")}, "test")
		}()
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
		} else {
			wantCode(t, err, "DRAFT_ALREADY_PENDING")
		}
	}
	if ok != 1 {
		t.Fatalf("%d drafts created", ok)
	}
}

func TestGateSnapshotShowsDraftsWithoutTokenAndDiscardsByID(t *testing.T) {
	e := newGateEnv(t, func(c *config.Config) { c.SendsPerHour = 10 })
	e.knownContact(destJID, "Ana")
	d, err := e.gate.Draft(context.Background(), domain.DraftInput{To: destJID, Text: domain.Ptr("Chego às 21h.")}, "agent-x")
	if err != nil {
		t.Fatal(err)
	}
	snap, err := e.gate.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snap.SendsPerHour != 10 || snap.QuietHours.Active || snap.DraftTTLMs != 60_000 || snap.Sends == nil {
		t.Fatalf("snapshot %+v", snap)
	}
	if len(snap.Drafts) != 1 {
		t.Fatalf("drafts %+v", snap.Drafts)
	}
	view := snap.Drafts[0]
	if view.ID != DraftIDFor(d.ConfirmToken) || view.Name == nil || *view.Name != "Ana" ||
		view.MaskedNumber != "+55 51 ****-8888" || !reflect.DeepEqual(view.Bubbles, []string{"Chego às 21h."}) ||
		view.Agent == nil || *view.Agent != "agent-x" || view.Action != domain.ActionSend {
		t.Fatalf("view %+v", view)
	}
	raw, _ := json.Marshal(snap)
	if strings.Contains(string(raw), d.ConfirmToken) {
		t.Fatal("the token never leaves in the snapshot")
	}

	_, err = e.gate.DiscardByID(context.Background(), "0000000000000000", "dashboard")
	wantCode(t, err, "DRAFT_NOT_FOUND")
	ok, err := e.gate.DiscardByID(context.Background(), view.ID, "dashboard")
	if err != nil || !ok {
		t.Fatalf("discard %v %v", ok, err)
	}
	snap, _ = e.gate.Snapshot(context.Background())
	if len(snap.Drafts) != 0 {
		t.Fatalf("drafts %+v", snap.Drafts)
	}
	if st := e.draftStatus(d.ConfirmToken); st != "cancelled" {
		t.Fatalf("status %s", st)
	}
	_, _, err = e.gate.Confirm(context.Background(), d.ConfirmToken, false, nil, "test")
	wantCode(t, err, "DRAFT_NOT_FOUND")
	_, err = e.gate.Discard(context.Background(), "nope", "test")
	wantCode(t, err, "DRAFT_NOT_FOUND")
}

// The dashboard approves a draft an agent created: by id, with the checks of Confirm,
// once, and the audit says who confirmed.
func TestGateConfirmByIDRunsTheChecksOfConfirm(t *testing.T) {
	e := newGateEnv(t, nil)
	ctx := context.Background()
	d := e.draft(destJID, "hi from the agent")
	id := DraftIDFor(d.ConfirmToken)

	_, _, err := e.gate.ConfirmByID(ctx, "0000000000000000", false, nil, "dashboard")
	wantCode(t, err, "DRAFT_NOT_FOUND")
	_, _, err = e.gate.ConfirmByID(ctx, d.ConfirmToken, false, nil, "dashboard")
	wantCode(t, err, "DRAFT_NOT_FOUND")

	_, _, err = e.gate.ConfirmByID(ctx, id, false, nil, "dashboard")
	wantCode(t, err, "CONFIRMATION_REQUIRED")
	if st := e.draftStatus(d.ConfirmToken); st != "pending" {
		t.Fatalf("the draft must survive the refusal, got %s", st)
	}

	sendID, eta, err := e.gate.ConfirmByID(ctx, id, false, []string{"NEVER_CONTACTED"}, "dashboard")
	if err != nil {
		t.Fatal(err)
	}
	if eta != d.EstimatedDelayMs {
		t.Fatalf("eta %d, draft %d", eta, d.EstimatedDelayMs)
	}
	if st := e.waitSend(sendID); st != "done" {
		t.Fatalf("stage %s", st)
	}
	if got := e.conn.sentTexts(); !reflect.DeepEqual(got, []string{"hi from the agent"}) {
		t.Fatalf("sent %v", got)
	}
	if s := e.send(sendID); s == nil || s.Agent == nil || *s.Agent != "dashboard" {
		t.Fatalf("the send must be recorded under the dashboard, got %+v", s)
	}
	events, err := e.store.RecentAudit(50)
	if err != nil {
		t.Fatal(err)
	}
	var confirmed *domain.AuditEvent
	for i := range events {
		if events[i].Action == domain.AuditSendConfirmed {
			confirmed = &events[i]
		}
	}
	if confirmed == nil || confirmed.Agent != "dashboard" {
		t.Fatalf("the audit must say the dashboard confirmed, got %+v", confirmed)
	}
	detail := confirmed.Detail
	if detail["sendId"] != sendID || detail["draftId"] != id || detail["draftedBy"] != "test" {
		t.Fatalf("audit detail %v", confirmed.Detail)
	}

	_, _, err = e.gate.ConfirmByID(ctx, id, false, []string{"NEVER_CONTACTED"}, "dashboard")
	wantCode(t, err, "DRAFT_NOT_FOUND")
	_, _, err = e.gate.Confirm(ctx, d.ConfirmToken, false, []string{"NEVER_CONTACTED"}, "test")
	wantCode(t, err, "DRAFT_NOT_FOUND")
}

func TestGateConfirmByIDRefusesEditAndDeleteDrafts(t *testing.T) {
	for _, action := range []string{"edit", "delete"} {
		e := newGateEnv(t, nil)
		e.message("m1", destJID, 1, func(m *domain.StoredMessage) { m.FromMe = true; m.Text = domain.Ptr("old text") })
		var d domain.SendDraft
		var err error
		if action == "edit" {
			d, err = e.gate.DraftEdit(context.Background(), "m1", "new text", "test")
		} else {
			d, err = e.gate.DraftDelete(context.Background(), "m1", "test")
		}
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		_, _, err = e.gate.ConfirmByID(context.Background(), DraftIDFor(d.ConfirmToken), false, nil, "dashboard")
		wantCode(t, err, "WRONG_DRAFT_ACTION")
		if st := e.draftStatus(d.ConfirmToken); st != "pending" {
			t.Fatalf("%s: status %s", action, st)
		}
	}
}

// The refusals of Confirm hold by id too: an expired draft, a chat blocked after the draft,
// the volume limits and the quiet hours.
func TestGateConfirmByIDKeepsTheRefusalsOfConfirm(t *testing.T) {
	ctx := context.Background()

	t.Run("expired", func(t *testing.T) {
		e := newGateEnv(t, nil)
		e.knownContact(destJID, "Ana")
		d := e.draft(destJID, "hi")
		real := e.gate.now
		e.gate.now = func() time.Time { return real().Add(time.Hour) }
		_, _, err := e.gate.ConfirmByID(ctx, DraftIDFor(d.ConfirmToken), false, nil, "dashboard")
		wantCode(t, err, "DRAFT_NOT_FOUND")
		if got := e.conn.sentTexts(); len(got) != 0 {
			t.Fatalf("sent %v", got)
		}
	})

	t.Run("blocked", func(t *testing.T) {
		e := newGateEnv(t, nil)
		e.knownContact(destJID, "Ana")
		d := e.draft(destJID, "hi")
		e.block(`"` + destJID + `"`)
		_, _, err := e.gate.ConfirmByID(ctx, DraftIDFor(d.ConfirmToken), false, nil, "dashboard")
		wantCode(t, err, "BLOCKED")
	})

	t.Run("rate limited", func(t *testing.T) {
		e := newGateEnv(t, func(c *config.Config) { c.SendsPerHour = 1 })
		e.knownContact(destJID, "Ana")
		e.knownContact(otherJID, "Caio")
		first, second := e.draft(destJID, "hi"), e.draft(otherJID, "hi")
		sendID, _, err := e.gate.ConfirmByID(ctx, DraftIDFor(first.ConfirmToken), false, nil, "dashboard")
		if err != nil {
			t.Fatal(err)
		}
		e.waitSend(sendID)
		_, _, err = e.gate.ConfirmByID(ctx, DraftIDFor(second.ConfirmToken), false, nil, "dashboard")
		ae := wantCode(t, err, "RATE_LIMITED")
		if scope := ae.Detail.(map[string]any)["scope"]; scope != "hour" {
			t.Fatalf("scope %v", scope)
		}
		if st := e.draftStatus(second.ConfirmToken); st != "pending" {
			t.Fatalf("status %s", st)
		}
	})

	t.Run("quiet hours", func(t *testing.T) {
		now := time.Now()
		minute := now.Hour()*60 + now.Minute()
		e := newGateEnv(t, func(c *config.Config) {
			c.QuietHours = config.QuietHours{StartMinute: minute, EndMinute: (minute + 2) % 1440, Raw: "now"}
		})
		e.knownContact(destJID, "Ana")
		d := e.draft(destJID, "late message")
		id := DraftIDFor(d.ConfirmToken)
		_, _, err := e.gate.ConfirmByID(ctx, id, false, nil, "dashboard")
		ae := wantCode(t, err, "CONFIRMATION_REQUIRED")
		if !reflect.DeepEqual(ae.Detail, map[string]any{"missing": []string{"urgent"}}) {
			t.Fatalf("detail %v", ae.Detail)
		}
		sendID, _, err := e.gate.ConfirmByID(ctx, id, true, nil, "dashboard")
		if err != nil {
			t.Fatal(err)
		}
		e.waitSend(sendID)
	})
}
