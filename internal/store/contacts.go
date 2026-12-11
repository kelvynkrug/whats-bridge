package store

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strings"
	"unicode/utf16"

	"golang.org/x/text/unicode/norm"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/phone"
)

// normalizeText removes diacritics, lowercases and trims, for text comparison.
func normalizeText(s string) string {
	d := norm.NFD.String(s)
	var b strings.Builder
	b.Grow(len(d))
	for _, r := range d {
		if r >= 0x300 && r <= 0x36f {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(strings.ToLower(b.String()))
}

// onlyDigits keeps only the ASCII digits of a phone number or JID.
func onlyDigits(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// jsLen is the length of s as JavaScript counts it (UTF-16 code units), so score ratios
// match the original implementation.
func jsLen(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// partialScore is the score of a name that contains the query: the more of the name the
// query covers, the higher, capped at 0.75.
func partialScore(query, name string) float64 {
	ratio := float64(jsLen(query)) / float64(jsLen(name))
	return min(0.75, 0.5+0.25*ratio)
}

// numberMatches reports whether query digits match any candidate's digits by suffix.
func numberMatches(queryDigits string, candidates ...string) bool {
	if len(queryDigits) < 8 {
		return false
	}
	for _, d := range candidates {
		if len(d) >= 8 && (strings.HasSuffix(d, queryDigits) || strings.HasSuffix(queryDigits, d)) {
			return true
		}
	}
	return false
}

// firstToken is the first whitespace separated token of an already trimmed string.
func firstToken(s string) string {
	f := strings.Fields(s)
	if len(f) == 0 {
		return ""
	}
	return f[0]
}

// deref returns *p or "" for nil.
func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// UpsertContact inserts or updates a contact, keeping fields that come nil. Contact dates
// only move forward: an old message arriving after a new one never moves last_*_at back.
func (s *Store) UpsertContact(c domain.ContactRecord) error {
	return upsertContact(s.w, c)
}

// UpsertContacts is UpsertContact for many contacts in one transaction: the contact name
// sync writes thousands of rows, and one commit each would hold the writer for seconds.
func (s *Store) UpsertContacts(contacts []domain.ContactRecord) error {
	return s.tx(func(tx *sql.Tx) error {
		for _, c := range contacts {
			if err := upsertContact(tx, c); err != nil {
				return err
			}
		}
		return nil
	})
}

func upsertContact(q interface {
	Exec(query string, args ...any) (sql.Result, error)
}, c domain.ContactRecord) error {
	_, err := q.Exec(
		`INSERT INTO contacts (jid, push_name, saved_name, alias, phone_jid, last_inbound_at, last_outbound_at)
       VALUES (?, ?, ?, ?, ?, ?, ?)
       ON CONFLICT(jid) DO UPDATE SET
         push_name = COALESCE(excluded.push_name, contacts.push_name),
         saved_name = COALESCE(excluded.saved_name, contacts.saved_name),
         alias = COALESCE(excluded.alias, contacts.alias),
         phone_jid = COALESCE(excluded.phone_jid, contacts.phone_jid),
         last_inbound_at = COALESCE(MAX(excluded.last_inbound_at, contacts.last_inbound_at),
                                    excluded.last_inbound_at, contacts.last_inbound_at),
         last_outbound_at = COALESCE(MAX(excluded.last_outbound_at, contacts.last_outbound_at),
                                     excluded.last_outbound_at, contacts.last_outbound_at)`,
		c.JID, c.PushName, c.SavedName, c.Alias, c.PhoneJID, c.LastInboundAt, c.LastOutboundAt,
	)
	return err
}

// PhoneFor returns the phone JID of a contact when known, falling back to jid itself. The
// gate preview uses it to mask the real number instead of an opaque LID.
func (s *Store) PhoneFor(jid string) (string, error) {
	return phoneFor(context.Background(), s.r, jid)
}

// phoneFor is PhoneFor on any querier (so it also runs inside a transaction).
func phoneFor(ctx context.Context, q querier, jid string) (string, error) {
	var p *string
	err := q.QueryRowContext(ctx, `SELECT phone_jid FROM contacts WHERE jid = ?`, jid).Scan(&p)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && p == nil) {
		return jid, nil
	}
	if err != nil {
		return "", err
	}
	return *p, nil
}

// SetAlias sets (or replaces) the alias of a JID.
func (s *Store) SetAlias(alias, jid string) error {
	_, err := s.w.Exec(
		`INSERT INTO contacts (jid, push_name, alias, last_inbound_at, last_outbound_at)
       VALUES (?, NULL, ?, NULL, NULL)
       ON CONFLICT(jid) DO UPDATE SET alias = excluded.alias`, jid, alias)
	return err
}

// ClearSavedName forgets the address book name of the given JIDs: the owner removed the
// contact, and a name that stays would keep resolving to a number they gave up on.
func (s *Store) ClearSavedName(jids ...string) error {
	return s.tx(func(tx *sql.Tx) error {
		for _, jid := range jids {
			if _, err := tx.Exec(`UPDATE contacts SET saved_name = NULL WHERE jid = ?`, jid); err != nil {
				return err
			}
		}
		return nil
	})
}

// KeepSavedNames forgets the address book name of every contact whose JID is not in keep,
// and returns how many it cleared. A LID row whose phone is in keep stays: the session
// store does not always know the pair that an address book entry carried. It reconciles with the address book after a full sync,
// which is the only way to notice a contact removed while the daemon was away.
func (s *Store) KeepSavedNames(keep []string) (int, error) {
	kept := make(map[string]bool, len(keep))
	for _, jid := range keep {
		kept[jid] = true
	}
	cleared := 0
	err := s.tx(func(tx *sql.Tx) error {
		rows, err := tx.Query(`SELECT jid, COALESCE(phone_jid, '') FROM contacts WHERE saved_name IS NOT NULL`)
		if err != nil {
			return err
		}
		var gone []string
		for rows.Next() {
			var jid, phoneJID string
			if err := rows.Scan(&jid, &phoneJID); err != nil {
				rows.Close()
				return err
			}
			if !kept[jid] && !kept[phoneJID] {
				gone = append(gone, jid)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, jid := range gone {
			if _, err := tx.Exec(`UPDATE contacts SET saved_name = NULL WHERE jid = ?`, jid); err != nil {
				return err
			}
		}
		cleared = len(gone)
		return nil
	})
	return cleared, err
}

// LastContactAt returns the latest contact (inbound or outbound) with jid, or nil.
func (s *Store) LastContactAt(jid string) (*int64, error) {
	var in, out *int64
	err := s.r.QueryRow(`SELECT last_inbound_at, last_outbound_at FROM contacts WHERE jid = ?`, jid).Scan(&in, &out)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return maxContact(in, out), nil
}

// maxContact is the latest of two optional contact dates, or nil when both are nil.
func maxContact(in, out *int64) *int64 {
	if in == nil && out == nil {
		return nil
	}
	var a, b int64
	if in != nil {
		a = *in
	}
	if out != nil {
		b = *out
	}
	v := max(a, b)
	return &v
}

// ResolveContact resolves a contact query (alias, name, number or JID) into candidates
// sorted by confidence. It never collapses ambiguity: it returns every plausible
// candidate for the send gate to decide. Groups are matched by name too. A contact has up
// to two names, the one saved in the address book and the push name; the best match of the
// two counts.
func (s *Store) ResolveContact(query string) ([]domain.ContactMatch, error) {
	rows, err := s.r.Query(`SELECT jid, push_name, saved_name, alias, phone_jid, last_inbound_at, last_outbound_at FROM contacts`)
	if err != nil {
		return nil, err
	}
	var contacts []domain.ContactRecord
	for rows.Next() {
		var c domain.ContactRecord
		if err := rows.Scan(&c.JID, &c.PushName, &c.SavedName, &c.Alias, &c.PhoneJID, &c.LastInboundAt, &c.LastOutboundAt); err != nil {
			rows.Close()
			return nil, err
		}
		contacts = append(contacts, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	normalizedQuery := normalizeText(query)
	queryDigits := onlyDigits(query)
	hasAt := strings.Contains(query, "@")
	looksLikeNumber := hasAt || len(queryDigits) >= 8

	matches := make([]domain.ContactMatch, 0)
	// Matched LID contact -> its real phone (to dedupe below).
	lidPhones := map[string]string{}

	notePhone := func(c domain.ContactRecord) {
		if c.PhoneJID != nil && *c.PhoneJID != "" && *c.PhoneJID != c.JID {
			lidPhones[c.JID] = *c.PhoneJID
		}
	}
	for _, c := range contacts {
		if looksLikeNumber {
			// A LID contact keeps the real phone in phone_jid: searching by the phone has
			// to find it.
			jidMatches := hasAt && (normalizeText(c.JID) == normalizedQuery ||
				(c.PhoneJID != nil && normalizeText(*c.PhoneJID) == normalizedQuery))
			if jidMatches || numberMatches(queryDigits, onlyDigits(c.JID), onlyDigits(deref(c.PhoneJID))) {
				matches = append(matches, toContactMatch(c, 0.95, domain.ReasonNumber))
				notePhone(c)
			}
			continue
		}

		if c.Alias != nil && *c.Alias != "" && normalizeText(*c.Alias) == normalizedQuery {
			matches = append(matches, toContactMatch(c, 1.0, domain.ReasonAlias))
			notePhone(c)
			continue
		}

		var score float64
		var reason domain.MatchReason
		for _, n := range []*string{c.SavedName, c.PushName} {
			if n == nil || *n == "" {
				continue
			}
			name := normalizeText(*n)
			if name == normalizedQuery {
				score, reason = 0.9, domain.ReasonExactName
				break
			}
			if normalizedQuery != "" && strings.Contains(name, normalizedQuery) {
				if p := partialScore(normalizedQuery, name); p > score {
					score, reason = p, domain.ReasonPartialName
				}
			}
		}
		if score > 0 {
			matches = append(matches, toContactMatch(c, score, reason))
			notePhone(c)
		}
	}

	// Groups are valid read and send targets too, and nobody refers to a group by JID.
	if !looksLikeNumber && normalizedQuery != "" {
		grows, err := s.r.Query(`SELECT jid, name FROM chats WHERE is_group = 1 AND name IS NOT NULL`)
		if err != nil {
			return nil, err
		}
		type group struct{ jid, name string }
		var groups []group
		for grows.Next() {
			var g group
			if err := grows.Scan(&g.jid, &g.name); err != nil {
				grows.Close()
				return nil, err
			}
			groups = append(groups, g)
		}
		grows.Close()
		if err := grows.Err(); err != nil {
			return nil, err
		}
		for _, g := range groups {
			name := normalizeText(g.name)
			var score float64
			switch {
			case name == normalizedQuery:
				score = 0.9
			case strings.Contains(name, normalizedQuery):
				score = partialScore(normalizedQuery, name)
			default:
				continue
			}
			reason := domain.ReasonPartialName
			if score == 0.9 {
				reason = domain.ReasonExactName
			}
			last, err := s.LastContactAt(g.jid)
			if err != nil {
				return nil, err
			}
			matches = append(matches, domain.ContactMatch{
				JID:           g.jid,
				Name:          domain.Ptr(g.name),
				Alias:         nil,
				MaskedNumber:  phone.Mask(g.jid),
				Score:         score,
				Reason:        reason,
				LastContactAt: last,
			})
		}
	}

	// The same person often exists twice: by phone and by LID (with the phone in
	// phone_jid), and both rows carry the name. Matching both is not ambiguity, and returning both
	// would make the gate refuse with AMBIGUOUS_CONTACT: the phone JID stays, with the
	// better of the two matches (the rows may carry different names).
	if len(lidPhones) > 0 {
		matched := map[string]int{}
		for i, m := range matches {
			matched[m.JID] = i
		}
		for _, m := range matches {
			if p, ok := lidPhones[m.JID]; ok {
				if i, ok := matched[p]; ok && m.Score > matches[i].Score {
					matches[i].Score, matches[i].Reason = m.Score, m.Reason
				}
			}
		}
		kept := matches[:0]
		for _, m := range matches {
			if p, ok := lidPhones[m.JID]; ok {
				if _, hit := matched[p]; hit {
					continue
				}
			}
			kept = append(kept, m)
		}
		matches = kept
	}

	sort.SliceStable(matches, func(i, j int) bool { return matches[i].Score > matches[j].Score })
	return matches, nil
}

// toContactMatch builds a ContactMatch from a loaded contact. The name is the one the
// owner saved, or the push name when there is none. It masks the real phone when known; a
// masked LID would read as a fake number.
func toContactMatch(c domain.ContactRecord, score float64, reason domain.MatchReason) domain.ContactMatch {
	masked := c.JID
	if c.PhoneJID != nil {
		masked = *c.PhoneJID
	}
	return domain.ContactMatch{
		JID:           c.JID,
		Name:          coalesce(nonBlank(c.SavedName), c.PushName),
		Alias:         c.Alias,
		MaskedNumber:  phone.Mask(masked),
		Score:         score,
		Reason:        reason,
		LastContactAt: maxContact(c.LastInboundAt, c.LastOutboundAt),
	}
}

// groupParticipantSelect lists a group's members with name and alias from contacts. The
// double LEFT JOIN covers both ways a contact may be indexed: by the addressing id (LID in
// new groups) or by the phone.
const groupParticipantSelect = `
  SELECT gp.group_jid, gp.jid, gp.phone_jid, gp.name, gp.is_admin, gp.updated_at,
         COALESCE(ct.push_name, ctp.push_name) AS push_name,
         COALESCE(NULLIF(ct.saved_name, ''), NULLIF(ctp.saved_name, '')) AS saved_name,
         COALESCE(ct.alias, ctp.alias) AS alias
    FROM group_participants gp
    LEFT JOIN contacts ct ON ct.jid = gp.jid
    LEFT JOIN contacts ctp ON ctp.jid = gp.phone_jid
   WHERE gp.group_jid = ?`

// namedParticipant is a group_participants row enriched with contacts data.
type namedParticipant struct {
	domain.GroupParticipant
	pushName  *string
	savedName *string
	alias     *string
}

// queryNamedParticipants runs groupParticipantSelect plus suffix.
func (s *Store) queryNamedParticipants(groupJID, suffix string) ([]namedParticipant, error) {
	rows, err := s.r.Query(groupParticipantSelect+suffix, groupJID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []namedParticipant
	for rows.Next() {
		var p namedParticipant
		var isAdmin int
		if err := rows.Scan(&p.GroupJID, &p.JID, &p.PhoneJID, &p.Name, &isAdmin, &p.UpdatedAt, &p.pushName, &p.savedName, &p.alias); err != nil {
			return nil, err
		}
		p.IsAdmin = isAdmin == 1
		out = append(out, p)
	}
	return out, rows.Err()
}

// ReplaceGroupParticipants replaces a group's member list with the one just fetched from
// WhatsApp. Only JID, PhoneJID, Name and IsAdmin of each participant are used; the group
// and the timestamp come from the arguments.
//
// It is replace-all, not upsert: whoever leaves the group has to leave here too, or they
// would stay mentionable, and mentioning a former member leaks their number in the group.
// It runs in a transaction so a failure halfway never leaves the group without members.
func (s *Store) ReplaceGroupParticipants(groupJID string, participants []domain.GroupParticipant, now int64) error {
	return s.tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM group_participants WHERE group_jid = ?`, groupJID); err != nil {
			return err
		}
		for _, p := range participants {
			if _, err := tx.Exec(
				`INSERT INTO group_participants (group_jid, jid, phone_jid, name, is_admin, updated_at)
         VALUES (?, ?, ?, ?, ?, ?)
         ON CONFLICT(group_jid, jid) DO UPDATE SET
           phone_jid = COALESCE(excluded.phone_jid, group_participants.phone_jid),
           name = COALESCE(excluded.name, group_participants.name),
           is_admin = excluded.is_admin, updated_at = excluded.updated_at`,
				groupJID, p.JID, p.PhoneJID, p.Name, b2i(p.IsAdmin), now); err != nil {
				return err
			}
		}
		return nil
	})
}

// ListGroupParticipants lists a group's known members, admins first. Internal use: it
// carries the raw PhoneJID.
func (s *Store) ListGroupParticipants(groupJID string) ([]domain.GroupParticipant, error) {
	rows, err := s.r.Query(
		`SELECT group_jid, jid, phone_jid, name, is_admin, updated_at
       FROM group_participants WHERE group_jid = ? ORDER BY is_admin DESC, jid`, groupJID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.GroupParticipant, 0)
	for rows.Next() {
		var p domain.GroupParticipant
		var isAdmin int
		if err := rows.Scan(&p.GroupJID, &p.JID, &p.PhoneJID, &p.Name, &isAdmin, &p.UpdatedAt); err != nil {
			return nil, err
		}
		p.IsAdmin = isAdmin == 1
		out = append(out, p)
	}
	return out, rows.Err()
}

// ListGroupMembers lists a group's members for the API: name resolved from contacts and
// number masked. WhatsApp's group metadata has no participant names.
func (s *Store) ListGroupMembers(groupJID string) ([]domain.GroupMember, error) {
	rows, err := s.queryNamedParticipants(groupJID, ` ORDER BY gp.is_admin DESC, gp.jid`)
	if err != nil {
		return nil, err
	}
	out := make([]domain.GroupMember, 0, len(rows))
	for _, r := range rows {
		out = append(out, domain.GroupMember{
			JID:          r.JID,
			Name:         coalesce(r.Name, r.savedName, r.pushName),
			Alias:        r.alias,
			MaskedNumber: maskParticipant(r.GroupParticipant),
			IsAdmin:      r.IsAdmin,
		})
	}
	return out, nil
}

// nonBlank returns p, or nil when it points to a blank string.
func nonBlank(p *string) *string {
	if p == nil || strings.TrimSpace(*p) == "" {
		return nil
	}
	return p
}

// coalesce returns the first non-nil pointer.
func coalesce(ps ...*string) *string {
	for _, p := range ps {
		if p != nil {
			return p
		}
	}
	return nil
}

// maskParticipant masks the real phone when known; a masked LID would read as a fake number.
func maskParticipant(p domain.GroupParticipant) string {
	if p.PhoneJID != nil {
		return phone.Mask(*p.PhoneJID)
	}
	return phone.Mask(p.JID)
}

// GroupParticipantsSyncedAt is when a group's members were last synced, or nil if never.
func (s *Store) GroupParticipantsSyncedAt(groupJID string) (*int64, error) {
	var ts *int64
	err := s.r.QueryRow(`SELECT MAX(updated_at) FROM group_participants WHERE group_jid = ?`, groupJID).Scan(&ts)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return ts, err
}

// ResolveGroupParticipant resolves a query (name, alias, number or JID) into members of
// THAT group, sorted by confidence. The group scope is the point: mentioning someone
// outside is a leak, and "Allan" may be another Allan in another group. Names come from
// contacts; a member who never spoke and is not a contact is only findable by number.
func (s *Store) ResolveGroupParticipant(groupJID, query string) ([]domain.GroupParticipantMatch, error) {
	rows, err := s.queryNamedParticipants(groupJID, "")
	if err != nil {
		return nil, err
	}
	normalizedQuery := normalizeText(query)
	queryDigits := onlyDigits(query)
	hasAt := strings.Contains(query, "@")
	looksLikeNumber := hasAt || len(queryDigits) >= 8
	matches := make([]domain.GroupParticipantMatch, 0)

	for _, r := range rows {
		if looksLikeNumber {
			jidMatches := hasAt && (normalizeText(r.JID) == normalizedQuery ||
				(r.PhoneJID != nil && normalizeText(*r.PhoneJID) == normalizedQuery))
			if jidMatches || numberMatches(queryDigits, onlyDigits(r.JID), onlyDigits(deref(r.PhoneJID))) {
				matches = append(matches, toParticipantMatch(r, 0.95, domain.ReasonNumber))
			}
			continue
		}

		if r.alias != nil && *r.alias != "" && normalizeText(*r.alias) == normalizedQuery {
			matches = append(matches, toParticipantMatch(r, 1.0, domain.ReasonAlias))
			continue
		}
		if normalizedQuery == "" {
			continue
		}

		var names []string
		for _, n := range []*string{r.Name, r.savedName, r.pushName} {
			if n != nil && *n != "" {
				names = append(names, *n)
			}
		}
		found := false
		var bestScore float64
		var bestReason domain.MatchReason
		for _, n := range names {
			name := normalizeText(n)
			if name == normalizedQuery {
				found, bestScore, bestReason = true, 0.9, domain.ReasonExactName
				break
			}
			// The first name counts as exact: nobody says "mention Allan Pereira da Silva".
			if firstToken(name) == normalizedQuery {
				if !found || bestScore < 0.85 {
					found, bestScore, bestReason = true, 0.85, domain.ReasonExactName
				}
				continue
			}
			if strings.Contains(name, normalizedQuery) {
				score := partialScore(normalizedQuery, name)
				if !found || score > bestScore {
					found, bestScore, bestReason = true, score, domain.ReasonPartialName
				}
			}
		}
		if found {
			matches = append(matches, toParticipantMatch(r, bestScore, bestReason))
		}
	}

	sort.SliceStable(matches, func(i, j int) bool { return matches[i].Score > matches[j].Score })
	return matches, nil
}

// toParticipantMatch builds a GroupParticipantMatch from an enriched row.
func toParticipantMatch(r namedParticipant, score float64, reason domain.MatchReason) domain.GroupParticipantMatch {
	return domain.GroupParticipantMatch{
		JID:          r.JID,
		PhoneJID:     r.PhoneJID,
		Name:         coalesce(r.Name, r.savedName, r.pushName),
		Alias:        r.alias,
		MaskedNumber: maskParticipant(r.GroupParticipant),
		IsAdmin:      r.IsAdmin,
		Score:        score,
		Reason:       reason,
	}
}

// FillMissingSenderNames fills sender_name of received messages that arrived without one
// from the contact push names. WhatsApp sends the names of history senders apart from the
// messages (the history sync push name list), often after them. A LID sender with no name
// of its own takes the name of its phone JID's contact. Both passes look contacts up by
// primary key, so the cost is one scan of the unnamed messages.
func (s *Store) FillMissingSenderNames() (int, error) {
	tx, err := s.w.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	total := 0
	for _, q := range []string{
		`UPDATE messages SET sender_name = (
            SELECT c.push_name FROM contacts c WHERE c.jid = messages.sender_jid)
          WHERE sender_name IS NULL AND from_me = 0
            AND sender_jid IN (SELECT jid FROM contacts WHERE push_name <> '')`,
		`UPDATE messages SET sender_name = (
            SELECT p.push_name FROM contacts l JOIN contacts p ON p.jid = l.phone_jid
             WHERE l.jid = messages.sender_jid)
          WHERE sender_name IS NULL AND from_me = 0
            AND sender_jid IN (
              SELECT l.jid FROM contacts l JOIN contacts p ON p.jid = l.phone_jid
               WHERE p.push_name <> '')`,
	} {
		res, err := tx.Exec(q)
		if err != nil {
			return 0, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		total += int(n)
	}
	return total, tx.Commit()
}
