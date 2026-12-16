package main

import (
	"hash/fnv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// Glamour's ANSI renderer is super-linear on some markdown shapes. Measured on
// glamour v1.0.0 (goldmark alone parses any of these in ~10ms):
//
//   - unbroken runs: the word wrapper rescans each run per character, so cost
//     grows with the square of the run length. "*a" x 20000 (40 KB, Reddit's
//     limit) takes ~14s; the same bytes as 200-char words take ~140ms.
//   - nested containers: each level re-wraps everything inside it. 250 nested
//     "> " (500 bytes) runs past 20s; 20 KB of "- - - - - - x" lines takes 1.3s.
//   - many list items: ~100µs each, so 3400 one-word items take ~340ms.
//
// Ordinary posts (prose, tables, links) render 40 KB in ~60ms. Input outside
// these budgets is shown as plain wrapped text instead, which is instant.
const (
	maxMarkdownBytes = 32 << 10 // above this, plain text; real posts this big are rare
	maxMarkdownDepth = 8        // nested quote/list levels on one line
	maxMarkdownLines = 8000     // Σ (depth+1)² over lines: ~2000 flat list items
	maxMarkdownRuns  = 16 << 20 // Σ len² over unbroken runs: ~4000² total, ~150ms
)

// opRenderDeadline bounds an off-thread render that slips past the budgets
// anyway: the modal gets plain text instead. glamour can't be cancelled, so the
// abandoned render finishes in the background and is discarded.
var opRenderDeadline = 2 * time.Second

// markdownFits reports whether src is inside every budget above.
func markdownFits(src string) bool {
	if len(src) > maxMarkdownBytes {
		return false
	}
	lines, runs := 0, 0
	for _, ln := range strings.Split(src, "\n") {
		d := nestingDepth(ln)
		if d > maxMarkdownDepth {
			return false
		}
		if strings.TrimSpace(ln) != "" {
			lines += (d + 1) * (d + 1)
		}
		for _, w := range strings.Fields(ln) {
			runs += len(w) * len(w)
		}
		if lines > maxMarkdownLines || runs > maxMarkdownRuns {
			return false
		}
	}
	return true
}

// nestingDepth estimates how many block containers a line opens: blockquote
// markers, list markers ("-", "*", "+", "1.", "1)") and indentation (two
// spaces per level, a tab as four spaces).
func nestingDepth(ln string) int {
	depth, indent := 0, 0
	for i := 0; i < len(ln); {
		switch c := ln[i]; {
		case c == ' ':
			indent++
			i++
		case c == '\t':
			indent += 4
			i++
		case c == '>':
			depth++
			i++
		case (c == '-' || c == '*' || c == '+') && i+1 < len(ln) && (ln[i+1] == ' ' || ln[i+1] == '\t'):
			depth++
			i += 2
		case c >= '0' && c <= '9':
			j := i
			for j < len(ln) && j-i < 9 && ln[j] >= '0' && ln[j] <= '9' {
				j++
			}
			if j+1 < len(ln) && (ln[j] == '.' || ln[j] == ')') && (ln[j+1] == ' ' || ln[j+1] == '\t') {
				depth++
				i = j + 2
				continue
			}
			return depth + indent/2
		default:
			return depth + indent/2
		}
	}
	return depth + indent/2
}

// plainMarkdown is the fallback view of a self-text: the source as plain text,
// stripped of any control characters and wrapped to width.
func plainMarkdown(src string, width int) string {
	s := strings.ReplaceAll(plainTerm(src), "\t", "    ")
	return ansi.Wrap(s, max(1, width), "")
}

// --- OP modal render, off the update goroutine ------------------------------

// opMDKey identifies one rendering of the OP self-text: a poll that returns the
// same body at the same width reuses it.
type opMDKey struct {
	body  uint64 // FNV-1a of the self-text
	width int
}

func opMDKeyFor(body string, width int) opMDKey {
	h := fnv.New64a()
	h.Write([]byte(body))
	return opMDKey{body: h.Sum64(), width: width}
}

// opRenderedMsg carries a finished self-text render back to Update.
type opRenderedMsg struct {
	key opMDKey
	out string
}

// renderOPMarkdown is what the off-thread render calls; tests count calls.
var renderOPMarkdown = renderMarkdown

// ensureOPMarkdown makes sure the cached self-text render matches the current
// body and width. A cache hit costs nothing. Input over the glamour budgets is
// laid out as plain text right here (that takes about a millisecond). Anything
// else is rendered off the update goroutine by the returned command, and
// opBody shows the plain text until it arrives.
func (m *model) ensureOPMarkdown(width int) tea.Cmd {
	if m.op == nil || m.op.body == "" {
		return nil
	}
	key := opMDKeyFor(m.op.body, width)
	if m.opMDKey == key || m.opMDWant == key {
		return nil // cached, or already rendering
	}
	if !markdownFits(m.op.body) {
		m.opMD = bodyMutedStyle.Render("(too large to format — shown as plain text)") + "\n\n" +
			plainMarkdown(m.op.body, width)
		m.opMDKey, m.opMDWant = key, opMDKey{}
		return nil
	}
	m.opMDWant = key
	return m.inFeed(renderOPCmd(key, m.op.body, width))
}

// opMarkdown is the self-text as it should show right now: the finished
// render, or plain text under a "rendering…" note while it's in flight.
func (m model) opMarkdown(width int) string {
	if m.opMDKey == opMDKeyFor(m.op.body, width) {
		return m.opMD
	}
	return bodyMutedStyle.Render("rendering…") + "\n\n" + plainMarkdown(m.op.body, width)
}

// renderOPCmd renders the self-text off the update goroutine. If glamour runs
// past opRenderDeadline the plain-text view is delivered instead.
func renderOPCmd(key opMDKey, body string, width int) tea.Cmd {
	render := renderOPMarkdown
	return func() tea.Msg {
		done := make(chan string, 1)
		go func() { done <- render(body, width) }()
		timer := time.NewTimer(opRenderDeadline)
		defer timer.Stop()
		select {
		case out := <-done:
			return opRenderedMsg{key: key, out: out}
		case <-timer.C:
			return opRenderedMsg{key: key, out: plainMarkdown(body, width)}
		}
	}
}
