package send

import (
	"bytes"
	"context"
	"fmt"
	"image/jpeg"
	"net/http"
	"os"
	"strings"

	"github.com/kelvynkrug/whats-bridge/internal/apperr"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

// Profile limits of the WhatsApp apps.
const (
	profileNameMax  = 25
	profileAboutMax = 139
	// profilePhotoMaxBytes keeps the photo well below what WhatsApp takes for a profile
	// picture; the apps send it around 640x640.
	profilePhotoMaxBytes = 5 << 20
)

// Profile draft warnings.
const (
	WarnPhotoNotSquare = "PHOTO_NOT_SQUARE"
	WarnCurrentUnknown = "CURRENT_PROFILE_UNKNOWN"
)

// profileDraft is a pending profile change. It lives only in memory: a restart drops it,
// and the agent asks for a new draft. The photo is read at draft time, so the confirm
// applies exactly the picture the human saw named in the preview.
type profileDraft struct {
	change    domain.ProfileChangeInput
	photo     []byte
	expiresAt int64
	agent     string
}

// DraftProfile previews a change of the account's own name, about text or photo. Like a
// send it returns a single use token and changes nothing; contacts see the result, so the
// human must approve the preview first.
func (g *Gate) DraftProfile(ctx context.Context, in domain.ProfileChangeInput, agent string) (domain.ProfileDraft, error) {
	change, photo, warnings, err := g.validateProfile(in)
	if err != nil {
		return domain.ProfileDraft{}, err
	}

	pctx, cancel := context.WithTimeout(ctx, quotaTimeout)
	current, err := g.conn.Profile(pctx)
	cancel()
	var currentPtr *domain.ProfileSnapshot
	if err != nil {
		g.log.WarnContext(ctx, "could not read the current profile for the preview", "error", err)
		warnings = append(warnings, WarnCurrentUnknown)
	} else {
		currentPtr = &current
	}

	token, err := randomToken(tokenBytes)
	if err != nil {
		return domain.ProfileDraft{}, err
	}
	now := g.nowMs()
	expiresAt := now + g.cfg.DraftTTL.Milliseconds()

	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return domain.ProfileDraft{}, apperr.Unavailable("SHUTTING_DOWN", "the daemon is shutting down; try again after it restarts")
	}
	if g.profileDrafts == nil {
		g.profileDrafts = map[string]*profileDraft{}
	}
	for t, d := range g.profileDrafts {
		if d.expiresAt <= now {
			delete(g.profileDrafts, t)
		}
	}
	g.profileDrafts[token] = &profileDraft{change: change, photo: photo, expiresAt: expiresAt, agent: agent}
	g.mu.Unlock()

	g.record(domain.AuditEvent{
		TS: now, TraceID: traceOf(ctx), Agent: agent, Action: domain.AuditDraftCreated, Outcome: domain.CallOK,
		Detail: map[string]any{"action": "profile", "fields": profileFields(change)},
	})
	return domain.ProfileDraft{
		ConfirmToken: token,
		ExpiresAt:    expiresAt,
		Current:      currentPtr,
		Change:       change,
		Warnings:     warnings,
	}, nil
}

// ConfirmProfile applies a profile draft once. The fields go out one by one (name, about,
// photo); when one fails, the error says which ones were already applied.
func (g *Gate) ConfirmProfile(ctx context.Context, token, agent string) (domain.ProfileChangeDone, error) {
	now := g.nowMs()
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return domain.ProfileChangeDone{}, apperr.Unavailable("SHUTTING_DOWN", "the daemon is shutting down; try again after it restarts")
	}
	d := g.profileDrafts[token]
	delete(g.profileDrafts, token)
	g.mu.Unlock()
	if d == nil || d.expiresAt <= now {
		return domain.ProfileChangeDone{}, apperr.NotFound("DRAFT_NOT_FOUND", "confirmation token not found, already used or expired")
	}

	opCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), opTimeout)
	defer cancel()
	changed := []string{}
	steps := []struct {
		field string
		skip  bool
		run   func() error
	}{
		{"name", d.change.Name == nil, func() error { return g.conn.SetProfileName(opCtx, *d.change.Name) }},
		{"about", d.change.About == nil, func() error { return g.conn.SetProfileAbout(opCtx, *d.change.About) }},
		{"photo", d.photo == nil, func() error { return g.conn.SetProfilePhoto(opCtx, d.photo) }},
	}
	for _, step := range steps {
		if step.skip {
			continue
		}
		if err := step.run(); err != nil {
			g.record(domain.AuditEvent{
				TS: g.nowMs(), TraceID: traceOf(ctx), Agent: agent, Action: domain.AuditProfileChanged, Outcome: domain.CallError,
				Detail: map[string]any{"changed": changed, "failed": step.field, "error": err.Error()},
			})
			g.log.ErrorContext(ctx, "profile change failed", "field", step.field, "changed", changed, "error", err)
			return domain.ProfileChangeDone{}, apperr.New("PROFILE_CHANGE_FAILED", http.StatusBadGateway,
				fmt.Sprintf("WhatsApp did not accept the new %s", step.field)).
				WithDetail(map[string]any{"changed": changed, "failed": step.field})
		}
		changed = append(changed, step.field)
	}
	g.record(domain.AuditEvent{
		TS: g.nowMs(), TraceID: traceOf(ctx), Agent: agent, Action: domain.AuditProfileChanged, Outcome: domain.CallOK,
		Detail: map[string]any{"changed": changed},
	})
	return domain.ProfileChangeDone{Changed: changed}, nil
}

// discardProfile drops a pending profile draft; false when the token is not one.
func (g *Gate) discardProfile(token string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, ok := g.profileDrafts[token]; !ok {
		return false
	}
	delete(g.profileDrafts, token)
	return true
}

// validateProfile checks the fields and reads the photo. The photo path goes through the
// same checks as a media send, so the state folder stays out of reach.
func (g *Gate) validateProfile(in domain.ProfileChangeInput) (domain.ProfileChangeInput, []byte, []string, error) {
	var out domain.ProfileChangeInput
	warnings := []string{}
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if name == "" || jsLen(name) > profileNameMax {
			return out, nil, nil, apperr.BadRequest("VALIDATION", fmt.Sprintf(`"name" must have 1 to %d characters`, profileNameMax))
		}
		out.Name = &name
	}
	if in.About != nil {
		about := strings.TrimSpace(*in.About)
		if about == "" || jsLen(about) > profileAboutMax {
			return out, nil, nil, apperr.BadRequest("VALIDATION", fmt.Sprintf(`"about" must have 1 to %d characters`, profileAboutMax))
		}
		out.About = &about
	}
	var photo []byte
	if in.PhotoPath != nil {
		resolved, err := g.resolveMediaPath(*in.PhotoPath)
		if err != nil {
			return out, nil, nil, err
		}
		photo, err = os.ReadFile(resolved)
		if err != nil {
			return out, nil, nil, apperr.NotFound("MEDIA_NOT_FOUND", fmt.Sprintf("photo not readable: %s", resolved))
		}
		if len(photo) > profilePhotoMaxBytes {
			return out, nil, nil, apperr.BadRequest("VALIDATION", fmt.Sprintf("the photo has %d KB; the limit is %d KB", len(photo)>>10, profilePhotoMaxBytes>>10))
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(photo))
		if err != nil {
			return out, nil, nil, apperr.BadRequest("VALIDATION", "the photo must be a JPEG image")
		}
		if cfg.Width != cfg.Height {
			warnings = append(warnings, WarnPhotoNotSquare)
		}
		out.PhotoPath = &resolved
	}
	if out.Name == nil && out.About == nil && out.PhotoPath == nil {
		return out, nil, nil, apperr.BadRequest("VALIDATION", `give at least one of "name", "about" or "photoPath"`)
	}
	return out, photo, warnings, nil
}

func profileFields(c domain.ProfileChangeInput) []string {
	fields := []string{}
	if c.Name != nil {
		fields = append(fields, "name")
	}
	if c.About != nil {
		fields = append(fields, "about")
	}
	if c.PhotoPath != nil {
		fields = append(fields, "photo")
	}
	return fields
}
