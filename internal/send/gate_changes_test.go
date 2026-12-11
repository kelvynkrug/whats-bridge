package send

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/kelvynkrug/whats-bridge/internal/config"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

// Edit and delete through the gate: the same two-step protocol as a send, only for the
// user's own messages within WhatsApp's window, and a token of one kind does not work in
// the other's confirm.

const (
	anaJID  = "5551999998888@s.whatsapp.net"
	betoJID = "5551988887777@s.whatsapp.net"
	caioJID = "5551977776666@s.whatsapp.net"
)

func changesEnv(t *testing.T) *gateEnv {
	e := newGateEnv(t, func(c *config.Config) {
		c.SendsPerHour = 10
		c.SendsPerDay = 40
		c.NewContactsPerDay = 3
	})
	e.message("recent", anaJID, 2, nil)
	e.message("old", anaJID, 20, nil)
	e.message("photo", betoJID, 1, func(m *domain.StoredMessage) {
		m.Type, m.HasMedia, m.Text = domain.TypeImage, true, domain.Ptr("[Image] beach")
	})
	e.message("hers", anaJID, 1, func(m *domain.StoredMessage) { m.FromMe, m.SenderJID = false, domain.Ptr(anaJID) })
	e.message("ancient", caioJID, 3*24*60, nil)
	return e
}

func TestGateEditDraftPreviewsAndOnlyTheEditConfirmRuns(t *testing.T) {
	e := changesEnv(t)
	ctx := context.Background()
	d, err := e.gate.DraftEdit(ctx, "recent", "fixed text", "test")
	if err != nil {
		t.Fatal(err)
	}
	if d.Action != domain.ActionEdit || d.TargetPreview == nil || *d.TargetPreview.Text != "text of recent" {
		t.Fatalf("draft %+v", d)
	}
	if !reflect.DeepEqual(d.Bubbles, []string{"fixed text"}) || len(d.Warnings) != 0 {
		t.Fatalf("bubbles %v warnings %v", d.Bubbles, d.Warnings)
	}
	if calls := e.conn.snapshotCalls(); len(calls) != 0 {
		t.Fatalf("the draft changes nothing: %v", calls)
	}

	// An edit token on the send confirm would go out as a new message: refused, not burned.
	_, _, err = e.gate.Confirm(ctx, d.ConfirmToken, false, nil, "test")
	ae := wantCode(t, err, "WRONG_DRAFT_ACTION")
	if !reflect.DeepEqual(ae.Detail, map[string]any{"action": domain.ActionEdit}) {
		t.Fatalf("detail %v", ae.Detail)
	}
	_, err = e.gate.ConfirmChange(ctx, d.ConfirmToken, domain.ActionDelete, "test")
	wantCode(t, err, "WRONG_DRAFT_ACTION")
	if st := e.draftStatus(d.ConfirmToken); st != "pending" {
		t.Fatalf("status %s", st)
	}

	done, err := e.gate.ConfirmChange(ctx, d.ConfirmToken, domain.ActionEdit, "test")
	if err != nil {
		t.Fatal(err)
	}
	if done != (domain.MessageChangeDone{Action: domain.ActionEdit, MessageID: "recent", ChatJID: anaJID}) {
		t.Fatalf("done %+v", done)
	}
	if got := e.conn.snapshotCalls(); !reflect.DeepEqual(got, []string{"edit " + anaJID + " recent fixed text"}) {
		t.Fatalf("calls %v", got)
	}
	_, err = e.gate.ConfirmChange(ctx, d.ConfirmToken, domain.ActionEdit, "test")
	wantCode(t, err, "DRAFT_NOT_FOUND")
}

func TestGateEditOnlyOwnTextWithin15MinutesAndDifferent(t *testing.T) {
	e := changesEnv(t)
	ctx := context.Background()
	_, err := e.gate.DraftEdit(ctx, "missing", "x", "test")
	wantCode(t, err, "NOT_FOUND")
	_, err = e.gate.DraftEdit(ctx, "hers", "x", "test")
	wantCode(t, err, "NOT_OWN_MESSAGE")
	_, err = e.gate.DraftEdit(ctx, "old", "x", "test")
	wantCode(t, err, "EDIT_WINDOW_EXPIRED")
	_, err = e.gate.DraftEdit(ctx, "photo", "x", "test")
	wantCode(t, err, "EDIT_NOT_SUPPORTED")
	_, err = e.gate.DraftEdit(ctx, "old", "  ", "test")
	wantCode(t, err, "VALIDATION")
	e.message("same", caioJID, 1, nil)
	_, err = e.gate.DraftEdit(ctx, "same", "text of same", "test")
	wantCode(t, err, "VALIDATION")
	e.message("gone", caioJID, 1, nil)
	if _, err := e.store.ApplyMessageChange(domain.MessageChange{Kind: "revoke", ChatJID: caioJID, TargetID: "gone", FromMe: true, At: nowMs()}); err != nil {
		t.Fatal(err)
	}
	_, err = e.gate.DraftDelete(ctx, "gone", "test")
	wantCode(t, err, "MESSAGE_DELETED")
}

func TestGateEditWindowCheckedAgainAtConfirm(t *testing.T) {
	e := changesEnv(t)
	ctx := context.Background()
	d, err := e.gate.DraftEdit(ctx, "recent", "fixed text", "test")
	if err != nil {
		t.Fatal(err)
	}
	// The window closes while the human reads the preview.
	e.message("recent", anaJID, 16, nil)
	_, err = e.gate.ConfirmChange(ctx, d.ConfirmToken, domain.ActionEdit, "test")
	wantCode(t, err, "EDIT_WINDOW_EXPIRED")
	if st := e.draftStatus(d.ConfirmToken); st != "pending" {
		t.Fatalf("status %s", st)
	}
}

func TestGateDeleteWithin2DaysOneDraftPerChatNoVolumeLimits(t *testing.T) {
	e := changesEnv(t)
	ctx := context.Background()
	_, err := e.gate.DraftDelete(ctx, "ancient", "test")
	wantCode(t, err, "DELETE_WINDOW_EXPIRED")
	_, err = e.gate.DraftDelete(ctx, "hers", "test")
	wantCode(t, err, "NOT_OWN_MESSAGE")

	// Hourly limit exceeded: a new send would stop, a delete does not.
	for range 10 {
		e.pastSend(caioJID, nowMs(), false)
	}
	d, err := e.gate.DraftDelete(ctx, "photo", "test")
	if err != nil {
		t.Fatal(err)
	}
	if d.Action != domain.ActionDelete || d.TargetPreview.MessageID != "photo" || len(d.Bubbles) != 0 || d.Bubbles == nil {
		t.Fatalf("draft %+v", d)
	}
	e.message("another-from-beto", betoJID, 1, nil)
	_, err = e.gate.DraftEdit(ctx, "another-from-beto", "another", "test")
	ae := wantCode(t, err, "DRAFT_ALREADY_PENDING")
	raw, _ := json.Marshal(ae.Detail)
	if strings.Contains(string(raw), d.ConfirmToken) {
		t.Fatal("token leaked")
	}

	done, err := e.gate.ConfirmChange(ctx, d.ConfirmToken, domain.ActionDelete, "test")
	if err != nil {
		t.Fatal(err)
	}
	if done.Action != domain.ActionDelete || !hasItem(e.conn.snapshotCalls(), "delete "+betoJID+" photo") {
		t.Fatalf("done %+v calls %v", done, e.conn.snapshotCalls())
	}
}

func TestGateChangeBlockedAtDraft(t *testing.T) {
	e := changesEnv(t)
	e.message("broadcast", "123@broadcast", 1, nil)
	_, err := e.gate.DraftDelete(context.Background(), "broadcast", "test")
	wantCode(t, err, "BLOCKED")
}
