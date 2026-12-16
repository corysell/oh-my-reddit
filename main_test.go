package main

import (
	"os"
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/viewport"
	"github.com/charmbracelet/x/ansi"
)

func TestDotEnvAllowlist(t *testing.T) {
	t.Chdir(t.TempDir())
	const key = "OPENAI_API_KEY"
	const unrelated = "OMR_UNRELATED_TEST_SETTING"
	t.Setenv(unrelated, "")
	if err := os.Unsetenv(unrelated); err != nil {
		t.Fatal(err)
	}
	t.Setenv(key, "")
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
	data := unrelated + "=unexpected\n" + key + "='test=value'\n"
	if err := os.WriteFile(".env", []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	loadDotEnv()
	if os.Getenv(unrelated) != "" || os.Getenv(key) != "test=value" {
		t.Fatal("incorrect .env allowlist or parsing")
	}
	t.Setenv(key, "existing")
	loadDotEnv()
	if os.Getenv(key) != "existing" {
		t.Fatal("overwrote the shell setting")
	}
}

// opScreenModel returns a feed model with the OP reader open at the given size.
// The demo OP (u/the_gaffer) is loaded unless a test overrides m.op.
func opScreenModel(w, h int) model {
	m := newModel()
	m.startFeed("", "Match Thread: it's all kicking off", sampleSubreddit, false)
	m.width, m.height = w, h
	m.vp = viewport.New(w, max(1, h-4))
	m.ready = true
	m.opOpen = true
	m.opVP = viewport.New(0, 0)
	return m
}

func TestOPScreenRenders(t *testing.T) {
	for _, dim := range [][2]int{{120, 40}, {80, 24}, {40, 12}, {30, 10}} {
		m := opScreenModel(dim[0], dim[1])
		if m.op == nil {
			t.Fatalf("demo should have an OP")
		}
		m = settleOP(t, m)
		out := m.View()
		if !strings.Contains(ansi.Strip(out), "the_gaffer") {
			t.Errorf("%v: OP author not visible", dim)
		}
		for _, ln := range strings.Split(out, "\n") {
			if w := ansi.StringWidth(ln); w > dim[0] {
				t.Errorf("%v: line width %d exceeds terminal width", dim, w)
				break
			}
		}
	}
}

// Every frame must open by turning autowrap off, so a row the terminal draws
// wider than we measured clips instead of scrolling the screen (ghost status
// bars). It has to be in the frame itself, not set once at startup, because some
// terminals reset it when the alt screen is entered.
func TestViewDisablesAutowrap(t *testing.T) {
	for _, opOpen := range []bool{false, true} {
		m := opScreenModel(100, 30)
		m.opOpen = opOpen
		m = settleOP(t, m)
		if out := m.View(); !strings.HasPrefix(out, ansi.ResetModeAutoWrap) {
			t.Errorf("opOpen=%v: frame does not start with autowrap off: %q", opOpen, out[:min(len(out), 20)])
		}
	}
}

func TestOPScreenLinkPost(t *testing.T) {
	m := opScreenModel(100, 30)
	m.op = &post{title: "cool link", author: "someone", link: "https://example.com/x", hasScore: true, score: 5}
	m = settleOP(t, m)
	if !strings.Contains(ansi.Strip(m.View()), "example.com") {
		t.Errorf("link not shown for link post")
	}
}

// A markdown table full of emoji must keep the panel border solid (every row the
// exact terminal width) and still show the real glyphs.
func TestOPScreenEmojiBorderSolid(t *testing.T) {
	m := opScreenModel(90, 26)
	m.op = &post{
		title:  "Match Thread: Ivory Coast vs Ecuador",
		author: "jiraiya",
		body: "## Subs\n\n| Player | Notes |\n| --- | --- |\n" +
			"| Rekik | ⚽ 43' |\n| Valery | 🔄 off 72' |\n| Mejbri | 🟨 54' · 🔄 off 83' |\n",
		hasScore: true, score: 132,
	}
	m = settleOP(t, m)
	m.opVP.SetYOffset(0)
	out := m.View()

	col := -1
	for _, ln := range strings.Split(out, "\n") {
		if w := ansi.StringWidth(ln); w != m.width {
			t.Errorf("row width %d != terminal width %d", w, m.width)
		}
		s := ansi.Strip(ln)
		if i := strings.LastIndex(s, "│"); i >= 0 {
			if c := ansi.StringWidth(s[:i]); col == -1 {
				col = c
			} else if c != col {
				t.Errorf("right border drifts: col %d != %d", c, col)
			}
		}
	}
	if !strings.ContainsAny(ansi.Strip(out), "⚽🔄🟨") {
		t.Errorf("emoji missing from the rendered reader")
	}
}
