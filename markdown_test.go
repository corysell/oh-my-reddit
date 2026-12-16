package main

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

// renderMarkdown is the only path that reaches glamour, and through it
// goldmark (markdown parsing, autolinks) and golang.org/x/text (case and
// unicode normalisation). These cases pin its behaviour so a dependency bump
// that changes rendering, panics, or silently falls back to raw source shows
// up here rather than in a live thread.
func TestRenderMarkdown(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want []string // must appear in the ANSI-stripped output
		gone []string // markdown syntax that must not survive rendering
	}{
		{
			name: "heading and emphasis",
			src:  "# Match Thread\n\nThis is **bold** and *italic* text.",
			want: []string{"Match Thread", "bold", "italic"},
			gone: []string{"**bold**", "*italic*"},
		},
		{
			name: "autolink and inline link",
			src:  "See <https://www.reddit.com/r/golang> or [the docs](https://go.dev/doc/).",
			want: []string{"reddit.com/r/golang", "the docs"},
			gone: []string{"[the docs]("},
		},
		{
			name: "table",
			src:  "| Team | Goals |\n|---|---|\n| France | 2 |\n| Senegal | 1 |",
			want: []string{"Team", "Goals", "France", "Senegal"},
			gone: []string{"|---|"},
		},
		{
			name: "non-ASCII text",
			src:  "Ünïcödé çase: Straße, İstanbul, ÆØÅ, 東京",
			want: []string{"Straße", "İstanbul", "ÆØÅ", "東京"},
		},
		{
			name: "html-looking input stays text",
			src:  "a <script>alert(1)</script> b",
			want: []string{"a", "b"},
		},
	}

	for _, tc := range cases {
		for _, width := range []int{80, 40} {
			out := ansi.Strip(renderMarkdown(tc.src, width))
			if strings.TrimSpace(out) == "" {
				t.Fatalf("%s @%d: empty output", tc.name, width)
			}
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Errorf("%s @%d: missing %q in output:\n%s", tc.name, width, w, out)
				}
			}
			for _, g := range tc.gone {
				if strings.Contains(out, g) {
					t.Errorf("%s @%d: raw markdown %q survived (fallback path?):\n%s", tc.name, width, g, out)
				}
			}
			for _, ln := range strings.Split(out, "\n") {
				// glamour wraps to width; allow its 2-cell document margin.
				if w := ansi.StringWidth(ln); w > width+2 {
					t.Errorf("%s @%d: line width %d exceeds wrap width: %q", tc.name, width, w, ln)
					break
				}
			}
		}
	}
}

// Malformed and adversarial input must render (or fall back) without hanging
// or panicking. GO-2026-5970 was an infinite loop in x/text on invalid input;
// invalid UTF-8 through the renderer is the closest reachable shape. The
// pathological shapes (long unbroken runs, deep nesting) used to take glamour
// seconds each; they now take the plain-text fallback, so they must return
// quickly even under the race detector.
func TestRenderMarkdownMalformedInput(t *testing.T) {
	limit := 2 * time.Second
	if raceEnabled {
		limit = 15 * time.Second // the race detector slows glamour ~5-10x
	}
	inputs := []struct {
		src      string
		fallback bool // must skip glamour (see markdownFits)
	}{
		{"\xff\xfe\xfd invalid utf-8 \xc3\x28", false},
		{strings.Repeat("[", 5000) + strings.Repeat("]", 5000), true},
		{strings.Repeat("<https://", 2000), true},
		{"| a |\n|" + strings.Repeat("-|", 3000), true},
		{strings.Repeat("*a", 20000), true},
		{strings.Repeat("> ", 250) + "x", true},
		{strings.Repeat("- ", 250) + "x", true},
		{"", false},
	}
	for i, in := range inputs {
		if got := !markdownFits(in.src); got != in.fallback {
			t.Errorf("input %d: fallback = %v, want %v", i, got, in.fallback)
		}
		done := make(chan string, 1)
		go func() { done <- renderMarkdown(in.src, 60) }()
		select {
		case out := <-done:
			if in.fallback && strings.Contains(out, "\x1b[") {
				t.Errorf("input %d: expected the plain-text fallback, got styled output", i)
			}
		case <-time.After(limit):
			t.Fatalf("input %d: renderMarkdown did not return within %v", i, limit)
		}
	}
}
