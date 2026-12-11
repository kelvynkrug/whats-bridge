// Package send holds the outbound side of the bridge: the human-like bubble split and
// typing delay, group mention placeholders, the send blocklist and the send gate.
package send

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf16"
)

// All lengths and indices in this file are UTF-16 code units, the unit of JavaScript's
// String.prototype.length, so every threshold behaves exactly like the original
// TypeScript implementation. Text is converted to []uint16 once and all scanning runs
// on that slice.

const (
	// maxBubbles is the cap when the text is split by sentence boundaries.
	maxBubbles = 4
	// maxParagraphBubbles is the cap when the author separated messages with a blank
	// line: the split is explicit, so it allows more bubbles than the automatic one.
	maxParagraphBubbles = 8
	// shortTextThreshold is the length under which a text without strong punctuation is
	// always sent as a single bubble.
	shortTextThreshold = 120
)

// abbreviations end with a period without ending the sentence ("sr. Silva", "etc. e tal").
// Any single letter is also treated as an initial ("j. silva").
var abbreviations = []string{
	"sr", "sra", "srta", "dr", "dra", "prof", "profa", "etc", "ex", "vs", "obs", "aprox",
	"num", "núm", "pag", "pág", "fig", "art", "av", "cia", "ltda", "jr", "tel", "cel", "est",
}

type span struct{ start, end int }

type segment struct {
	text   string
	isCode bool
}

// jsLen returns the length of s in UTF-16 code units, like JavaScript's String.length.
func jsLen(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x10000 && r <= 0x10FFFF {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// isJSSpace reports whether u is in JavaScript's whitespace set (the \s class and the
// characters removed by String.prototype.trim). It differs from unicode.IsSpace: U+FEFF
// is whitespace and U+0085 is not.
func isJSSpace(u rune) bool {
	switch u {
	case 0x09, 0x0A, 0x0B, 0x0C, 0x0D, 0x20, 0xA0, 0x1680, 0x2028, 0x2029, 0x202F, 0x205F, 0x3000, 0xFEFF:
		return true
	}
	return u >= 0x2000 && u <= 0x200A
}

// jsTrim removes leading and trailing whitespace like JavaScript's String.prototype.trim.
func jsTrim(s string) string {
	return strings.TrimFunc(s, isJSSpace)
}

func isSentencePunct(u uint16) bool {
	return u == '.' || u == '!' || u == '?' || u == 0x2026
}

func isCloser(u uint16) bool {
	return u == ')' || u == '"' || u == '\'' || u == 0x201D || u == 0x2019
}

func isSpace16(u uint16) bool { return isJSSpace(rune(u)) }

// codePointAt decodes the code point starting at index i, joining a surrogate pair.
func codePointAt(u []uint16, i int) rune {
	if utf16.IsSurrogate(rune(u[i])) && i+1 < len(u) {
		if r := utf16.DecodeRune(rune(u[i]), rune(u[i+1])); r != unicode.ReplacementChar {
			return r
		}
	}
	return rune(u[i])
}

// startsSentence is the lookahead class [\p{L}\p{N}"'“(] of the sentence boundary.
func startsSentence(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || r == '"' || r == '\'' || r == 0x201C || r == '('
}

func decode16(u []uint16) string { return string(utf16.Decode(u)) }

func hasPrefixFold16(u []uint16, i int, lower string) bool {
	if i+len(lower) > len(u) {
		return false
	}
	for k := 0; k < len(lower); k++ {
		c := u[i+k]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != uint16(lower[k]) {
			return false
		}
	}
	return true
}

// findCodeFences finds the fenced code blocks (```...```, lazy) like /```[\s\S]*?```/g.
func findCodeFences(u []uint16) []span {
	var spans []span
	for i := 0; i+3 <= len(u); {
		if u[i] != '`' || u[i+1] != '`' || u[i+2] != '`' {
			i++
			continue
		}
		closed := -1
		for j := i + 3; j+3 <= len(u); j++ {
			if u[j] == '`' && u[j+1] == '`' && u[j+2] == '`' {
				closed = j
				break
			}
		}
		if closed < 0 {
			// No closing fence after this one, so no later fence can close either.
			break
		}
		spans = append(spans, span{i, closed + 3})
		i = closed + 3
	}
	return spans
}

// findURLs finds URLs like /(https?:\/\/\S+|www\.\S+)/gi, so they are never cut and their
// dots are never taken as sentence boundaries.
func findURLs(u []uint16) []span {
	var spans []span
	for i := 0; i < len(u); {
		body := -1
		switch {
		case hasPrefixFold16(u, i, "https://"):
			body = i + 8
		case hasPrefixFold16(u, i, "http://"):
			body = i + 7
		case hasPrefixFold16(u, i, "www."):
			body = i + 4
		}
		if body >= 0 {
			end := body
			for end < len(u) && !isSpace16(u[end]) {
				end++
			}
			if end > body {
				spans = append(spans, span{i, end})
				i = end
				continue
			}
		}
		i++
	}
	return spans
}

// maskSpans replaces the spans with '#', keeping the exact length so indices remain valid
// in the original text.
func maskSpans(u []uint16, spans []span) []uint16 {
	if len(spans) == 0 {
		return u
	}
	out := make([]uint16, len(u))
	copy(out, u)
	for _, s := range spans {
		for i := s.start; i < s.end; i++ {
			out[i] = '#'
		}
	}
	return out
}

// findParagraphBreaks returns the start index of every /\n[ \t]*\n/g match.
func findParagraphBreaks(u []uint16) []int {
	var breaks []int
	for i := 0; i < len(u); {
		if u[i] != '\n' {
			i++
			continue
		}
		j := i + 1
		for j < len(u) && (u[j] == ' ' || u[j] == '\t') {
			j++
		}
		if j < len(u) && u[j] == '\n' {
			breaks = append(breaks, i)
			i = j + 1
			continue
		}
		i++
	}
	return breaks
}

// hasStrongPunct reports whether the text matches /[.!?…]\s|[.!?…]$/u.
func hasStrongPunct(u []uint16) bool {
	for i, c := range u {
		if isSentencePunct(c) && (i+1 == len(u) || isSpace16(u[i+1])) {
			return true
		}
	}
	return false
}

// findSentenceBoundaries returns the end index of every match of
// /[.!?…]+[)"'”’]*\s+(?=[\p{L}\p{N}"'“(])/gu, skipping abbreviations and numbered list
// markers. Lowercase after the period is accepted on purpose: informal messages are
// often all lowercase and would otherwise never split.
func findSentenceBoundaries(u []uint16) []int {
	var out []int
	n := len(u)
	for i := 0; i < n; {
		if !isSentencePunct(u[i]) {
			i++
			continue
		}
		j := i
		for j < n && isSentencePunct(u[j]) {
			j++
		}
		for j < n && isCloser(u[j]) {
			j++
		}
		k := j
		for k < n && isSpace16(u[k]) {
			k++
		}
		if k > j && k < n && startsSentence(codePointAt(u, k)) {
			before := u[:k]
			if !abbrevBefore(before) && !listMarkerBefore(before) {
				out = append(out, k)
			}
			i = k
			continue
		}
		i++
	}
	return out
}

// abbrevBefore mirrors /(?:^|[\s(])(?:sr|...|\p{L})[.!?…]+[)"'”’]*\s*$/iu.
func abbrevBefore(u []uint16) bool {
	p := len(u)
	for p > 0 && isSpace16(u[p-1]) {
		p--
	}
	for p > 0 && isCloser(u[p-1]) {
		p--
	}
	q := p
	for q > 0 && isSentencePunct(u[q-1]) {
		q--
	}
	if q == p {
		return false
	}
	boundaryOK := func(start int) bool {
		return start == 0 || isSpace16(u[start-1]) || u[start-1] == '('
	}
	for _, a := range abbreviations {
		l := jsLen(a)
		if q-l < 0 || !boundaryOK(q-l) {
			continue
		}
		if strings.EqualFold(decode16(u[q-l:q]), a) {
			return true
		}
	}
	if q == 0 {
		return false
	}
	start := q - 1
	if start > 0 && utf16.IsSurrogate(rune(u[start])) && utf16.IsSurrogate(rune(u[start-1])) {
		start--
	}
	return boundaryOK(start) && unicode.IsLetter(codePointAt(u, start))
}

// listMarkerBefore mirrors /(?:^|\n)[ \t]*\d{1,3}\.\s*$/u: the period of "1. Arroz" at the
// start of a line does not end a sentence.
func listMarkerBefore(u []uint16) bool {
	p := len(u)
	for p > 0 && isSpace16(u[p-1]) {
		p--
	}
	if p == 0 || u[p-1] != '.' {
		return false
	}
	p--
	d := p
	for d > 0 && u[d-1] >= '0' && u[d-1] <= '9' {
		d--
	}
	if digits := p - d; digits < 1 || digits > 3 {
		return false
	}
	for d > 0 && (u[d-1] == ' ' || u[d-1] == '\t') {
		d--
	}
	return d == 0 || u[d-1] == '\n'
}

// sortedCuts returns the cuts sorted and without duplicates.
func sortedCuts(cuts []int) []int {
	sort.Ints(cuts)
	out := cuts[:0]
	for i, c := range cuts {
		if i == 0 || c != cuts[i-1] {
			out = append(out, c)
		}
	}
	return out
}

// segmentsAt cuts the text at the given sorted cuts, trims every piece and drops empty
// ones. A piece that starts at a code block is marked as code.
func segmentsAt(u []uint16, cuts []int, codeSpans []span) []segment {
	codeStarts := make(map[int]bool, len(codeSpans))
	for _, s := range codeSpans {
		codeStarts[s.start] = true
	}
	var segs []segment
	for i := 0; i < len(cuts)-1; i++ {
		content := jsTrim(decode16(u[cuts[i]:cuts[i+1]]))
		if content == "" {
			continue
		}
		segs = append(segs, segment{text: content, isCode: codeStarts[cuts[i]]})
	}
	return segs
}

// mergeToLimit merges plain neighbors (never a code block), smallest pair first, until
// there are at most limit segments.
func mergeToLimit(segs []segment, limit int, joiner string) []segment {
	out := append([]segment(nil), segs...)
	for len(out) > limit {
		mergeAt := -1
		smallest := 0
		for i := 0; i < len(out)-1; i++ {
			a, b := out[i], out[i+1]
			if a.isCode || b.isCode {
				continue
			}
			combined := jsLen(a.text) + jsLen(b.text)
			if mergeAt == -1 || combined < smallest {
				smallest = combined
				mergeAt = i
			}
		}
		if mergeAt == -1 {
			break
		}
		merged := segment{text: out[mergeAt].text + joiner + out[mergeAt+1].text}
		out = append(out[:mergeAt], append([]segment{merged}, out[mergeAt+2:]...)...)
	}
	return out
}

func segmentTexts(segs []segment) []string {
	out := make([]string, len(segs))
	for i, s := range segs {
		out[i] = s.text
	}
	return out
}

// SplitBubbles splits text into chat bubbles without ever cutting a word, URL, code
// block, emoji or numbered list item. A blank line outside code blocks makes every
// paragraph a bubble (up to 8) and punctuation inside a paragraph does not split;
// otherwise the text is split by sentence boundaries into at most 4 bubbles. The result
// is never nil; an empty or blank text yields an empty slice.
func SplitBubbles(text string) []string {
	trimmed := jsTrim(text)
	u := utf16.Encode([]rune(trimmed))
	if len(u) == 0 {
		return []string{}
	}

	codeSpans := findCodeFences(u)
	maskedForCode := maskSpans(u, codeSpans)
	urlSpans := findURLs(maskedForCode)
	fullyMasked := maskSpans(maskedForCode, urlSpans)

	if breaks := findParagraphBreaks(fullyMasked); len(breaks) > 0 {
		cuts := append([]int{0, len(u)}, breaks...)
		for _, s := range codeSpans {
			cuts = append(cuts, s.start, s.end)
		}
		segs := segmentsAt(u, sortedCuts(cuts), codeSpans)
		if len(segs) == 0 {
			return []string{trimmed}
		}
		return segmentTexts(mergeToLimit(segs, maxParagraphBubbles, "\n\n"))
	}

	if len(u) < shortTextThreshold && len(codeSpans) == 0 && !hasStrongPunct(u) {
		return []string{trimmed}
	}

	cuts := []int{0, len(u)}
	for _, s := range codeSpans {
		cuts = append(cuts, s.start, s.end)
	}
	cuts = append(cuts, findSentenceBoundaries(fullyMasked)...)
	segs := segmentsAt(u, sortedCuts(cuts), codeSpans)
	if len(segs) == 0 {
		return []string{trimmed}
	}
	return segmentTexts(mergeToLimit(segs, maxBubbles, " "))
}
