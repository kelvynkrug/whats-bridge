package send

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/kelvynkrug/whats-bridge/internal/apperr"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

// The stages of the autoreply mode (ADR 0016): the bot marks where each conversation is with
// one of the labels listed in WA_AUTOREPLY_STAGES. The labels are the owner's, and the bot
// neither creates them nor reaches any other.

// SetStage puts a person's chat in a stage: the label of the stage goes on, and the labels
// of the other stages come off. Labels that are not stages stay as they are.
func (a *AutoReply) SetStage(ctx context.Context, in domain.StageInput) (domain.StageChange, error) {
	traceID := traceOf(ctx)
	now := a.g.nowMs()
	out := domain.StageChange{Removed: []string{}}

	asked, err := a.admitMode(traceID, kindStage, in.ChatJID, now)
	if err != nil {
		return out, err
	}
	if len(a.cfg.Stages) == 0 {
		return out, a.refuseKind(traceID, kindStage, asked, now, autoRefusal(http.StatusConflict, "AUTOREPLY_STAGES_NOT_SET",
			"no stage is configured on this daemon (WA_AUTOREPLY_STAGES)"))
	}
	wanted := slices.IndexFunc(a.cfg.Stages, func(s string) bool { return domain.LabelKey(s) == domain.LabelKey(in.Stage) })
	if wanted < 0 {
		return out, a.refuseKind(traceID, kindStage, asked, now, autoRefusal(http.StatusBadRequest, "AUTOREPLY_STAGE_UNKNOWN",
			"the stage is not in WA_AUTOREPLY_STAGES").WithDetail(map[string]any{"stages": a.cfg.Stages}))
	}
	jid, err := a.admitChat(ctx, traceID, kindStage, asked, now)
	if err != nil {
		return out, err
	}
	out.ChatJID, out.Stage = jid, a.cfg.Stages[wanted]
	inbound, err := a.g.store.LastInboundMessageAt(jid)
	if err != nil {
		return out, err
	}
	if inbound == nil {
		return out, a.refuseKind(traceID, kindStage, jid, now, autoRefusal(http.StatusConflict, "AUTOREPLY_NEW_CONTACT",
			"the person never wrote in this chat"))
	}

	labels, err := a.g.store.Labels()
	if err != nil {
		return out, err
	}
	label := labels.Find(out.Stage)
	if label == nil || !labels.Synced {
		return out, a.refuseKind(traceID, kindStage, jid, now, missingStageLabel(out.Stage, labels.Synced))
	}
	var remove []string
	stageOf := map[string]string{}
	for i, stage := range a.cfg.Stages {
		for _, l := range labels.Labels {
			if i != wanted && domain.LabelKey(l.Name) == domain.LabelKey(stage) {
				remove = append(remove, l.ID)
				stageOf[l.ID] = stage
			}
		}
	}
	change, err := a.g.conn.LabelChat(ctx, jid, []string{label.ID}, remove)
	if err != nil || !change.Changed() {
		return out, err
	}
	out.Changed = true
	for _, id := range change.Removed {
		if !slices.Contains(out.Removed, stageOf[id]) {
			out.Removed = append(out.Removed, stageOf[id])
		}
	}
	a.g.record(domain.AuditEvent{
		TS: now, TraceID: traceID, Agent: AutoReplyAgent, Action: domain.AuditAutoReplyStage,
		ChatJID: domain.Ptr(jid), Outcome: domain.CallOK, Detail: map[string]any{"stage": out.Stage, "removed": out.Removed},
	})
	return out, nil
}

// CreateStageLabels creates on the account the labels of the stages that do not have one, and
// returns their names. It is for the owner: the autoreply token does not reach it.
func (a *AutoReply) CreateStageLabels(ctx context.Context, agent string) ([]string, error) {
	created := []string{}
	if !a.cfg.Enabled {
		return created, autoRefusal(http.StatusConflict, "AUTOREPLY_DISABLED",
			"the autoreply mode is disabled on this daemon: set WA_AUTOREPLY_ENABLED=true and restart it")
	}
	if len(a.cfg.Stages) == 0 {
		return created, autoRefusal(http.StatusConflict, "AUTOREPLY_STAGES_NOT_SET",
			"no stage is configured on this daemon (WA_AUTOREPLY_STAGES)")
	}
	stages, synced, err := a.stages()
	if err != nil {
		return created, err
	}
	if !synced {
		return created, apperr.Conflict("LABELS_NOT_SYNCED", "the labels of the account were not read from WhatsApp yet; try again later")
	}
	var missing []string
	for _, s := range stages {
		if !s.HasLabel {
			missing = append(missing, s.Name)
		}
	}
	if len(missing) == 0 {
		return created, nil
	}
	labels, err := a.g.conn.CreateLabels(ctx, missing)
	for _, l := range labels {
		created = append(created, l.Name)
	}
	if len(created) > 0 {
		a.g.record(domain.AuditEvent{
			TS: a.g.nowMs(), TraceID: traceOf(ctx), Agent: agent, Action: domain.AuditAutoReplyLabels,
			Outcome: domain.CallOK, Detail: map[string]any{"labels": created},
		})
	}
	return created, err
}

func missingStageLabel(stage string, synced bool) *apperr.Error {
	msg := fmt.Sprintf("the account has no label called %q: create it on the phone or with 'whats-bridge auto create-labels'", stage)
	if !synced {
		msg = "the labels of the account were not read from WhatsApp yet; try again later"
	}
	return autoRefusal(http.StatusConflict, "AUTOREPLY_STAGE_LABEL_MISSING", msg).WithDetail(map[string]any{"synced": synced})
}

// stages is the list of GET /auto, and whether the labels were read from WhatsApp: until
// then the ones in the database may be of another account, or none.
func (a *AutoReply) stages() (list []domain.AutoReplyStage, synced bool, err error) {
	list = make([]domain.AutoReplyStage, 0, len(a.cfg.Stages))
	labels, err := a.g.store.Labels()
	if err != nil {
		return list, false, err
	}
	for _, s := range a.cfg.Stages {
		list = append(list, domain.AutoReplyStage{Name: s, HasLabel: labels.Synced && labels.Find(s) != nil})
	}
	return list, labels.Synced, nil
}

// CheckStages warns when a configured stage has no label on the account. The daemon calls it
// at boot and whenever the labels change; the same warning is not repeated.
func (a *AutoReply) CheckStages() {
	if !a.cfg.Enabled || len(a.cfg.Stages) == 0 {
		return
	}
	labels, err := a.g.store.Labels()
	if err != nil {
		a.g.log.Error("autoreply: failed to check the labels of the stages", "error", err)
		return
	}
	if !labels.Synced {
		return
	}
	var missing []string
	for _, s := range a.cfg.Stages {
		if labels.Find(s) == nil {
			missing = append(missing, s)
		}
	}
	a.warnMu.Lock()
	defer a.warnMu.Unlock()
	list := strings.Join(missing, ", ")
	if list == a.warned {
		return
	}
	a.warned = list
	if list == "" {
		a.g.log.Info("autoreply: every stage has its label on the account")
		return
	}
	a.g.log.Warn("autoreply: stages without a label on the account; create them on the phone or with 'whats-bridge auto create-labels'", "stages", list)
}
