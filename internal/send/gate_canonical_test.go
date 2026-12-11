package send

import (
	"context"
	"testing"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

// A person reached by phone JID and by LID is one conversation: a pending draft on one
// blocks the other, and a message stored under the LID chat can be quoted when the agent
// addresses the phone.
func TestGateTreatsPhoneAndLIDAsOneChat(t *testing.T) {
	e := newGateEnv(t, nil)
	const lid = "111111111111111@lid"
	e.conn.lids = map[string]string{destJID: lid}
	e.knownContact(destJID, "Ana")
	e.message("q1", lid, 5, nil)

	d, err := e.gate.Draft(context.Background(), domain.DraftInput{To: destJID, Text: domain.Ptr("oi"), QuoteMessageID: domain.Ptr("q1")}, "test")
	if err != nil {
		t.Fatalf("quote of the LID chat through the phone JID: %v", err)
	}
	if d.ChatJID != lid {
		t.Errorf("draft chat %q, want the LID", d.ChatJID)
	}
	if d.NeverContacted {
		t.Error("the phone's contact history must count for the LID")
	}
	_, err = e.gate.Draft(context.Background(), domain.DraftInput{To: lid, Text: domain.Ptr("de novo")}, "test")
	wantCode(t, err, "DRAFT_ALREADY_PENDING")
}
