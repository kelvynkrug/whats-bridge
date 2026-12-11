// Package phone formats WhatsApp JIDs for humans without leaking full numbers.
package phone

import (
	"strings"
	"unicode"
)

// Mask returns the JID with only the last 4 digits visible.
//
// Security rule: only phone JIDs (@s.whatsapp.net, @c.us) are formatted as phone numbers.
// A LID (@lid) is an opaque id, and formatting it as a number produces a fake phone that
// invites the human to approve a send based on false information. When the real phone
// behind a LID is known, pass that instead.
func Mask(jid string) string {
	local, domain, _ := strings.Cut(jid, "@")

	switch domain {
	case "g.us":
		return "group"
	case "broadcast", "newsletter":
		return domain
	}

	var digits strings.Builder
	for _, r := range local {
		if r >= '0' && r <= '9' {
			digits.WriteRune(r)
		}
	}
	d := digits.String()

	if domain != "s.whatsapp.net" && domain != "c.us" {
		tail := lastN(d, 4)
		if tail == "" {
			return "no number"
		}
		return "no number (id ****" + tail + ")"
	}

	if len(d) <= 4 {
		return "****" + d
	}
	tail := lastN(d, 4)
	country := d[:2]
	area := ""
	if len(d) >= 10 {
		area = d[2:4]
	}
	return strings.Join(strings.FieldsFunc("+"+country+" "+area+" ****-"+tail, unicode.IsSpace), " ")
}

func lastN(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}
