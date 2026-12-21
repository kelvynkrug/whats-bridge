package send

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

func (e *gateEnv) tryDraft(to string) (domain.SendDraft, error) {
	return e.gate.Draft(context.Background(), domain.DraftInput{To: to, Text: domain.Ptr("oi")}, "test")
}

func TestDraftRefusesANumberWithoutWhatsApp(t *testing.T) {
	e := newGateEnv(t, nil)
	e.conn.lookups = map[string]domain.PhoneLookup{destJID: {Registered: false}}
	_, err := e.tryDraft(destJID)
	wantCode(t, err, "NOT_ON_WHATSAPP")
}

func TestDraftGoesOnWhenTheNumberCannotBeChecked(t *testing.T) {
	e := newGateEnv(t, nil)
	e.conn.lookupErr = errors.New("offline")
	d, err := e.tryDraft(destJID)
	if err != nil || d.ChatJID != destJID || !d.NeverContacted {
		t.Fatalf("draft %+v %v", d, err)
	}
}

// A caller that gave up never gets the token, so the draft must not stay behind locking
// the chat. The lookup itself is bounded below what an MCP client waits.
func TestDraftLeavesNothingBehindWhenTheCallerGivesUp(t *testing.T) {
	e := newGateEnv(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	e.conn.lookupErr = context.Canceled
	e.conn.onLookup = func(lctx context.Context) {
		if dl, ok := lctx.Deadline(); !ok || time.Until(dl) > lookupTimeout {
			t.Errorf("lookup deadline %v", dl)
		}
		cancel()
	}
	if _, err := e.gate.Draft(ctx, domain.DraftInput{To: destJID, Text: domain.Ptr("oi")}, "test"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v, want canceled", err)
	}
	e.conn.lookupErr, e.conn.onLookup = nil, nil
	if _, err := e.tryDraft(destJID); err != nil {
		t.Errorf("the next draft must work: %v", err)
	}
}

func TestDraftChecksOnlyNumbersNeverContacted(t *testing.T) {
	e := newGateEnv(t, nil)
	e.knownContact(destJID, "Ana")
	e.draft(destJID, "oi")
	e.draft("999@lid", "oi")
	e.draft("120363000000000009@g.us", "oi")
	if len(e.conn.lookedUp) != 0 {
		t.Errorf("looked up %v", e.conn.lookedUp)
	}
}

// A Brazilian number typed with the ninth digit may be registered without it.
func TestDraftUsesTheAddressWhatsAppGives(t *testing.T) {
	const real = "555199998888@s.whatsapp.net"
	found := map[string]domain.PhoneLookup{destJID: {Registered: true, JID: real}}

	t.Run("known under the other number", func(t *testing.T) {
		e := newGateEnv(t, nil)
		e.conn.lookups = found
		e.knownContact(real, "Ana")
		d, err := e.tryDraft(destJID)
		if err != nil || d.ChatJID != real || d.NeverContacted || len(d.Warnings) != 0 {
			t.Fatalf("draft %+v %v", d, err)
		}
	})

	t.Run("blocked under the other number", func(t *testing.T) {
		e := newGateEnv(t, nil)
		e.conn.lookups = found
		e.block(`"` + real + `"`)
		_, err := e.tryDraft(destJID)
		wantCode(t, err, "BLOCKED")
	})

	t.Run("LID", func(t *testing.T) {
		e := newGateEnv(t, nil)
		e.conn.lookups = found
		e.conn.lids = map[string]string{real: "777@lid"}
		d, err := e.tryDraft(destJID)
		if err != nil || d.ChatJID != "777@lid" || !d.NeverContacted {
			t.Fatalf("draft %+v %v", d, err)
		}
		if !strings.HasSuffix(d.MaskedNumber, "8888") {
			t.Errorf("masked %q, want the phone and not the LID", d.MaskedNumber)
		}
		snap, err := e.gate.Snapshot(context.Background())
		if err != nil || len(snap.Drafts) != 1 || snap.Drafts[0].MaskedNumber != d.MaskedNumber {
			t.Errorf("dashboard shows %+v %v, want %q", snap.Drafts, err, d.MaskedNumber)
		}
	})
}
