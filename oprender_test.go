package main

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// runCmd runs cmd (and any batch it expands to) and feeds every message back
// through Update, the way the Bubble Tea runtime would.
func runCmd(t *testing.T, m model, cmd tea.Cmd) model {
	t.Helper()
	if cmd == nil {
		return m
	}
	switch msg := cmd().(type) {
	case nil:
		return m
	case tea.BatchMsg:
		for _, c := range msg {
			m = runCmd(t, m, c)
		}
		return m
	default:
		next, more := m.Update(msg)
		return runCmd(t, next.(model), more)
	}
}

// settleOP syncs the open OP modal and lets its off-thread render land.
func settleOP(t *testing.T, m model) model {
	t.Helper()
	return runCmd(t, m, m.syncOPModal())
}

// countRenders swaps the off-thread renderer for a counting wrapper.
func countRenders(t *testing.T) *atomic.Int32 {
	t.Helper()
	var n atomic.Int32
	orig := renderOPMarkdown
	t.Cleanup(func() { renderOPMarkdown = orig })
	renderOPMarkdown = func(src string, width int) string {
		n.Add(1)
		return orig(src, width)
	}
	return &n
}

func feedWithPost(t *testing.T, p *post) model {
	t.Helper()
	m := requestModel(t)
	m = updateModel(m, tea.WindowSizeMsg{Width: 100, Height: 40})
	m.startFeed("https://www.reddit.com/r/x/comments/abc/t/", "t", "r/x", true)
	m.stopFetch()
	return updateModel(m, batchMsg{post: p})
}

// Opening a 40 KB pathological self-post (the audit's "*a" x 20000, ~14s in
// glamour) and the polls that follow must never block Update.
func TestOPModalRenderBudget(t *testing.T) {
	renders := countRenders(t)
	for name, body := range map[string]string{
		"emphasis 40KB": strings.Repeat("*a", 20000),
		"brackets 40KB": strings.Repeat("[", 20000) + strings.Repeat("]", 20000),
		"quotes":        strings.Repeat("> ", 250) + "x",
	} {
		p := &post{title: "t", body: body}
		m := feedWithPost(t, p)
		start := time.Now()
		next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("t")})
		if d := time.Since(start); d > 200*time.Millisecond {
			t.Fatalf("%s: opening the post blocked Update for %v", name, d)
		}
		m = runCmd(t, next.(model), cmd)
		if !strings.Contains(ansi.Strip(m.View()), "plain text") {
			t.Errorf("%s: fallback note missing", name)
		}
		start = time.Now()
		next, cmd = m.Update(batchMsg{post: &post{title: "t", body: body}})
		if d := time.Since(start); d > 200*time.Millisecond || cmd != nil {
			t.Fatalf("%s: poll took %v (cmd=%v)", name, d, cmd != nil)
		}
		_ = next
	}
	if n := renders.Load(); n != 0 {
		t.Fatalf("over-budget posts reached glamour %d times", n)
	}
}

// A normal post renders once off the update goroutine; a poll with the same
// body reuses the cached render, and a changed body or width renders again.
func TestOPModalRenderCached(t *testing.T) {
	renders := countRenders(t)
	body := "## Lineups\n\n| Team | Goals |\n|---|---|\n| France | 2 |\n\nSome **bold** text."
	m := feedWithPost(t, &post{title: "t", body: body})

	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("t")})
	m = next.(model)
	if renders.Load() != 0 || cmd == nil {
		t.Fatal("render ran inside Update instead of a command")
	}
	if v := ansi.Strip(m.View()); !strings.Contains(v, "rendering…") || !strings.Contains(v, "France") {
		t.Fatalf("no plain placeholder while rendering:\n%s", v)
	}
	m = runCmd(t, m, cmd)
	if renders.Load() != 1 {
		t.Fatalf("renders = %d, want 1", renders.Load())
	}
	if v := ansi.Strip(m.View()); strings.Contains(v, "rendering…") || strings.Contains(v, "**bold**") || strings.Contains(v, "|---|") {
		t.Fatalf("markdown not rendered after the command:\n%s", v)
	}

	for range 3 {
		next, cmd = m.Update(batchMsg{post: &post{title: "t", body: body, score: 7, hasScore: true}})
		m = runCmd(t, next.(model), cmd)
	}
	if renders.Load() != 1 {
		t.Fatalf("identical polls re-rendered: renders = %d", renders.Load())
	}

	next, cmd = m.Update(batchMsg{post: &post{title: "t", body: body + "\n\nEDIT: 1-0"}})
	m = runCmd(t, next.(model), cmd)
	next, cmd = m.Update(tea.WindowSizeMsg{Width: 70, Height: 40})
	m = runCmd(t, next.(model), cmd)
	if renders.Load() != 3 {
		t.Fatalf("edit + resize: renders = %d, want 3", renders.Load())
	}
	if !strings.Contains(ansi.Strip(m.View()), "EDIT: 1-0") {
		t.Fatal("edited body not shown")
	}
}

// A render for a body or width that has since changed must not land.
func TestOPModalStaleRenderDropped(t *testing.T) {
	m := feedWithPost(t, &post{title: "t", body: "first *body*"})
	next, first := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("t")})
	m = next.(model)
	next, second := m.Update(batchMsg{post: &post{title: "t", body: "second *body*"}})
	m = next.(model)
	m = runCmd(t, m, first) // late result for the old body
	if v := ansi.Strip(m.View()); !strings.Contains(v, "rendering…") || strings.Contains(v, "first") {
		t.Fatalf("stale render landed:\n%s", v)
	}
	m = runCmd(t, m, second)
	if v := ansi.Strip(m.View()); strings.Contains(v, "rendering…") || !strings.Contains(v, "second body") {
		t.Fatalf("current render missing:\n%s", v)
	}
}

// A render that slips past the budgets is cut off at the deadline and the
// plain view is delivered instead.
func TestRenderOPCmdDeadline(t *testing.T) {
	orig := renderOPMarkdown
	t.Cleanup(func() { renderOPMarkdown = orig })
	origDeadline := opRenderDeadline
	t.Cleanup(func() { opRenderDeadline = origDeadline })
	opRenderDeadline = 50 * time.Millisecond
	release := make(chan struct{})
	defer close(release)
	renderOPMarkdown = func(string, int) string { <-release; return "late" }
	start := time.Now()
	msg := renderOPCmd(opMDKeyFor("slow *body*", 40), "slow *body*", 40)().(opRenderedMsg)
	if d := time.Since(start); d > opRenderDeadline+time.Second || !strings.Contains(msg.out, "slow *body*") {
		t.Fatalf("deadline fallback: %v %q", d, msg.out)
	}
}

func TestMarkdownFits(t *testing.T) {
	nest := ""
	for i := 0; i < 12; i++ {
		nest += strings.Repeat("  ", i) + "- item\n"
	}
	for name, c := range map[string]struct {
		src  string
		fits bool
	}{
		"prose":           {strings.Repeat("Some **bold** words and a [link](https://x.y/z) here.\n\n", 400), true},
		"match table":     {"| Min | Event |\n|---|---|\n" + strings.Repeat("| 12' | **Goal** [clip](https://streamable.com/x) |\n", 400), true},
		"short list":      {strings.Repeat("- 12' Goal, France 1-0 (Mbappe)\n", 300), true},
		"3 levels":        {"> quote\n> > reply\n- a\n  - b\n    - c\n", true},
		"too big":         {strings.Repeat("a ", maxMarkdownBytes/2+1), false},
		"long run":        {strings.Repeat("*a", 4000), false},
		"many runs":       {strings.Repeat(strings.Repeat("x", 1500)+" ", 10), false},
		"deep quote":      {strings.Repeat("> ", 9) + "x", false},
		"deep list":       {strings.Repeat("- ", 9) + "x", false},
		"deep indent":     {nest, false},
		"many list items": {strings.Repeat("- a\n", 9000), false},
	} {
		if got := markdownFits(c.src); got != c.fits {
			t.Errorf("%s: markdownFits = %v, want %v", name, got, c.fits)
		}
	}
	for ln, want := range map[string]int{"x": 0, "> x": 1, ">> x": 2, "- x": 1, "1. x": 1, "    - x": 3, "\t> - 2) x": 5, "-x": 0, "2024 was": 0} {
		if got := nestingDepth(ln); got != want {
			t.Errorf("nestingDepth(%q) = %d, want %d", ln, got, want)
		}
	}
}

// Every input glamour is allowed to see must render well inside the poll
// interval. These are the worst in-budget shapes found while measuring.
func TestRenderMarkdownWorstInBudget(t *testing.T) {
	limit := 3 * time.Second
	if raceEnabled {
		limit = 20 * time.Second
	}
	inputs := map[string]string{
		"runs":  strings.Repeat(strings.Repeat("[", 500)+strings.Repeat("]", 500)+" ", 16),
		"depth": strings.Repeat(strings.Repeat("- ", 8)+"x\n\n", 90),
		"items": strings.Repeat("- a\n", 1990),
		"prose": strings.Repeat("Some **bold** words and a [link](https://x.y/z) here.\n\n", 580),
	}
	for name, in := range inputs {
		if !markdownFits(in) {
			t.Fatalf("%s: fixture is over budget", name)
		}
		start := time.Now()
		out := renderMarkdown(in, 80)
		d := time.Since(start)
		if d > limit {
			t.Errorf("%s (%d bytes): %v", name, len(in), d)
		}
		t.Logf("%s: %d bytes in %v", name, len(in), d.Round(time.Millisecond))
		if strings.TrimSpace(ansi.Strip(out)) == "" {
			t.Errorf("%s: empty output", name)
		}
	}
}
