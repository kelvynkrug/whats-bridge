package send

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/config"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/store"
)

// newStageEnv is an autoreply env with three stages, whose labels exist on the account next
// to one that is not a stage.
func newStageEnv(t *testing.T, adjust func(c *config.AutoReply)) *autoEnv {
	t.Helper()
	e := newAutoEnv(t, func(c *config.AutoReply) {
		c.Stages = []string{"Novo", "Proposta", "Fechado"}
		if adjust != nil {
			adjust(c)
		}
	})
	e.syncLabels(domain.Label{ID: "1", Name: "novo"}, domain.Label{ID: "2", Name: "Proposta"},
		domain.Label{ID: "3", Name: "Fechado"}, domain.Label{ID: "9", Name: "VIP"})
	return e
}

func (e *autoEnv) syncLabels(labels ...domain.Label) {
	e.t.Helper()
	if err := e.store.ReplaceAppState(store.AppStateSnapshot{Name: store.LabelsCollection, Kinds: []domain.MarkKind{domain.MarkLabel},
		Labels: labels, StartedAt: time.Now().UnixMilli() + 1000}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *autoEnv) stage(chat, stage string) (domain.StageChange, error) {
	return e.auto.SetStage(context.Background(), domain.StageInput{ChatJID: chat, Stage: stage})
}

func TestStageMovesTheLabel(t *testing.T) {
	e := newStageEnv(t, nil)
	got, err := e.stage(customer, " NOVO ")
	if err != nil || got.Stage != "Novo" || got.ChatJID != customer || len(got.Removed) != 0 || got.Removed == nil || !got.Changed {
		t.Fatalf("%+v %v", got, err)
	}
	got, err = e.stage(customer, "Proposta")
	if err != nil || strings.Join(got.Removed, ",") != "Novo" {
		t.Fatalf("%+v %v", got, err)
	}
	e.conn.set(func(f *fakeConn) {
		if want := customer + " +1 -2,3|" + customer + " +2 -1,3"; strings.Join(f.labelled, "|") != want {
			t.Errorf("labels changed %q, want %q: a label that is not a stage stays", f.labelled, want)
		}
	})
	if got, err = e.stage(customer, "Proposta"); err != nil || got.Changed || len(got.Removed) != 0 {
		t.Fatalf("same stage again: %+v %v", got, err)
	}
	events := e.audits(domain.AuditAutoReplyStage)
	if len(events) != 2 || events[0].Detail["stage"] != "Proposta" || events[0].Agent != AutoReplyAgent {
		t.Fatalf("audit %+v", events)
	}
	if n, _ := e.store.CountAutoReplySendsSince(0); n != 0 || len(e.conn.sentTexts()) != 0 {
		t.Fatal("a stage sent something")
	}
	st, _, err := e.auto.Status(context.Background(), "")
	if err != nil || len(st.Stages) != 3 || !st.Stages[0].HasLabel || !st.StagesSynced {
		t.Fatalf("status %+v %v", st.Stages, err)
	}
	if err := e.store.ForgetAppState(store.LabelsCollection); err != nil {
		t.Fatal(err)
	}
	if st, _, err = e.auto.Status(context.Background(), ""); err != nil || st.StagesSynced || st.Stages[0].HasLabel {
		t.Fatalf("status before the labels are read %+v %v", st.Stages, err)
	}
}

func TestStageUsesTheCanonicalChat(t *testing.T) {
	e := newStageEnv(t, nil)
	e.conn.set(func(f *fakeConn) { f.lids = map[string]string{customer: customerLID} })
	e.inbound("in-lid", customerLID, 1)
	got, err := e.stage(customer, "Fechado")
	if err != nil || got.ChatJID != customerLID || !got.Changed {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestStageRefusals(t *testing.T) {
	cases := []struct {
		name   string
		adjust func(c *config.AutoReply)
		setup  func(e *autoEnv)
		chat   string
		stage  string
		code   string
	}{
		{name: "mode off", adjust: func(c *config.AutoReply) { c.Enabled = false }, code: "AUTOREPLY_DISABLED"},
		{name: "no stages", adjust: func(c *config.AutoReply) { c.Stages = nil }, code: "AUTOREPLY_STAGES_NOT_SET"},
		{name: "label that is not a stage", stage: "VIP", code: "AUTOREPLY_STAGE_UNKNOWN"},
		{name: "group", chat: "1203@g.us", code: "AUTOREPLY_NOT_DIRECT_CHAT"},
		{name: "paused", setup: func(e *autoEnv) { _ = e.auto.Pause(context.Background(), "t") }, code: "AUTOREPLY_PAUSED"},
		{name: "blocked", setup: func(e *autoEnv) { e.block(`"` + customer + `"`) }, code: "AUTOREPLY_BLOCKED"},
		{name: "human answered", setup: func(e *autoEnv) { e.message("human", customer, 0.5, nil) }, code: "AUTOREPLY_TAKEOVER"},
		{name: "never wrote", chat: "5551955556666@s.whatsapp.net", code: "AUTOREPLY_NEW_CONTACT"},
		{name: "label deleted", setup: func(e *autoEnv) {
			_ = e.store.SaveLabel(domain.Label{ID: "2", Name: "Proposta"}, true)
		}, code: "AUTOREPLY_STAGE_LABEL_MISSING"},
		{name: "labels never read", setup: func(e *autoEnv) { _ = e.store.ForgetAppState(store.LabelsCollection) }, code: "AUTOREPLY_STAGE_LABEL_MISSING"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newStageEnv(t, c.adjust)
			if c.setup != nil {
				c.setup(e)
			}
			chat, stage := c.chat, c.stage
			if chat == "" {
				chat = customer
			}
			if stage == "" {
				stage = "Proposta"
			}
			_, err := e.stage(chat, stage)
			wantCode(t, err, c.code)
			if refused := e.audits(domain.AuditAutoReplyRefused); len(refused) != 1 || refused[0].Detail["kind"] != kindStage || refused[0].Detail["code"] != c.code {
				t.Errorf("audit %+v", refused)
			}
			if len(e.conn.labelled) != 0 {
				t.Errorf("a refused stage reached WhatsApp: %v", e.conn.labelled)
			}
			if st, _, err := e.auto.Status(context.Background(), ""); err != nil || st.Counters.RefusedLastHour != 0 || st.Stages == nil {
				t.Errorf("status %+v %v", st, err)
			}
		})
	}
}

func TestStageThatWhatsAppRefuses(t *testing.T) {
	e := newStageEnv(t, nil)
	e.conn.set(func(f *fakeConn) { f.labelErr = errors.New("no") })
	if _, err := e.stage(customer, "Novo"); err == nil {
		t.Fatal("no error")
	}
	if n := len(e.audits(domain.AuditAutoReplyStage)); n != 0 {
		t.Fatalf("%d stage events", n)
	}
}

func TestCheckStages(t *testing.T) {
	e := newAutoEnv(t, func(c *config.AutoReply) { c.Stages = []string{"Novo", "Proposta"} })
	var out bytes.Buffer
	e.gate.log = slog.New(slog.NewTextHandler(&out, nil))
	step := func(want string) {
		t.Helper()
		out.Reset()
		e.auto.CheckStages()
		if got := out.String(); (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Fatalf("logged %q, want %q", got, want)
		}
	}
	step("")
	e.syncLabels(domain.Label{ID: "1", Name: "Novo"})
	step("stages=Proposta")
	step("")
	if err := e.store.SaveLabel(domain.Label{ID: "2", Name: "proposta"}, false); err != nil {
		t.Fatal(err)
	}
	step("every stage has its label")
	step("")
}

func TestCreateStageLabels(t *testing.T) {
	ctx := context.Background()
	e := newStageEnv(t, nil)
	asked := func() (names string) {
		e.conn.set(func(f *fakeConn) { names = strings.Join(f.createdLabels, ",") })
		return names
	}
	if got, err := e.auto.CreateStageLabels(ctx, "cli"); err != nil || got == nil || len(got) != 0 || asked() != "" {
		t.Fatalf("nothing is missing: %v %v, asked %q", got, err, asked())
	}
	if len(e.audits(domain.AuditAutoReplyLabels)) != 0 {
		t.Fatal("audited without creating anything")
	}

	e.syncLabels(domain.Label{ID: "1", Name: "NOVO"}, domain.Label{ID: "9", Name: "VIP"})
	e.conn.set(func(f *fakeConn) { f.labelErr = errors.New("refused") })
	if got, err := e.auto.CreateStageLabels(ctx, "cli"); err == nil || len(got) != 0 {
		t.Fatalf("a refusal of WhatsApp was hidden: %v", got)
	}
	e.conn.set(func(f *fakeConn) { f.labelErr = nil })
	got, err := e.auto.CreateStageLabels(ctx, "cli")
	if err != nil || strings.Join(got, ",") != "Proposta,Fechado" || asked() != "Proposta,Fechado" {
		t.Fatalf("%v %v, asked %q", got, err, asked())
	}
	if events := e.audits(domain.AuditAutoReplyLabels); len(events) != 1 || events[0].Agent != "cli" {
		t.Fatalf("audit %+v", events)
	}

	if err := e.store.ForgetAppState(store.LabelsCollection); err != nil {
		t.Fatal(err)
	}
	_, err = e.auto.CreateStageLabels(ctx, "cli")
	wantCode(t, err, "LABELS_NOT_SYNCED")
	none := newStageEnv(t, func(c *config.AutoReply) { c.Stages = nil })
	_, err = none.auto.CreateStageLabels(ctx, "cli")
	wantCode(t, err, "AUTOREPLY_STAGES_NOT_SET")
	off := newStageEnv(t, func(c *config.AutoReply) { c.Enabled = false })
	_, err = off.auto.CreateStageLabels(ctx, "cli")
	wantCode(t, err, "AUTOREPLY_DISABLED")
}
