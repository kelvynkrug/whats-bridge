package send

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

// words returns the words of the text, ignoring any whitespace or line break.
func words(text string) []string {
	return strings.FieldsFunc(text, isJSSpace)
}

func removeSpaces(s string) string {
	return strings.Join(strings.FieldsFunc(s, isJSSpace), "")
}

func collapseSpaces(s string) string {
	return strings.Join(strings.FieldsFunc(s, isJSSpace), " ")
}

func assertBubbles(t *testing.T, text string, want []string) {
	t.Helper()
	got := SplitBubbles(text)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("SplitBubbles(%q)\n got %q\nwant %q", text, got, want)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func TestJSLenCountsUTF16Units(t *testing.T) {
	cases := map[string]int{"": 0, "abc": 3, "ação": 4, "😀": 2, "👨‍👩‍👧‍👦": 11, "𝐀": 2}
	for s, want := range cases {
		if got := jsLen(s); got != want {
			t.Errorf("jsLen(%q) = %d, want %d", s, got, want)
		}
	}
}

func TestJSTrimMatchesJavaScript(t *testing.T) {
	if got := jsTrim("\ufeff\u00a0 x \u2028"); got != "x" {
		t.Errorf("got %q", got)
	}
	if got := jsTrim("\u0085x\u0085"); got != "\u0085x\u0085" {
		t.Errorf("U+0085 is not JavaScript whitespace, got %q", got)
	}
}

func TestSplitBubblesShortTextWithoutStrongPunctIsOneBubble(t *testing.T) {
	assertBubbles(t, "oi tudo bem", []string{"oi tudo bem"})
	assertBubbles(t, "  oi, tudo bem  \n", []string{"oi, tudo bem"})
}

func TestSplitBubblesEmptyOrBlankYieldsNoBubble(t *testing.T) {
	assertBubbles(t, "", []string{})
	assertBubbles(t, "   \n\t ", []string{})
	if SplitBubbles("") == nil {
		t.Error("result must be an empty slice, never nil")
	}
}

func TestSplitBubblesLongTextWithoutBoundaryStaysOneBubble(t *testing.T) {
	text := "vou passar aí mais tarde pra gente conversar com calma sobre aquele assunto " +
		"do projeto e ver o que dá pra fazer até o fim do mês sem atropelar ninguém"
	if jsLen(text) <= 120 {
		t.Fatal("fixture must be longer than 120")
	}
	assertBubbles(t, text, []string{text})
}

func TestSplitBubblesSplitsAtSentenceBoundary(t *testing.T) {
	assertBubbles(t, "Oi. Tudo bem?", []string{"Oi.", "Tudo bem?"})
	assertBubbles(t, "Chego às 10h! Pode ser? Me avisa.", []string{"Chego às 10h!", "Pode ser?", "Me avisa."})
}

func TestSplitBubblesAcceptsLowercaseAfterBoundary(t *testing.T) {
	assertBubbles(t, "isso aí. depois a gente vê. valeu", []string{"isso aí.", "depois a gente vê.", "valeu"})
}

func TestSplitBubblesMergesDownToFourWithoutLosingWords(t *testing.T) {
	text := "Primeiro ponto. Segundo ponto. Terceiro ponto. Quarto ponto. Quinto ponto. Sexto."
	b := SplitBubbles(text)
	if len(b) != 4 {
		t.Fatalf("got %d bubbles: %q", len(b), b)
	}
	if !reflect.DeepEqual(words(strings.Join(b, " ")), words(text)) {
		t.Errorf("words changed: %q", b)
	}
}

func TestSplitBubblesNeverCutsAWord(t *testing.T) {
	texts := []string{
		"Oi. Tudo bem? Queria confirmar a reunião de amanhã. Pode ser às 15h? Abraço!",
		"Paralelepípedo. Inconstitucionalissimamente falando, não. Otorrinolaringologista amanhã.",
		"Ok! Então fica assim: eu levo o bolo. Você leva o refri. A Bia leva os salgados. Combinado? Fechou.",
	}
	for _, text := range texts {
		b := SplitBubbles(text)
		if !reflect.DeepEqual(words(strings.Join(b, " ")), words(text)) {
			t.Errorf("words changed for %q: %q", text, b)
		}
		for _, x := range b {
			if x != jsTrim(x) {
				t.Errorf("bubble %q is not trimmed", x)
			}
		}
	}
}

func TestSplitBubblesAbbreviationIsNotABoundary(t *testing.T) {
	assertBubbles(t, "Falei com o sr. Silva hoje. Ele vem amanhã.", []string{"Falei com o sr. Silva hoje.", "Ele vem amanhã."})
	assertBubbles(t, "Traz arroz, feijão etc. e tal. Valeu.", []string{"Traz arroz, feijão etc. e tal.", "Valeu."})
}

func TestSplitBubblesDecimalIsNotABoundary(t *testing.T) {
	assertBubbles(t, "O valor é 2.5 reais. Ok?", []string{"O valor é 2.5 reais.", "Ok?"})
}

func TestSplitBubblesNeverCutsAURL(t *testing.T) {
	url := "https://exemplo.com.br/docs/v1.2/guia.html?x=1.5&y=a.b"
	text := "Dá uma olhada. O link é " + url + ". Depois me fala. Valeu!"
	b := SplitBubbles(text)
	n := 0
	for _, x := range b {
		if strings.Contains(x, url) {
			n++
		}
	}
	if n != 1 {
		t.Errorf("the whole URL must appear in exactly one bubble: %q", b)
	}
	if !reflect.DeepEqual(words(strings.Join(b, " ")), words(text)) {
		t.Errorf("words changed: %q", b)
	}

	www := "www.site.com.br/A.B.C"
	b = SplitBubbles("Entra em " + www + ". Ali tem tudo. Beleza?")
	n = 0
	for _, x := range b {
		if strings.Contains(x, www) {
			n++
		}
	}
	if n != 1 {
		t.Errorf("www URL split: %q", b)
	}
}

func TestSplitBubblesCodeBlockIsItsOwnIntactBubble(t *testing.T) {
	block := "```\nnpm i. npm test. Feito.\nconst a = b.c(); x = 1. Y = 2.\n```"
	text := "Rode isto:\n" + block + "\nDepois me conta. Valeu."
	assertBubbles(t, text, []string{"Rode isto:", block, "Depois me conta.", "Valeu."})
}

func TestSplitBubblesCodeBlockIsNeverMerged(t *testing.T) {
	block := "```ts\nconst x = 1. Mais texto. Outro.\n```"
	text := "Um. Dois. Três. Quatro.\n" + block + "\nCinco. Seis. Sete."
	b := SplitBubbles(text)
	if len(b) > 4 {
		t.Errorf("more than 4 bubbles: %q", b)
	}
	if !contains(b, block) {
		t.Errorf("block is not a bubble on its own: %q", b)
	}
	for _, x := range b {
		if x != block && strings.Contains(x, "```") {
			t.Errorf("text bubble contains a fence: %q", x)
		}
	}
}

func TestSplitBubblesNeverSplitsEmojiOrSurrogatePair(t *testing.T) {
	texts := []string{
		"Que legal! 😀 Vamos amanhã. 👍🏽 Combinado? Sim.",
		"Bora!😀 Vai ser top. Leva a família 👨‍👩‍👧‍👦. Até! 🇧🇷",
		"😀😀😀. 🎉 Feliz aniversário! Muitas felicidades. Te amo ❤️. Beijo 😘😘",
	}
	for _, text := range texts {
		b := SplitBubbles(text)
		for _, x := range b {
			if !utf8.ValidString(x) || strings.ContainsRune(x, utf8.RuneError) {
				t.Errorf("broken code point in %q", x)
			}
		}
		if removeSpaces(strings.Join(b, "")) != removeSpaces(text) {
			t.Errorf("code units changed: %q", b)
		}
	}
}

func TestSplitBubblesNumberedListKeepsMarkerWithItem(t *testing.T) {
	endsWithMarker := regexp.MustCompile(`(^|\s)\d+\.$`)
	for _, text := range []string{"Itens:\n1. Arroz\n2. Feijão\n3. Carne", "1. Arroz\n2. Feijão\n  3. Carne"} {
		b := SplitBubbles(text)
		for _, x := range b {
			if endsWithMarker.MatchString(x) {
				t.Errorf("bubble ends at the list marker: %q", x)
			}
		}
		if collapseSpaces(strings.Join(b, " ")) != collapseSpaces(text) {
			t.Errorf("text lost: %q", b)
		}
	}
}

func TestSplitBubblesSentenceEndingInNumberMidLineIsABoundary(t *testing.T) {
	assertBubbles(t, "O jogo é às 20. Leva bola e água. Chega cedo.", []string{"O jogo é às 20.", "Leva bola e água.", "Chega cedo."})
}

func TestSplitBubblesBlankLineSplitsEvenShortTextWithoutPeriod(t *testing.T) {
	assertBubbles(t, "Show, João\n\nDá pra começar agora mesmo\n\nQualquer dúvida me chama aqui",
		[]string{"Show, João", "Dá pra começar agora mesmo", "Qualquer dúvida me chama aqui"})
	assertBubbles(t, "oi\n \t\ntudo bem", []string{"oi", "tudo bem"})
}

func TestSplitBubblesPunctuationInsideParagraphDoesNotSplit(t *testing.T) {
	assertBubbles(t, "Oi. Tudo bem?\n\nMe avisa. Valeu.", []string{"Oi. Tudo bem?", "Me avisa. Valeu."})
	assertBubbles(t, "Primeira linha\nsegunda linha\n\nOutro", []string{"Primeira linha\nsegunda linha", "Outro"})
}

func TestSplitBubblesURLAtParagraphEndStaysWhole(t *testing.T) {
	url := "https://libreta.com.br/professor-de-padel?utm_source=instagram&utm_medium=anuncio&utm_campaign=teste-dez"
	assertBubbles(t, "Cria a conta pelo link\n\n"+url+"\n\nQualquer dúvida me chama",
		[]string{"Cria a conta pelo link", url, "Qualquer dúvida me chama"})
}

func TestSplitBubblesBlankLineInsideCodeBlockDoesNotSplit(t *testing.T) {
	block := "```\nlinha um\n\nlinha dois\n```"
	assertBubbles(t, "Rode isto\n\n"+block+"\n\nDepois me conta", []string{"Rode isto", block, "Depois me conta"})
	assertBubbles(t, "Rode isto:\n"+block+"\nDepois me conta. Valeu.", []string{"Rode isto:", block, "Depois me conta.", "Valeu."})
}

func TestSplitBubblesMoreThanEightParagraphsMergeToEight(t *testing.T) {
	var paragraphs []string
	for i := 1; i <= 10; i++ {
		paragraphs = append(paragraphs, fmt.Sprintf("parágrafo %d", i))
	}
	b := SplitBubbles(strings.Join(paragraphs, "\n\n"))
	if len(b) != 8 {
		t.Fatalf("got %d bubbles: %q", len(b), b)
	}
	merged := false
	for _, x := range b {
		if strings.Contains(x, "\n\n") {
			merged = true
		}
	}
	if !merged {
		t.Error("merged bubbles must keep the blank line")
	}
	if !reflect.DeepEqual(words(strings.Join(b, " ")), words(strings.Join(paragraphs, " "))) {
		t.Errorf("words changed: %q", b)
	}
}

func TestMergeToLimitRanksByUTF16Length(t *testing.T) {
	// By code points the emoji pair is the smallest merge (2+2); by UTF-16 units, as in
	// JavaScript, it is "ab"+"abc" (2+3 against 4+2).
	segs := []segment{{text: "😀😀"}, {text: "ab"}, {text: "abc"}}
	got := segmentTexts(mergeToLimit(segs, 2, " "))
	want := []string{"😀😀", "ab abc"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
