package send

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// WhatsApp needs two things for a group mention to work, and getting either wrong fails
// silently: the person's JID in contextInfo.mentionedJid (what notifies) and a literal
// "@<digits>" in the text (what the recipient's app renders as a clickable chip). The
// functions in this file keep the two in sync.

// ResolvedMention is a mention already resolved to a member of the target group.
type ResolvedMention struct {
	// JID is the group's addressing JID for the member, the one that goes in mentionedJid.
	JID string `json:"jid"`
	// PhoneJID is the real phone JID, when known and different from JID (LID groups).
	PhoneJID *string `json:"phoneJid"`
	// Name is the member's display name, when known.
	Name *string `json:"name"`
	// MaskedNumber is the masked phone number shown to the human.
	MaskedNumber string `json:"maskedNumber"`
	// Query is how the agent asked for the mention ("Allan", a number or the JID).
	Query string `json:"query"`
	// Placeholder is the literal that must appear in the text, e.g. "@5551999998888".
	Placeholder string `json:"placeholder"`
	// MentionJIDs are all the JIDs this mention notifies. In a LID-addressed group both
	// the LID and the phone JID are sent: they are the same person, and depending on the
	// app version the "@<digits>" in the text may be matched against either.
	MentionJIDs []string `json:"mentionJids"`
}

// nameTokenRe captures "@name" tokens written by the agent. Dot and hyphen only count in
// the middle of the name ("@ana-maria", "@jose.silva"); at the end they are punctuation,
// so "@Allan." captures "Allan". RE2 is leftmost-first like the original engine here.
var nameTokenRe = regexp.MustCompile(`@([\p{L}\p{N}_]+(?:[.\-][\p{L}\p{N}_]+)*)`)

// normalizeText removes accents (NFD minus U+0300..U+036F), lowercases and trims.
func normalizeText(s string) string {
	decomposed := norm.NFD.String(s)
	stripped := strings.Map(func(r rune) rune {
		if r >= 0x0300 && r <= 0x036F {
			return -1
		}
		return r
	}, decomposed)
	return jsTrim(strings.ToLower(stripped))
}

// onlyDigits keeps only the ASCII digits of s.
func onlyDigits(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// PlaceholderFor builds the "@<digits>" literal WhatsApp needs in the text for a JID:
// "@" followed by the digits of the JID's local part.
func PlaceholderFor(jid string) string {
	local, _, _ := strings.Cut(jid, "@")
	return "@" + onlyDigits(local)
}

// ContainsPlaceholder reports whether text contains placeholder as a whole number: the
// next character must not be an ASCII digit, so "@5551999" does not match inside
// "@5551999998888". Two members may share a prefix, and mentioning the wrong person is
// worse than not mentioning at all. The placeholder's first character (the "@") is
// replaced by a literal "@" and the rest is matched literally.
func ContainsPlaceholder(text, placeholder string) bool {
	if placeholder == "" {
		return false
	}
	_, size := utf8.DecodeRuneInString(placeholder)
	digits := placeholder[size:]
	if digits == "" {
		return false
	}
	needle := "@" + digits
	for from := 0; ; {
		i := strings.Index(text[from:], needle)
		if i < 0 {
			return false
		}
		end := from + i + len(needle)
		if end >= len(text) || text[end] < '0' || text[end] > '9' {
			return true
		}
		from = from + i + 1
	}
}

// labelsFor returns the labels the agent may have written as "@Someone" for a mention:
// the normalized query and name, and the first word of each. Labels with "@" or with 8
// or more digits (phone numbers) are skipped.
func labelsFor(m ResolvedMention) []string {
	raw := []string{m.Query, ""}
	if m.Name != nil {
		raw[1] = *m.Name
	}
	var labels []string
	add := func(l string) {
		for _, x := range labels {
			if x == l {
				return
			}
		}
		labels = append(labels, l)
	}
	for _, value := range raw {
		normalized := normalizeText(value)
		if normalized == "" || strings.Contains(normalized, "@") || len(onlyDigits(normalized)) >= 8 {
			continue
		}
		add(normalized)
		if first := strings.FieldsFunc(normalized, isJSSpace); len(first) > 0 {
			add(first[0])
		}
	}
	return labels
}

// replaceNameToken replaces the first "@Name" matching the mention with its placeholder.
// The token is compared normalized but the original string is cut by the match indices,
// since normalizing the whole string would change its length. ok is false when nothing
// matched.
func replaceNameToken(text string, m ResolvedMention) (string, bool) {
	labels := labelsFor(m)
	if len(labels) == 0 {
		return "", false
	}
	for _, loc := range nameTokenRe.FindAllStringSubmatchIndex(text, -1) {
		token := normalizeText(text[loc[2]:loc[3]])
		for _, l := range labels {
			if l == token {
				return text[:loc[0]] + m.Placeholder + text[loc[1]:], true
			}
		}
	}
	return "", false
}

// ApplyMentionPlaceholders makes sure every mention has its "@<digits>" in the text and
// returns the final text. In order: the placeholder is already there (left as is); the
// agent wrote "@Allan" (replaced by the number, the app renders the name back); nothing
// (prefixed at the start, which is how a person tags someone before talking).
func ApplyMentionPlaceholders(text string, mentions []ResolvedMention) string {
	if len(mentions) == 0 {
		return text
	}
	out := text
	var missing []string
	for _, m := range mentions {
		if ContainsPlaceholder(out, m.Placeholder) {
			continue
		}
		if replaced, ok := replaceNameToken(out, m); ok {
			out = replaced
			continue
		}
		missing = append(missing, m.Placeholder)
	}
	if len(missing) > 0 {
		out = jsTrim(strings.Join(missing, " ") + " " + out)
	}
	return out
}

// MentionsForChunk returns the JIDs to notify in one piece of the send (a bubble or a
// media caption): only the mentions whose placeholder appears in it, without repeats.
// Sending mentionedJid for a bubble without the "@<digits>" notifies the person without
// showing a mention. The result is never nil.
func MentionsForChunk(chunk string, mentions []ResolvedMention) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, m := range mentions {
		if !ContainsPlaceholder(chunk, m.Placeholder) {
			continue
		}
		for _, jid := range m.MentionJIDs {
			if !seen[jid] {
				seen[jid] = true
				out = append(out, jid)
			}
		}
	}
	return out
}
