package main

import (
	"strings"
	"unicode"
)

// Comments are markdown, but running glamour on each one is too slow for a live
// feed and adds block layout. This handles only what people type for emphasis:
// *italic*, **bold**, ~~struck~~ and backslash escapes. It is deliberately
// stricter than CommonMark about opening a span inside a word.

const (
	emBold = iota
	emItalic
	emStrike
)

// Only the attribute's own on/off codes: a full reset would also drop the
// colour and band background that lipgloss wraps around the comment.
var emCodes = [...]struct{ on, off string }{
	emBold:   {"\x1b[1m", "\x1b[22m"},
	emItalic: {"\x1b[3m", "\x1b[23m"},
	emStrike: {"\x1b[9m", "\x1b[29m"},
}

const emMarkers = "*_~\\"

// formatComment returns body with markers replaced by terminal styling. body
// must already be free of control sequences (see plainTerm). While shown is
// false, emoji are blanked (see hideEmoji). That has to happen here: done
// beforehand it changes which markers pair up, and done afterwards it can eat
// part of a style code.
func formatComment(body string, shown bool) string { return emphasize(body, true, shown) }

// stripEmphasis returns body as it reads on screen, without any styling.
func stripEmphasis(body string) string { return emphasize(body, false, true) }

func emphasize(body string, styled, shown bool) string {
	if !strings.ContainsAny(body, emMarkers) {
		return hideEmoji(body, shown)
	}
	var out, para []string
	flush := func() {
		if len(para) > 0 {
			out = append(out, emphasizeParagraph(strings.Join(para, "\n"), styled, shown))
			para = para[:0]
		}
	}
	fenced := false
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		// An opening fence has no further backticks; "```x```" is inline code.
		fence := strings.HasPrefix(trimmed, "```") &&
			(fenced || !strings.Contains(strings.TrimLeft(trimmed, "`"), "`"))
		// Code and blank lines pass through, and emphasis never spans them.
		if fence || fenced || trimmed == "" || strings.HasPrefix(line, "    ") {
			flush()
			out = append(out, hideEmoji(line, shown))
			fenced = fenced != fence
			continue
		}
		para = append(para, line)
	}
	flush()
	return strings.Join(out, "\n")
}

type emToken struct {
	text   string // literal text, or the unused part of a delimiter run
	delim  rune   // '*', '_' or '~' for a delimiter run, else 0
	opens  bool   // the run may start a span
	weak   bool   // a "*" between letters, which may be censoring ("sh*t")
	closes bool   // the run may end a span
	// One run can open or close a style more than once ("*a *b**"), so these
	// count the spans rather than flag them.
	on  [len(emCodes)]int // spans starting after this token
	off [len(emCodes)]int // spans ending before it
}

func emphasizeParagraph(s string, styled, shown bool) string {
	toks := emTokens([]rune(s))
	matchEmphasis(toks)

	var b strings.Builder
	var depth [len(emCodes)]int // spans can nest inside the same style
	for _, t := range toks {
		for i, c := range emCodes {
			if t.off[i] > 0 {
				if depth[i] -= t.off[i]; depth[i] == 0 && styled {
					b.WriteString(c.off)
				}
			}
		}
		b.WriteString(hideEmoji(t.text, shown))
		for i, c := range emCodes {
			if t.on[i] > 0 {
				if depth[i] == 0 && styled {
					b.WriteString(c.on)
				}
				depth[i] += t.on[i]
			}
		}
	}
	return b.String()
}

// emTokens splits a paragraph into literal text and delimiter runs.
func emTokens(r []rune) []emToken {
	var toks []emToken
	var lit strings.Builder
	flush := func() {
		if lit.Len() > 0 {
			toks = append(toks, emToken{text: lit.String()})
			lit.Reset()
		}
	}
	at := func(i int) rune {
		if i < 0 || i >= len(r) {
			return ' '
		}
		return r[i]
	}
	run := func(i int) int {
		n := 1
		for at(i+n) == r[i] {
			n++
		}
		return n
	}
	isWord := func(c rune) bool { return unicode.IsLetter(c) || unicode.IsDigit(c) }
	// Chinese and Japanese are written without spaces, so for "*" their
	// characters don't count as a word it would be inside. "ー" is the long
	// vowel mark, which Unicode doesn't class as Katakana.
	unspaced := func(c rune) bool {
		return c == 'ー' || unicode.In(c, unicode.Han, unicode.Hiragana, unicode.Katakana)
	}

	for i := 0; i < len(r); {
		switch c := r[i]; {
		case c == '\\' && at(i+1) < 0x80 && (unicode.IsPunct(at(i+1)) || unicode.IsSymbol(at(i+1))):
			lit.WriteRune(r[i+1])
			i += 2
		case c == '`':
			// A code span is literal. An unmatched run of backticks is plain text.
			n := run(i)
			end := i + n
			for j := i + n; j < len(r); j++ {
				if r[j] == '`' {
					m := run(j)
					if m == n {
						end = j + m
						break
					}
					j += m - 1
				}
			}
			lit.WriteString(string(r[i:end]))
			i = end
		case (c == 'h' && strings.HasPrefix(string(r[i:min(i+8, len(r))]), "https://")) ||
			(c == 'h' && strings.HasPrefix(string(r[i:min(i+7, len(r))]), "http://")):
			// URLs keep their underscores and asterisks.
			j := i
			for j < len(r) && !unicode.IsSpace(r[j]) {
				j++
			}
			// Trailing markers may be closing a span around the link, with
			// punctuation after them. What's trimmed is scanned again as text.
			for j > i && strings.ContainsRune("*~.,:;!?)\"'", r[j-1]) {
				j--
			}
			lit.WriteString(string(r[i:j]))
			i = j
		case c == '*' || c == '_' || c == '~':
			n := run(i)
			prev, next := at(i-1), at(i+n)
			t := emToken{text: string(r[i : i+n]), delim: c}
			if (c == '~' && n == 2) || (c != '~' && n <= 3) {
				// "*" may close against a word ("**5**th") but not open inside
				// one, which keeps "2*3*4" intact.
				before, after := isWord(prev), isWord(next)
				if c == '*' {
					before = before && !unspaced(prev)
					after = after && !unspaced(next)
				}
				t.opens = !unicode.IsSpace(next) && !before
				t.closes = !unicode.IsSpace(prev) && (c == '*' || !after)
				t.weak = c == '*' && before && after
			}
			flush()
			toks = append(toks, t)
			i += n
		default:
			lit.WriteRune(c)
			i++
		}
	}
	flush()
	return toks
}

// matchEmphasis pairs each closing run with the nearest earlier opener of the
// same character, consuming markers from both and recording the style.
func matchEmphasis(toks []emToken) {
	// A "*" between letters may close a span ("**5**th") or be censoring, as in
	// "**holy sh*t**". It closes only an opener of its own length, and only when
	// no plain closer of that length follows. next[i] is the length of the
	// following "*" run if that run can only close, else 0.
	next := make([]int, len(toks))
	for i, n := len(toks)-1, 0; i >= 0; i-- {
		next[i] = n
		if t := &toks[i]; t.delim == '*' && !t.weak && (t.opens || t.closes) {
			n = 0
			if t.closes && !t.opens {
				n = len(t.text)
			}
		}
	}

	var open []int
	for i := range toks {
		t := &toks[i]
		if t.delim == 0 {
			continue
		}
		for t.closes && t.text != "" {
			k := len(open) - 1
			for k >= 0 && toks[open[k]].delim != t.delim {
				k--
			}
			if k < 0 {
				break
			}
			o := &toks[open[k]]
			if t.weak && (len(o.text) != len(t.text) || next[i] == len(o.text)) {
				break
			}
			n, style := 1, emItalic
			switch {
			case t.delim == '~':
				n, style = 2, emStrike
			case len(o.text) >= 2 && len(t.text) >= 2:
				n, style = 2, emBold
			}
			o.text, t.text = o.text[n:], t.text[n:]
			o.on[style]++
			t.off[style]++
			// Openers inside the matched span can no longer pair across it.
			if o.text == "" {
				open = open[:k]
			} else {
				open = open[:k+1]
			}
		}
		if t.opens && t.text != "" {
			open = append(open, i)
		}
	}
}
