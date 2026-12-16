package main

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Remote text (post bodies, titles, link URLs, usernames, LLM replies) must
// never put a live control sequence on the user's terminal: OSC 52 rewrites the
// clipboard, OSC 8 spoofs a link target, OSC 0/2 retitles the window and CSI
// can clear or redraw the screen. stripControl at parse time isn't enough on
// its own, because glamour decodes entities such as &#27; into a raw ESC after
// it has run. So these also run at the sink, just before text reaches the
// screen.

// safeTerm keeps SGR colour and style sequences (ESC [ params m), which glamour
// styles its output with, and drops every other escape sequence and control
// character. Newline and tab survive. Use it on renderer output.
func safeTerm(s string) string { return scrubTerm(s, true) }

// plainTerm drops every escape sequence and control character, keeping only
// newline and tab. Use it on remote strings rendered as plain text.
func plainTerm(s string) string { return scrubTerm(s, false) }

func scrubTerm(s string, keepSGR bool) string {
	if termClean(s) {
		return s // the common case: nothing to remove, no allocation
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			// Invalid UTF-8. A raw 0x9b byte is an 8-bit CSI to some terminals.
			i++
		case r == 0x1b:
			n, sgr := escapeLen(s[i:])
			if keepSGR && sgr {
				b.WriteString(s[i : i+n])
			}
			i += n
		case r == '\n' || r == '\t':
			b.WriteRune(r)
			i += size
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			i += size // C0, DEL and C1 (8-bit CSI/OSC/DCS/ST) controls
		default:
			b.WriteString(s[i : i+size])
			i += size
		}
	}
	return b.String()
}

// termClean reports whether s is valid UTF-8 with no control characters other
// than newline and tab.
func termClean(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\n' || c == '\t':
		case c < 0x20 || c == 0x7f:
			return false
		case c == 0xc2 && i+1 < len(s) && s[i+1] >= 0x80 && s[i+1] <= 0x9f:
			return false // U+0080–U+009F, the C1 controls
		}
	}
	return utf8.ValidString(s)
}

// escapeLen measures the escape sequence at the start of s (s[0] is ESC) and
// reports whether it is SGR. Unterminated or malformed sequences are measured
// up to the first byte that can't belong to them, so the remainder is still
// scanned as text.
func escapeLen(s string) (n int, sgr bool) {
	if len(s) < 2 {
		return len(s), false
	}
	switch s[1] {
	case '[': // CSI: parameters 0x30–0x3f, intermediates 0x20–0x2f, final 0x40–0x7e
		j := 2
		plain := true // parameters are only digits, ';' and ':' (no private markers)
		for j < len(s) && s[j] >= 0x30 && s[j] <= 0x3f {
			if (s[j] < '0' || s[j] > '9') && s[j] != ';' && s[j] != ':' {
				plain = false
			}
			j++
		}
		inter := j
		for j < len(s) && s[j] >= 0x20 && s[j] <= 0x2f {
			j++
		}
		if j < len(s) && s[j] >= 0x40 && s[j] <= 0x7e {
			return j + 1, s[j] == 'm' && plain && inter == j
		}
		return j, false
	case ']', 'P', '_', '^', 'X': // OSC, DCS, APC, PM, SOS: a string up to BEL or ST
		for j := 2; j < len(s); j++ {
			switch {
			case s[j] == 0x07:
				return j + 1, false
			case s[j] == 0x1b && j+1 < len(s) && s[j+1] == '\\':
				return j + 2, false
			case s[j] == 0xc2 && j+1 < len(s) && s[j+1] == 0x9c:
				return j + 2, false
			case s[j] == '\n':
				return 2, false // unterminated on this line: drop the introducer only
			}
		}
		return 2, false
	}
	// Other escapes: optional intermediates, then a final byte (ESC c, ESC 7…).
	j := 1
	for j < len(s) && s[j] >= 0x20 && s[j] <= 0x2f {
		j++
	}
	if j < len(s) && s[j] >= 0x30 && s[j] <= 0x7e {
		return j + 1, false
	}
	return 1, false
}

// controlRefRe matches numeric character references (&#27; &#x1b;) that a
// markdown renderer would decode.
var controlRefRe = regexp.MustCompile(`&#(?:[xX][0-9a-fA-F]{1,8}|[0-9]{1,10});`)

// dropControlRefs removes numeric character references to control characters
// from markdown source, so glamour can't decode them into a raw ESC (or any
// other control) in the first place. safeTerm on the output is the backstop.
func dropControlRefs(src string) string {
	if !strings.Contains(src, "&#") {
		return src
	}
	return controlRefRe.ReplaceAllStringFunc(src, func(ref string) string {
		digits, base := ref[2:len(ref)-1], 10
		if digits[0] == 'x' || digits[0] == 'X' {
			digits, base = digits[1:], 16
		}
		n, err := strconv.ParseUint(digits, base, 32)
		if err != nil {
			return ref // out of range; goldmark won't decode it either
		}
		if r := rune(n); r == 0 || (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return ""
		}
		return ref
	})
}

// displayLink returns a link post's URL fit for display: control-free and only
// when it is an absolute http(s) URL. Anything else shows as "".
func displayLink(raw string) string {
	s := plainTerm(strings.TrimSpace(raw))
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	return s
}
