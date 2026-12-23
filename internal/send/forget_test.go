package send

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/kelvynkrug/whats-bridge/internal/config"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/store"
	"github.com/kelvynkrug/whats-bridge/internal/whatsapp"
)

const destLID = "333333333333333@lid"

func (e *gateEnv) forget(chat string) domain.ForgottenChat {
	e.t.Helper()
	out, err := e.gate.ForgetChat(context.Background(), chat, "test")
	if err != nil {
		e.t.Fatalf("forget %s: %v", chat, err)
	}
	return out
}

func (e *gateEnv) hasMessage(id string) bool {
	e.t.Helper()
	m, err := e.store.GetMessage(id)
	if err != nil {
		e.t.Fatal(err)
	}
	return m != nil
}

// The chat is stored under the LID and the caller only knows the phone.
func TestForgetChatByPhone(t *testing.T) {
	e := newGateEnv(t, func(c *config.Config) { c.MediaDir = filepath.Join(t.TempDir(), "media") })
	e.conn.lids = map[string]string{destJID: destLID}
	e.knownContact(destLID, "Ana")
	e.message("a1", destLID, 5, nil)
	e.message("a2", destLID, 4, func(m *domain.StoredMessage) { m.HasMedia, m.Type = true, domain.TypeAudio })
	e.message("b1", "5551900000000@s.whatsapp.net", 3, nil)
	pending := e.draft(destJID, "oi")
	audio := filepath.Join(store.ChatMediaDir(e.cfg.MediaDir, destLID), "a2.ogg")
	if err := errors.Join(os.MkdirAll(filepath.Dir(audio), 0o700), os.WriteFile(audio, []byte("x"), 0o600),
		e.store.SaveMedia(domain.MediaArtifact{MessageID: "a2", Kind: domain.KindAudio, Path: audio, Bytes: 1})); err != nil {
		t.Fatal(err)
	}

	out := e.forget(destJID)
	slices.Sort(out.ChatJIDs)
	if !slices.Equal(out.ChatJIDs, []string{destLID, destJID}) || out.Messages != 2 || out.MediaFiles != 1 {
		t.Fatalf("%+v", out)
	}
	if e.hasMessage("a1") || e.hasMessage("a2") || !e.hasMessage("b1") {
		t.Error("wrong messages deleted")
	}
	if _, err := os.Stat(filepath.Dir(audio)); !os.IsNotExist(err) {
		t.Errorf("media folder still there: %v", err)
	}
	if !slices.Contains(e.conn.calls, "forget "+destJID+" "+destLID) {
		t.Errorf("the session was not cleared: %q", e.conn.calls)
	}
	_, _, err := e.gate.Confirm(context.Background(), pending.ConfirmToken, false, nil, "test")
	wantCode(t, err, "DRAFT_NOT_FOUND")

	audit, err := e.store.RecentAudit(1)
	if err != nil || len(audit) != 1 || audit[0].Action != domain.AuditChatForgotten || *audit[0].ChatJID != destJID ||
		audit[0].Detail["messages"] != float64(2) || audit[0].Detail["mediaFiles"] != float64(1) {
		t.Errorf("audit %+v %v", audit, err)
	}
	if again := e.forget(destJID); again.Messages != 0 || again.MediaFiles != 0 {
		t.Errorf("second call %+v", again)
	}
}

// The person's words also went to the owner's chat, in the question and in the answer to it.
func TestForgetChatTakesTheConsultationFromTheOwnersChat(t *testing.T) {
	e := newApprovalEnv(t, nil)
	e.cfg.AutoReply.OwnerJID = owner
	e.ownerSays("other", "bom dia", 0)
	sendID, err := e.approvedReply(customer, "admin-1")
	if err != nil {
		t.Fatal(err)
	}
	e.waitSend(sendID)
	before, err := e.store.ListMessages(owner, 10, nil)
	if err != nil || len(before) != 3 {
		t.Fatalf("precondition: the question, the answer and one more, got %d %v", len(before), err)
	}

	e.forget(customer)
	left, err := e.store.ListMessages(owner, 10, nil)
	if err != nil || len(left) != 1 || left[0].ID != "other" {
		t.Errorf("owner's chat %+v %v", left, err)
	}
	if !e.approvalUsed("admin-1") {
		t.Error("the approval could be used again")
	}
}

func TestForgetChatRefusals(t *testing.T) {
	e := newGateEnv(t, nil)
	e.cfg.AutoReply.OwnerJID = destJID
	e.conn.lids = map[string]string{destJID: destLID}
	e.message("a1", destLID, 5, nil)
	for _, chat := range []string{"123-456@g.us", "status@broadcast", "123@newsletter", "nope", destJID, destLID} {
		_, err := e.gate.ForgetChat(context.Background(), chat, "test")
		wantCode(t, err, "VALIDATION")
	}
	if !e.hasMessage("a1") {
		t.Error("the owner's chat was deleted")
	}
}

func TestForgetChatWaitsForASendOnItsWay(t *testing.T) {
	e := slowEnv(t)
	e.message("a1", destJID, 5, nil)
	sendID := startSlowSend(t, e)
	_, err := e.gate.ForgetChat(context.Background(), destJID, "test")
	wantCode(t, err, "SEND_IN_PROGRESS")
	if !e.hasMessage("a1") {
		t.Error("deleted under a send")
	}
	if _, _, err := e.gate.Cancel(context.Background(), sendID); err != nil {
		t.Fatal(err)
	}
	e.waitSend(sendID)
	waitFor(t, func() bool { return !e.gate.isSendingAbout([]string{destJID}) })
	if out := e.forget(destJID); out.Messages != 1 {
		t.Errorf("%+v", out)
	}
}

// A question to the owner goes to another chat with the words of the person. Stored after the
// delete, nothing would tie it to them.
func TestForgetChatWaitsForAQuestionAboutThePerson(t *testing.T) {
	e := newConsultEnv(t, nil)
	e.cfg.AutoReply.OwnerJID = owner
	e.gate.turn <- struct{}{} // Another send holds the turn.
	sendID, _, err := e.auto.Reply(context.Background(), domain.AutoReplyInput{
		ChatJID: owner, Text: "Consulta #2: o que respondo?", ConsultForChat: domain.Ptr(customer),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.gate.ForgetChat(context.Background(), customer, "test")
	wantCode(t, err, "SEND_IN_PROGRESS")
	<-e.gate.turn
	e.waitSend(sendID)
	waitFor(t, func() bool { return !e.gate.isSendingAbout([]string{customer}) })

	e.forget(customer)
	left, err := e.store.ListMessages(owner, 10, nil)
	if err != nil || len(left) != 0 {
		t.Errorf("owner's chat %+v %v", left, err)
	}
}

// Without the session the LID of the phone is unknown: nothing is deleted halfway.
func TestForgetChatNeedsTheSession(t *testing.T) {
	e := newGateEnv(t, nil)
	e.conn.forgetErr = whatsapp.ErrNotConnected
	e.message("a1", destJID, 5, nil)
	if _, err := e.gate.ForgetChat(context.Background(), destJID, "test"); !errors.Is(err, whatsapp.ErrNotConnected) {
		t.Fatalf("err = %v", err)
	}
	if !e.hasMessage("a1") {
		t.Error("deleted without the session")
	}
}
