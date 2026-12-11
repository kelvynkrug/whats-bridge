package send

import (
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

// mention builds a resolved mention from the group's addressing JID.
func mention(jid string, name *string, query string, phoneJID *string) ResolvedMention {
	jids := []string{jid}
	if phoneJID != nil && *phoneJID != jid {
		jids = append(jids, *phoneJID)
	}
	return ResolvedMention{
		JID:          jid,
		PhoneJID:     phoneJID,
		Name:         name,
		MaskedNumber: "+55 51 ****-0000",
		Query:        query,
		Placeholder:  PlaceholderFor(jid),
		MentionJIDs:  jids,
	}
}

var (
	allan = mention("5551999998888@s.whatsapp.net", domain.Ptr("Allan Pereira"), "Allan", nil)
	bia   = mention("5551977776666@s.whatsapp.net", domain.Ptr("Beatriz Souza"), "Bia", nil)
	// prefix is a short number that is a prefix of Allan's.
	prefix = mention("5551999@s.whatsapp.net", domain.Ptr("Prefixo"), "Prefixo", nil)
	// joseLID is a LID-addressed group member with a known phone.
	joseLID = mention("123456789012345@lid", domain.Ptr("José"), "José", domain.Ptr("5551955554444@s.whatsapp.net"))
)

func assertApplied(t *testing.T, text string, mentions []ResolvedMention, want string) {
	t.Helper()
	if got := ApplyMentionPlaceholders(text, mentions); got != want {
		t.Errorf("ApplyMentionPlaceholders(%q) = %q, want %q", text, got, want)
	}
}

func assertChunk(t *testing.T, chunk string, mentions []ResolvedMention, want []string) {
	t.Helper()
	if got := MentionsForChunk(chunk, mentions); !reflect.DeepEqual(got, want) {
		t.Errorf("MentionsForChunk(%q) = %q, want %q", chunk, got, want)
	}
}

func TestPlaceholderForUsesDigitsOfLocalPart(t *testing.T) {
	cases := map[string]string{
		"5551999998888@s.whatsapp.net": "@5551999998888",
		"5551999998888@c.us":           "@5551999998888",
		"123456789012345@lid":          "@123456789012345",
	}
	for jid, want := range cases {
		if got := PlaceholderFor(jid); got != want {
			t.Errorf("PlaceholderFor(%q) = %q, want %q", jid, got, want)
		}
	}
}

func TestContainsPlaceholderFindsFullNumberAnywhere(t *testing.T) {
	for _, text := range []string{"@5551999998888 bom dia", "bom dia @5551999998888, tudo?", "bom dia @5551999998888"} {
		if !ContainsPlaceholder(text, "@5551999998888") {
			t.Errorf("not found in %q", text)
		}
	}
}

func TestContainsPlaceholderPrefixDoesNotMatchInsideLongerNumber(t *testing.T) {
	if ContainsPlaceholder("oi @5551999998888", "@5551999") {
		t.Error("prefix matched inside a longer number")
	}
	if ContainsPlaceholder("oi @5551999", "@5551999998888") {
		t.Error("longer number matched a prefix")
	}
	if !ContainsPlaceholder("oi @5551999 e @5551999998888", "@5551999") {
		t.Error("whole prefix number not found")
	}
}

func TestContainsPlaceholderDigitsWithoutAtOrEmptyPlaceholder(t *testing.T) {
	if ContainsPlaceholder("liga no 5551999998888", "@5551999998888") {
		t.Error("digits without @ must not count")
	}
	if ContainsPlaceholder("oi @ todos", "@") {
		t.Error("empty placeholder must not count")
	}
}

func TestApplyMentionPlaceholdersWithoutMentionsKeepsText(t *testing.T) {
	assertApplied(t, "  oi @Allan  ", nil, "  oi @Allan  ")
}

func TestApplyMentionPlaceholdersDoesNotDuplicate(t *testing.T) {
	assertApplied(t, "valeu @5551999998888!", []ResolvedMention{allan}, "valeu @5551999998888!")
}

func TestApplyMentionPlaceholdersReplacesNameIgnoringCaseAndAccents(t *testing.T) {
	m := []ResolvedMention{allan}
	assertApplied(t, "Bom dia @Allan, tudo bem?", m, "Bom dia @5551999998888, tudo bem?")
	assertApplied(t, "valeu @allan!", m, "valeu @5551999998888!")
	assertApplied(t, "oi @ÁLLAN", m, "oi @5551999998888")
}

func TestApplyMentionPlaceholdersMatchesFirstNameWhenQueryWasANumber(t *testing.T) {
	byNumber := mention("5551999998888@s.whatsapp.net", domain.Ptr("Allan Pereira"), "5551999998888", nil)
	assertApplied(t, "fala @Allan", []ResolvedMention{byNumber}, "fala @5551999998888")
}

func TestApplyMentionPlaceholdersCutsOriginalStringWithAccentsBefore(t *testing.T) {
	jose := mention("5551955554444@s.whatsapp.net", domain.Ptr("José"), "José", nil)
	assertApplied(t, "Ação pendente: @José, revisão até sexta.", []ResolvedMention{jose},
		"Ação pendente: @5551955554444, revisão até sexta.")
}

func TestApplyMentionPlaceholdersPrefixesWhenNoToken(t *testing.T) {
	assertApplied(t, "bom dia", []ResolvedMention{allan}, "@5551999998888 bom dia")
	assertApplied(t, "falei com o @Bruno", []ResolvedMention{allan}, "@5551999998888 falei com o @Bruno")
}

func TestApplyMentionPlaceholdersSeveralMentionsInOrder(t *testing.T) {
	carla := mention("5551933332222@s.whatsapp.net", domain.Ptr("Carla"), "Carla", nil)
	assertApplied(t, "pessoal, @Bia vai apresentar", []ResolvedMention{allan, bia, carla},
		"@5551999998888 @5551933332222 pessoal, @5551977776666 vai apresentar")
}

func TestApplyMentionPlaceholdersPrefixNumberIsNotPresent(t *testing.T) {
	assertApplied(t, "oi @5551999998888", []ResolvedMention{prefix}, "@5551999 oi @5551999998888")
	assertApplied(t, "oi @5551999998888", []ResolvedMention{allan, prefix}, "@5551999 oi @5551999998888")
}

func TestApplyMentionPlaceholdersLIDUsesLIDDigits(t *testing.T) {
	assertApplied(t, "valeu @Jose", []ResolvedMention{joseLID}, "valeu @123456789012345")
}

func TestApplyMentionPlaceholdersTrailingPunctuationIsNotPartOfName(t *testing.T) {
	m := []ResolvedMention{allan}
	assertApplied(t, "Valeu @Allan.", m, "Valeu @5551999998888.")
	assertApplied(t, "Valeu @Allan...", m, "Valeu @5551999998888...")
	assertApplied(t, "@Allan- tudo certo?", m, "@5551999998888- tudo certo?")
}

func TestApplyMentionPlaceholdersDotAndHyphenInsideName(t *testing.T) {
	anaMaria := mention("5551933332222@s.whatsapp.net", domain.Ptr("Ana-Maria"), "Ana-Maria", nil)
	joseSilva := mention("5551944443333@s.whatsapp.net", domain.Ptr("jose.silva"), "jose.silva", nil)
	assertApplied(t, "oi @Ana-Maria.", []ResolvedMention{anaMaria}, "oi @5551933332222.")
	assertApplied(t, "e @jose.silva?", []ResolvedMention{joseSilva}, "e @5551944443333?")
}

func TestMentionsForChunkOnlyMentionsPresentInChunk(t *testing.T) {
	m := []ResolvedMention{allan, bia}
	assertChunk(t, "@5551999998888 bom dia", m, []string{"5551999998888@s.whatsapp.net"})
	assertChunk(t, "e você, @5551977776666?", m, []string{"5551977776666@s.whatsapp.net"})
	assertChunk(t, "tchau", m, []string{})
	assertChunk(t, "@5551977776666 e @5551999998888", m, []string{"5551999998888@s.whatsapp.net", "5551977776666@s.whatsapp.net"})
	if MentionsForChunk("tchau", m) == nil {
		t.Error("result must never be nil")
	}
}

func TestMentionsForChunkPrefixDoesNotBringWrongMention(t *testing.T) {
	assertChunk(t, "oi @5551999998888", []ResolvedMention{prefix}, []string{})
	assertChunk(t, "oi @5551999998888", []ResolvedMention{prefix, allan}, []string{"5551999998888@s.whatsapp.net"})
}

func TestMentionsForChunkLIDNotifiesLIDAndPhoneOnce(t *testing.T) {
	assertChunk(t, "@123456789012345 e de novo @123456789012345", []ResolvedMention{joseLID},
		[]string{"123456789012345@lid", "5551955554444@s.whatsapp.net"})
}

func TestMentionsWithSplitEveryBubbleNotifiesExactlyWhoAppears(t *testing.T) {
	m := []ResolvedMention{allan, bia}
	text := ApplyMentionPlaceholders(
		"Bom dia @Allan, pode revisar o PR hoje? Preciso disso até o almoço. Depois fala com a @Bia sobre o deploy.", m)
	bubbles := SplitBubbles(text)
	if len(bubbles) < 2 {
		t.Fatalf("got %q", bubbles)
	}
	all := map[string]bool{}
	for _, b := range bubbles {
		got := MentionsForChunk(b, m)
		has := func(jid string) bool {
			for _, x := range got {
				if x == jid {
					return true
				}
			}
			return false
		}
		if has(allan.JID) != strings.Contains(b, allan.Placeholder) || has(bia.JID) != strings.Contains(b, bia.Placeholder) {
			t.Errorf("bubble %q notifies %q", b, got)
		}
		for _, x := range got {
			all[x] = true
		}
	}
	var keys []string
	for k := range all {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	want := []string{allan.JID, bia.JID}
	sort.Strings(want)
	if !reflect.DeepEqual(keys, want) {
		t.Errorf("every requested mention must reach some bubble: %q", keys)
	}
}
