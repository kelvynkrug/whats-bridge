package send

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/config"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/store"
)

const otherCustomer = "5551955556666@s.whatsapp.net"

// newConsultEnv is a consultation in progress: the customer wrote, the mode answered "I will
// check with the team" and asked the owner about the customer in the owner's chat.
func newConsultEnv(t *testing.T, adjust func(c *config.AutoReply)) *autoEnv {
	t.Helper()
	e := newOwnerEnv(t, adjust)
	first, err := e.reply(customer, "Vou confirmar com o time e já te falo")
	if err != nil {
		t.Fatal(err)
	}
	e.waitSend(first)
	e.consult(customer)
	return e
}

// newApprovalEnv adds the owner's answer to the consultation: a /admin in the owner's chat.
func newApprovalEnv(t *testing.T, adjust func(c *config.AutoReply)) *autoEnv {
	t.Helper()
	e := newConsultEnv(t, adjust)
	e.ownerSays("admin-1", "/admin #1 pode seguir, vamos ajustar", 0)
	return e
}

// consult asks the owner about client through the mode and waits for it to be delivered.
func (e *autoEnv) consult(client string) {
	e.t.Helper()
	sendID, _, err := e.auto.Reply(context.Background(), domain.AutoReplyInput{
		ChatJID: owner, Text: "Consulta #1: posso confirmar?", ConsultForChat: domain.Ptr(client),
	})
	if err != nil {
		e.t.Fatal(err)
	}
	if st := e.waitSend(sendID); st != "done" {
		e.t.Fatalf("consult stage %s", st)
	}
	time.Sleep(5 * time.Millisecond)
}

func (e *autoEnv) ownerSays(id, text string, minutesAgo float64) {
	e.t.Helper()
	e.message(id, owner, minutesAgo, func(m *domain.StoredMessage) {
		m.FromMe = false
		m.SenderJID = domain.Ptr(owner)
		m.Text = domain.Ptr(text)
	})
}

func (e *autoEnv) ownerChanges(id, kind string, text *string) {
	e.t.Helper()
	res, err := e.store.ApplyMessageChange(domain.MessageChange{
		Kind: kind, ChatJID: owner, TargetID: id, SenderJID: domain.Ptr(owner), At: nowMs(), Text: text,
	})
	if err != nil || res.Outcome != store.ChangeApplied {
		e.t.Fatalf("change %s of %s: %+v %v", kind, id, res, err)
	}
}

func (e *autoEnv) approvedReply(chat, approvalID string) (string, error) {
	sendID, _, err := e.auto.Reply(context.Background(), domain.AutoReplyInput{
		ChatJID: chat, Text: "Pronto, já ajustamos", OwnerApprovalMessageID: domain.Ptr(approvalID),
	})
	return sendID, err
}

func (e *autoEnv) approvalUsed(id string) bool {
	e.t.Helper()
	used, err := e.store.OwnerApprovalUsed(id)
	if err != nil {
		e.t.Fatal(err)
	}
	return used
}

func (e *autoEnv) wantReason(err error, code, reason string) {
	e.t.Helper()
	e.wantRefused(err, code)
	if got := wantCode(e.t, err, code).Detail.(map[string]any)["reason"]; got != reason {
		e.t.Fatalf("reason %v, want %s", got, reason)
	}
	for _, a := range e.audits(domain.AuditAutoReplyRefused) {
		if a.Detail["code"] == code && a.Detail["reason"] == reason {
			return
		}
	}
	e.t.Fatalf("no autoreply.refused with code %s and reason %s", code, reason)
}

func TestAutoReplyOwnerApprovalReleasesOneReply(t *testing.T) {
	e := newApprovalEnv(t, nil)
	_, err := e.reply(customer, "Pronto, já ajustamos")
	e.wantRefused(err, "AUTOREPLY_NOT_INBOUND")
	consults := e.audits(domain.AuditAutoReplySent)
	if consults[0].Detail["owner"] != true || consults[0].Detail["consultFor"] != customer {
		t.Fatalf("the consultation is not recorded: %+v", consults[0].Detail)
	}

	sendID, err := e.approvedReply(customer, "admin-1")
	if err != nil {
		t.Fatal(err)
	}
	if st := e.waitSend(sendID); st != "done" {
		t.Fatalf("stage %s", st)
	}
	sent := e.audits(domain.AuditAutoReplySent)
	if sent[0].Detail["ownerApproval"] != true || sent[0].Detail["ownerApprovalMessageId"] != "admin-1" || sent[0].Detail["owner"] != nil {
		t.Fatalf("autoreply.sent %+v", sent[0].Detail)
	}
	st, _, err := e.auto.Status(context.Background(), "")
	if err != nil || st.Counters.ApprovalsUsedLastHour != 1 || st.Limits.ApprovalWindowMs != 30*60_000 ||
		st.Limits.ApprovalConversationMs != 24*hourMs {
		t.Fatalf("counters %+v limits %+v %v", st.Counters, st.Limits, err)
	}

	_, err = e.approvedReply(customer, "admin-1")
	e.wantRefused(err, "AUTOREPLY_APPROVAL_USED")

	e.ownerSays("admin-2", "/admin e mais isso", 0)
	_, err = e.approvedReply(customer, "admin-2")
	e.wantRefused(err, "AUTOREPLY_APPROVAL_NO_CONSULT")
}

func TestAutoReplyOwnerApprovalRefusals(t *testing.T) {
	const group = "120363000000000001@g.us"
	cases := []struct {
		name, chat, approval string
		setup                func(e *autoEnv)
		code, reason         string
	}{
		{"unknown message", customer, "nope", nil, "AUTOREPLY_APPROVAL_INVALID", "not_found"},
		{"message of another chat", customer, "in-1", func(e *autoEnv) { e.inbound("in-1", customer, 0.2) },
			"AUTOREPLY_APPROVAL_INVALID", "not_owner_chat"},
		{"/admin posted in a group", customer, "in-group", func(e *autoEnv) {
			e.message("in-group", group, 0, func(m *domain.StoredMessage) {
				m.FromMe, m.SenderJID, m.Text = false, domain.Ptr(owner), domain.Ptr("/admin pode")
			})
		}, "AUTOREPLY_APPROVAL_INVALID", "not_owner_chat"},
		{"owner message without /admin", customer, "plain", func(e *autoEnv) {
			e.ownerSays("plain", "pode responder", 0)
		}, "AUTOREPLY_APPROVAL_INVALID", "not_admin"},
		{"a word that starts like /admin", customer, "lookalike", func(e *autoEnv) {
			e.ownerSays("lookalike", "/administrador pode", 0)
		}, "AUTOREPLY_APPROVAL_INVALID", "not_admin"},
		{"/admin followed by a comma", customer, "comma", func(e *autoEnv) {
			e.ownerSays("comma", "/admin, pode", 0)
		}, "AUTOREPLY_APPROVAL_INVALID", "not_admin"},
		{"/admin after a byte order mark", customer, "bom", func(e *autoEnv) {
			e.ownerSays("bom", "\uFEFF/admin pode", 0)
		}, "AUTOREPLY_APPROVAL_INVALID", "not_admin"},
		{"message from the account", customer, "mine", func(e *autoEnv) {
			e.message("mine", owner, 0, func(m *domain.StoredMessage) { m.Text = domain.Ptr("/admin pode") })
		}, "AUTOREPLY_APPROVAL_INVALID", "from_me"},
		{"deleted /admin", customer, "admin-1", func(e *autoEnv) { e.ownerChanges("admin-1", "revoke", nil) },
			"AUTOREPLY_APPROVAL_INVALID", "deleted"},
		{"edited /admin", customer, "admin-1", func(e *autoEnv) { e.ownerChanges("admin-1", "edit", domain.Ptr("/admin outra coisa")) },
			"AUTOREPLY_APPROVAL_INVALID", "edited"},
		{"dated in the future", customer, "future", func(e *autoEnv) {
			e.ownerSays("future", "/admin pode", -6)
		}, "AUTOREPLY_APPROVAL_INVALID", "future"},
		{"destination is the owner", owner, "admin-1", nil, "AUTOREPLY_APPROVAL_INVALID", "owner_chat"},
		{"destination is the owner's other address", ownerLID, "admin-1", func(e *autoEnv) {
			e.conn.set(func(f *fakeConn) { f.lids = map[string]string{owner: ownerLID} })
		}, "AUTOREPLY_APPROVAL_INVALID", "owner_chat"},
		{"expired", customer, "old", func(e *autoEnv) {
			e.ownerSays("old", "/admin pode", 31)
		}, "AUTOREPLY_APPROVAL_EXPIRED", ""},
		{"person the mode never answered", otherCustomer, "admin-1", func(e *autoEnv) {
			e.knownContact(otherCustomer, "Outro")
			e.inbound("in-other", otherCustomer, 5)
		}, "AUTOREPLY_APPROVAL_NO_CONVERSATION", ""},
		{"conversation too old", otherCustomer, "admin-1", func(e *autoEnv) {
			e.knownContact(otherCustomer, "Outro")
			e.inbound("in-other", otherCustomer, 25*60)
			if err := e.store.InsertAutoReplyMessage("old-auto", otherCustomer, "s", nowMs()-25*hourMs); err != nil {
				e.t.Fatal(err)
			}
		}, "AUTOREPLY_APPROVAL_NO_CONVERSATION", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newApprovalEnv(t, nil)
			if tc.setup != nil {
				tc.setup(e)
			}
			_, err := e.approvedReply(tc.chat, tc.approval)
			if tc.reason != "" {
				e.wantReason(err, tc.code, tc.reason)
			} else {
				e.wantRefused(err, tc.code)
			}
			if n, _ := e.store.CountOwnerApprovalsSince(0); n != 0 {
				t.Fatalf("a refused approval was spent: %d", n)
			}
		})
	}

	e := newAutoEnv(t, nil)
	e.ownerSays("admin-1", "/admin pode", 0)
	_, err := e.approvedReply(customer, "admin-1")
	e.wantReason(err, "AUTOREPLY_APPROVAL_INVALID", "no_owner")
}

func TestAutoReplyOwnerApprovalPrefixes(t *testing.T) {
	for _, text := range []string{"/admin", "  /admin pode", "/admin\npode", "/ADMIN pode"} {
		e := newConsultEnv(t, nil)
		e.ownerSays("adm", text, 0)
		sendID, err := e.approvedReply(customer, "adm")
		if err != nil {
			t.Fatalf("%q: %v", text, err)
		}
		e.waitSend(sendID)
	}
}

func TestAutoReplyOwnerApprovalNeedsAConsultation(t *testing.T) {
	answered := func(t *testing.T) *autoEnv {
		e := newOwnerEnv(t, nil)
		first, err := e.reply(customer, "Vou confirmar com o time")
		if err != nil {
			t.Fatal(err)
		}
		e.waitSend(first)
		return e
	}

	e := answered(t)
	e.ownerSays("adm", "/admin pode", 0)
	_, err := e.approvedReply(customer, "adm")
	e.wantRefused(err, "AUTOREPLY_APPROVAL_NO_CONSULT")

	e = answered(t)
	e.knownContact(otherCustomer, "Outro")
	e.consult(otherCustomer)
	e.ownerSays("adm", "/admin pode", 0)
	_, err = e.approvedReply(customer, "adm")
	e.wantRefused(err, "AUTOREPLY_APPROVAL_NO_CONSULT")

	e = newConsultEnv(t, nil)
	e.ownerSays("early", "/admin pode", 1)
	_, err = e.approvedReply(customer, "early")
	e.wantRefused(err, "AUTOREPLY_APPROVAL_NO_CONSULT")
	if e.approvalUsed("early") {
		t.Fatal("a refused approval was spent")
	}
}

func TestAutoReplyConsultForChatRules(t *testing.T) {
	e := newOwnerEnv(t, nil)
	for _, tc := range []struct{ chat, consultFor, reason string }{
		{customer, otherCustomer, "not_owner_chat"},
		{owner, owner, "owner"},
		{owner, "120363000000000001@g.us", "not_direct_chat"},
	} {
		_, _, err := e.auto.Reply(context.Background(), domain.AutoReplyInput{
			ChatJID: tc.chat, Text: "oi", ConsultForChat: domain.Ptr(tc.consultFor),
		})
		e.wantReason(err, "AUTOREPLY_CONSULT_INVALID", tc.reason)
	}
}

func TestAutoReplyOwnerApprovalKeepsEveryOtherRule(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name   string
		adjust func(c *config.AutoReply)
		setup  func(e *autoEnv)
		code   string
	}{
		{"paused mode", nil, func(e *autoEnv) {
			if err := e.auto.Pause(ctx, "cli"); err != nil {
				e.t.Fatal(err)
			}
		}, "AUTOREPLY_PAUSED"},
		{"blocked", nil, func(e *autoEnv) { e.block(`"` + customer + `"`) }, "AUTOREPLY_BLOCKED"},
		{"chat paused", nil, func(e *autoEnv) {
			if _, err := e.auto.PauseChat(ctx, customer, nil, "cli"); err != nil {
				e.t.Fatal(err)
			}
		}, "AUTOREPLY_CHAT_PAUSED"},
		{"a human answered the customer", nil, func(e *autoEnv) { e.message("phone-1", customer, 0.5, nil) }, "AUTOREPLY_TAKEOVER"},
		{"hourly limit", func(c *config.AutoReply) { c.PerHour = 2 }, nil, "RATE_LIMITED"},
		{"chat interval", func(c *config.AutoReply) { c.ChatMinInterval = autoConfig().ChatMinInterval }, nil, "RATE_LIMITED"},
		{"quiet hours", nil, func(e *autoEnv) {
			qh, err := config.ParseQuietHours("00:00-23:59")
			if err != nil {
				e.t.Fatal(err)
			}
			e.cfg.QuietHours = qh
		}, "AUTOREPLY_QUIET_HOURS"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newApprovalEnv(t, tc.adjust)
			if tc.setup != nil {
				tc.setup(e)
			}
			before := len(e.conn.sentTexts())
			_, err := e.approvedReply(customer, "admin-1")
			e.wantRefused(err, tc.code)
			if got := e.conn.sentTexts(); len(got) != before {
				t.Fatalf("sent %v", got)
			}
			if e.approvalUsed("admin-1") {
				t.Fatal("a refused reply spent the approval")
			}
		})
	}
}

func TestAutoReplyOwnerApprovalSurvivesARefusal(t *testing.T) {
	e := newApprovalEnv(t, nil)
	qh, err := config.ParseQuietHours("00:00-23:59")
	if err != nil {
		t.Fatal(err)
	}
	quiet := e.cfg.QuietHours
	e.cfg.QuietHours = qh
	_, err = e.approvedReply(customer, "admin-1")
	e.wantRefused(err, "AUTOREPLY_QUIET_HOURS")
	e.cfg.QuietHours = quiet

	_, _, err = e.auto.Reply(context.Background(), domain.AutoReplyInput{
		ChatJID: customer, Text: "Pronto", OwnerApprovalMessageID: domain.Ptr("admin-1"), ReplyToMessageID: domain.Ptr("nope"),
	})
	e.wantRefused(err, "AUTOREPLY_REPLY_NOT_FOUND")

	sendID, err := e.approvedReply(customer, "admin-1")
	if err != nil {
		t.Fatalf("a refused reply must leave the approval unspent: %v", err)
	}
	e.waitSend(sendID)
}

func TestAutoReplyOwnerApprovalUnspentOnNewContact(t *testing.T) {
	e := newOwnerEnv(t, nil)
	e.inbound("in-other", otherCustomer, 2)
	if err := e.store.InsertAutoReplyMessage("old-auto", otherCustomer, "s", nowMs()-60_000); err != nil {
		t.Fatal(err)
	}
	e.consult(otherCustomer)
	e.ownerSays("adm", "/admin pode", 0)
	_, err := e.approvedReply(otherCustomer, "adm")
	e.wantRefused(err, "AUTOREPLY_NEW_CONTACT")
	if e.approvalUsed("adm") {
		t.Fatal("NEW_CONTACT spent the approval")
	}
	e.knownContact(otherCustomer, "Outro")
	sendID, err := e.approvedReply(otherCustomer, "adm")
	if err != nil {
		t.Fatal(err)
	}
	e.waitSend(sendID)
}

func TestAutoReplyOwnerApprovalUnspentWhenShuttingDown(t *testing.T) {
	e := newApprovalEnv(t, nil)
	if err := e.gate.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, err := e.approvedReply(customer, "admin-1")
	e.wantRefused(err, "SHUTTING_DOWN")
	if e.approvalUsed("admin-1") {
		t.Fatal("SHUTTING_DOWN spent the approval")
	}
}

func TestAutoReplyOwnerApprovalOnceUnderConcurrency(t *testing.T) {
	e := newApprovalEnv(t, nil)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	ids := make([]string, 2)
	for i := range 2 {
		wg.Go(func() { ids[i], errs[i] = e.approvedReply(customer, "admin-1") })
	}
	wg.Wait()
	sent, used := 0, 0
	for i, err := range errs {
		if err == nil {
			sent++
			e.waitSend(ids[i])
			continue
		}
		wantCode(t, err, "AUTOREPLY_APPROVAL_USED")
		used++
	}
	if sent != 1 || used != 1 {
		t.Fatalf("%d sent and %d refused, want one of each", sent, used)
	}
}

func TestAutoReplyOwnerApprovalToTheCanonicalChat(t *testing.T) {
	e := newOwnerEnv(t, nil)
	e.conn.set(func(f *fakeConn) { f.lids = map[string]string{customer: customerLID} })
	e.knownContact(customerLID, "Cliente")
	e.inbound("in-lid", customerLID, 0.5)
	first, err := e.reply(customer, "Vou confirmar")
	if err != nil {
		t.Fatal(err)
	}
	e.waitSend(first)
	e.consult(customer)
	e.ownerSays("adm", "/admin pode", 0)
	sendID, err := e.approvedReply(customer, "adm")
	if err != nil {
		t.Fatalf("a client asked for by phone and stored under its LID: %v", err)
	}
	if got := e.send(sendID).ChatJID; got != customerLID {
		t.Fatalf("chat %s", got)
	}
	e.waitSend(sendID)
}

func TestAutoReplyOwnerApprovalFromTheOwnerLID(t *testing.T) {
	e := newConsultEnv(t, nil)
	e.conn.set(func(f *fakeConn) { f.lids = map[string]string{owner: ownerLID} })
	e.message("admin-lid", ownerLID, 0, func(m *domain.StoredMessage) {
		m.FromMe = false
		m.Text = domain.Ptr("/ADMIN pode")
	})
	sendID, err := e.approvedReply(customer, "admin-lid")
	if err != nil {
		t.Fatalf("an approval from the owner's LID counts: %v", err)
	}
	e.waitSend(sendID)
}
