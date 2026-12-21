package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/phone"
)

const autoSynopsis = "auto on|off|status [-chat <jid>] | auto pause -chat <jid> [-minutes N] | auto resume -chat <jid> | auto create-labels"

// createLabelsTimeout is longer than the daemon waits for WhatsApp.
const createLabelsTimeout = 30 * time.Second

// autoStatusResponse is GET /auto.
type autoStatusResponse struct {
	domain.AutoReplyStatus
	Chat *domain.AutoReplyChatView `json:"chat"`
}

// cmdAuto is the switch of the autoreply mode (ADR 0013). It talks to the daemon with the
// API token, never with the autoreply token.
func (a *app) cmdAuto(args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") { //nolint:gosec // G602: len checked first
		fs := a.newFlagSet("auto", autoSynopsis)
		if err := fs.parse(args, false); err != nil {
			return err
		}
		fs.Usage()
		return usageError{}
	}
	sub, rest := args[0], args[1:] //nolint:gosec // G602: args is not empty here
	fs := a.newFlagSet("auto "+sub, autoSynopsis)
	var chat *string
	var minutes *int
	switch sub {
	case "status":
		chat = fs.String("chat", "", "also show the state of this chat (a JID)")
	case "pause":
		chat = fs.String("chat", "", "the chat to pause (a JID)")
		minutes = fs.Int("minutes", 0, "how long to pause it; 0 pauses until 'auto resume'")
	case "resume":
		chat = fs.String("chat", "", "the chat to resume (a JID)")
	case "on", "off", "create-labels":
	default:
		fs.Usage()
		return usageError{msg: "unknown subcommand: auto " + sub}
	}
	if err := fs.parse(rest, false); err != nil {
		return err
	}
	if (sub == "pause" || sub == "resume") && strings.TrimSpace(*chat) == "" {
		fs.Usage()
		return usageError{msg: "auto " + sub + " needs -chat <jid>; to switch the whole mode use 'auto on' or 'auto off'"}
	}
	if minutes != nil && *minutes < 0 {
		return usageError{msg: "-minutes must be 0 or more"}
	}

	inst, err := resolveInstance()
	if err != nil {
		return err
	}
	token, err := inst.token()
	if err != nil {
		return err
	}
	c := a.client(inst, token)
	ctx := context.Background()
	if _, err := c.health(ctx); err != nil {
		return errors.New("the daemon is not running, run: whats-bridge start")
	}

	const timeout = 10 * time.Second
	switch sub {
	case "create-labels":
		var out struct {
			Created []string `json:"created"`
		}
		if err := c.doJSON(ctx, http.MethodPost, "/auto/stages/labels", createLabelsTimeout, nil, &out); err != nil {
			return autoError(err)
		}
		if len(out.Created) == 0 {
			a.ok("every stage already has its label on the account")
			return nil
		}
		a.ok("labels created: %s", strings.Join(out.Created, ", "))
		return nil
	case "on", "off":
		path := "/auto/resume"
		if sub == "off" {
			path = "/auto/pause"
		}
		var st autoStatusResponse
		if err := c.doJSON(ctx, http.MethodPost, path, timeout, nil, &st); err != nil {
			return autoError(err)
		}
		a.printAuto(st)
		return nil
	case "pause", "resume":
		var body any
		if minutes != nil && *minutes > 0 {
			body = map[string]int{"minutes": *minutes}
		}
		var out struct {
			Chat domain.AutoReplyChatView `json:"chat"`
		}
		path := "/auto/chats/" + url.PathEscape(strings.TrimSpace(*chat)) + "/" + sub
		if err := c.doJSON(ctx, http.MethodPost, path, timeout, body, &out); err != nil {
			return autoError(err)
		}
		a.printAutoChat(out.Chat)
		return nil
	}
	path := "/auto"
	if *chat != "" {
		path += "?chat=" + url.QueryEscape(strings.TrimSpace(*chat))
	}
	var st autoStatusResponse
	if err := c.do(ctx, http.MethodGet, path, timeout, &st); err != nil {
		return autoError(err)
	}
	a.printAuto(st)
	return nil
}

// autoError explains the answers a human can act on.
func autoError(err error) error {
	var ae *apiError
	if errors.As(err, &ae) && ae.Code == "AUTOREPLY_DISABLED" {
		return errors.New("the autoreply mode is disabled on this daemon: set WA_AUTOREPLY_ENABLED=true in its .env and run 'whats-bridge restart'")
	}
	return err
}

func (a *app) printAuto(st autoStatusResponse) {
	switch {
	case !st.Enabled:
		a.warn("autoreply: disabled (WA_AUTOREPLY_ENABLED is off)")
	case st.Paused:
		reason := "manual"
		if st.PausedReason != nil {
			reason = *st.PausedReason
		}
		a.warn("autoreply: paused (%s)%s; resume with 'whats-bridge auto on'", reason, since(st.ChangedAt))
	default:
		a.ok("autoreply: active")
	}
	l, n := st.Limits, st.Counters
	a.say("   replies: %d in the last hour (limit %d), %d in the last day (limit %d)", n.SentLastHour, l.PerHour, n.SentLastDay, l.PerDay)
	a.say("   refused in the last hour: %d", n.RefusedLastHour)
	a.say("   failed to send in the last 10 min: %d of %d", n.FailedInWindow, n.AttemptsInWindow)
	a.say("   chats paused by hand: %d", len(st.PausedChats))
	if st.Owner != nil {
		a.say("   owner: %s, %d messages in the last hour (limit %d), %d replies released by /admin in the last hour",
			*st.Owner, n.OwnerSentLastHour, l.OwnerPerHour, n.ApprovalsUsedLastHour)
	} else {
		a.say("   owner: none (WA_AUTOREPLY_OWNER_JID)")
	}
	a.printFollowUp(st.FollowUp)
	a.printStages(st.Stages, st.StagesSynced)
	if st.Chat != nil {
		a.printAutoChat(*st.Chat)
	}
}

func (a *app) printFollowUp(f domain.FollowUpStatus) {
	if !f.Enabled {
		a.say("   follow-ups: disabled (WA_AUTOREPLY_FOLLOWUP_ENABLED)")
		return
	}
	a.say("   follow-ups: %d in the last hour, %d in the last day (limit %d), refused in the last hour: %d",
		f.SentLastHour, f.SentLastDay, f.PerDay, f.RefusedLastHour)
	a.say("   follow-up rules: one per chat every %s, to people who wrote in the last %s, at most %d in a row without an answer",
		humanSpan(f.ChatIntervalMs), humanSpan(f.InboundWindowMs), f.MaxUnanswered)
}

func (a *app) printStages(stages []domain.AutoReplyStage, synced bool) {
	if len(stages) == 0 {
		a.say("   stages: none (WA_AUTOREPLY_STAGES)")
		return
	}
	var names, missing []string
	for _, s := range stages {
		names = append(names, s.Name)
		if !s.HasLabel {
			missing = append(missing, s.Name)
		}
	}
	a.say("   stages: %s", strings.Join(names, ", "))
	if !synced {
		a.warn("the labels of the account were not read from WhatsApp yet")
	} else if len(missing) > 0 {
		a.warn("no label on the account for: %s; create them on the phone or with 'whats-bridge auto create-labels'", strings.Join(missing, ", "))
	}
}

// humanSpan writes a span of whole hours as hours, or as days when it is whole days.
func humanSpan(ms int64) string {
	h := ms / 3_600_000
	if h >= 24 && h%24 == 0 {
		return fmt.Sprintf("%dd", h/24)
	}
	return fmt.Sprintf("%dh", h)
}

func (a *app) printAutoChat(v domain.AutoReplyChatView) {
	who := phone.Mask(v.ChatJID)
	if !v.Paused {
		a.ok("chat %s: the autoreply mode may answer it", who)
		return
	}
	reason := "manual"
	if v.Reason != nil {
		reason = *v.Reason
	}
	until := "until resumed"
	if v.PausedUntil != nil {
		until = "until " + time.UnixMilli(*v.PausedUntil).Format("2006-01-02 15:04")
	}
	a.warn("chat %s: paused (%s) %s", who, reason, until)
}

func since(ms *int64) string {
	if ms == nil {
		return ""
	}
	return fmt.Sprintf(" since %s", time.UnixMilli(*ms).Format("2006-01-02 15:04"))
}
