package whatsapp

import (
	"context"
	"strings"
	"time"

	"go.mau.fi/whatsmeow/types"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

// groupParticipantsTTL is how long the local member list is trusted: GetGroupInfo is a
// per-group query with a rate limit.
const groupParticipantsTTL = time.Hour

// toParticipant converts a whatsmeow participant into the stored record. JID is the
// group's addressing id (phone in old groups, LID in new ones) and is what goes in
// mentionedJID; PhoneJID is the real phone, only used to show a true number.
func toParticipant(groupJID string, p types.GroupParticipant, now int64) domain.GroupParticipant {
	jid := p.JID.ToNonAD()
	out := domain.GroupParticipant{
		GroupJID:  groupJID,
		JID:       jid.String(),
		IsAdmin:   p.IsAdmin || p.IsSuperAdmin,
		UpdatedAt: now,
	}
	switch {
	case !p.PhoneNumber.IsEmpty():
		out.PhoneJID = domain.Ptr(p.PhoneNumber.ToNonAD().String())
	case jid.Server == types.DefaultUserServer:
		out.PhoneJID = domain.Ptr(jid.String())
	}
	if p.DisplayName != "" {
		out.Name = domain.Ptr(p.DisplayName)
	}
	return out
}

// storeGroup saves the name and members of a group.
func (c *Conn) storeGroup(info *types.GroupInfo, now int64) (named, withMembers bool) {
	jid := info.JID.ToNonAD().String()
	if len(info.Participants) > 0 {
		list := make([]domain.GroupParticipant, 0, len(info.Participants))
		for _, p := range info.Participants {
			list = append(list, toParticipant(jid, p, now))
		}
		if err := c.store.ReplaceGroupParticipants(jid, list, now); err != nil {
			c.log.Warn("failed to store group members", "jid", jid, "error", err)
		} else {
			withMembers = true
		}
	}
	named = c.nameGroup(jid, info.Name)
	c.setTimer(jid, info.DisappearingTimer, time.UnixMilli(now))
	return named, withMembers
}

// nameGroup sets a group's chat name without touching its counters.
func (c *Conn) nameGroup(jid, name string) bool {
	name = strings.TrimSpace(name)
	if jid == "" || name == "" {
		return false
	}
	if err := c.store.UpsertChat(domain.ChatSummary{JID: jid, Name: &name, IsGroup: true}); err != nil {
		c.log.Warn("failed to name group", "jid", jid, "error", err)
		return false
	}
	return true
}

// syncGroups fills the group names and stores their members. Neither comes with the
// messages, so without this every group shows without a name and nobody can be
// mentioned. One GetJoinedGroups call brings everything, instead of a rate limited query
// per group. A failure degrades usability, not correctness.
func (c *Conn) syncGroups(cl waClient) {
	ctx, cancel := c.timeoutCtx(2 * time.Minute)
	defer cancel()
	groups, err := cl.GetJoinedGroups(ctx)
	if err != nil {
		c.log.Warn("failed to sync groups", "error", err)
		return
	}
	now := c.nowMs()
	named, withMembers := 0, 0
	for _, g := range groups {
		if !c.isCurrent(cl) {
			return
		}
		n, m := c.storeGroup(g, now)
		if n {
			named++
		}
		if m {
			withMembers++
		}
	}
	c.log.Info("groups synced", "named", named, "withMembers", withMembers)
}

// GetGroupParticipants returns a group's members, asking WhatsApp only when the local
// list is empty, older than maxAge (0 means one hour) or refresh is set. When the query
// fails the local list is returned, even if old: mentioning with a list from an hour ago
// beats not mentioning. A non-group JID gives an empty list.
func (c *Conn) GetGroupParticipants(ctx context.Context, groupJID string, refresh bool, maxAge time.Duration) ([]domain.GroupParticipant, error) {
	parsed, err := types.ParseJID(groupJID)
	if err != nil || parsed.Server != types.GroupServer {
		return []domain.GroupParticipant{}, nil
	}
	jid := parsed.ToNonAD()
	if maxAge <= 0 {
		maxAge = groupParticipantsTTL
	}
	syncedAt, err := c.store.GroupParticipantsSyncedAt(jid.String())
	if err != nil {
		return nil, err
	}
	fresh := syncedAt != nil && c.nowMs()-*syncedAt < maxAge.Milliseconds()
	if !fresh || refresh {
		if cl := c.current(); cl == nil {
			c.log.Warn("cannot fetch group members while disconnected; using local cache", "jid", jid.String())
		} else if info, err := cl.GetGroupInfo(ctx, jid); err != nil {
			c.log.Warn("failed to fetch group members; using local cache", "jid", jid.String(), "error", err)
		} else if info != nil {
			c.storeGroup(info, c.nowMs())
		}
	}
	list, err := c.store.ListGroupParticipants(jid.String())
	if err != nil {
		return nil, err
	}
	return domain.NonNil(list), nil
}
