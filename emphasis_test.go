package main

import (
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

func TestFormatComment(t *testing.T) {
	const b, nb, i, ni, s, ns = "\x1b[1m", "\x1b[22m", "\x1b[3m", "\x1b[23m", "\x1b[9m", "\x1b[29m"
	for in, want := range map[string]string{
		"the *worst* team":      "the " + i + "worst" + ni + " team",
		"the _worst_ team":      "the " + i + "worst" + ni + " team",
		"**so** bad":            b + "so" + nb + " bad",
		"__so__ bad":            b + "so" + nb + " bad",
		"***both***":            b + i + "both" + nb + ni,
		"**a *b* c**":           b + "a " + i + "b" + ni + " c" + nb,
		"~~gone~~":              s + "gone" + ns,
		"(*wow*), really":       "(" + i + "wow" + ni + "), really",
		`is \*the\* worst`:      "is *the* worst",
		"some_user_name":        "some_user_name",
		"2*3*4":                 "2*3*4",
		"a * b * c":             "a * b * c",
		"* one\n* two":          "* one\n* two",
		"lone *asterisk":        "lone *asterisk",
		"*a\n\nb*":              "*a\n\nb*",
		"`*code*`":              "`*code*`",
		"    *code*":            "    *code*",
		"```\n*code*\n```":      "```\n*code*\n```",
		"https://x.com/_a_":     "https://x.com/_a_",
		"**https://x.com/a**":   b + "https://x.com/a" + nb,
		`shrug ¯\\\_(ツ)_/¯`:     `shrug ¯\_(ツ)_/¯`,
		"~5 yards, ~10 at most": "~5 yards, ~10 at most",
	} {
		if got := formatComment(in, true); got != want {
			t.Errorf("formatComment(%q) = %q, want %q", in, got, want)
		}
		if got := stripEmphasis(in); got != ansi.Strip(want) {
			t.Errorf("stripEmphasis(%q) = %q, want %q", in, got, ansi.Strip(want))
		}
	}
}

// Lipgloss wraps the comment, so a span that crosses a line break has to be
// reopened on the next line.
func TestEmphasisSurvivesWrapping(t *testing.T) {
	out := lipgloss.NewStyle().Width(10).Render(formatComment("**one two three four** five", true))
	lines := strings.Split(out, "\n")
	if len(lines) < 3 || !strings.Contains(lines[1], "\x1b[1m") || strings.Contains(lines[2], "\x1b[1m") {
		t.Errorf("bold not carried across exactly the wrapped span: %q", lines)
	}
}

// One delimiter run can open or close the same style twice. Every style that is
// switched on has to be switched off again.
func TestEmphasisNeverLeaks(t *testing.T) {
	const i, ni = "\x1b[3m", "\x1b[23m"
	for in, want := range map[string]string{
		"*a *b** and the rest":     i + "a b" + ni + " and the rest",
		"**a* b* then *c* and *d*": i + "a b" + ni + " then " + i + "c" + ni + " and " + i + "d" + ni,
	} {
		if got := formatComment(in, true); got != want {
			t.Errorf("formatComment(%q) = %q, want %q", in, got, want)
		}
	}

	rng := rand.New(rand.NewSource(1))
	alphabet := []string{"*", "*", "**", "_", "~~", "a", " ", " ", ".", "`", "\\", "\n"}
	for n := 0; n < 100000; n++ {
		var in strings.Builder
		for j := rng.Intn(16); j > 0; j-- {
			in.WriteString(alphabet[rng.Intn(len(alphabet))])
		}
		out := formatComment(in.String(), true)
		for _, c := range emCodes {
			if strings.Count(out, c.on) != strings.Count(out, c.off) {
				t.Fatalf("unclosed style for %q: %q", in.String(), out)
			}
		}
	}
}

func TestEmphasisAroundLinks(t *testing.T) {
	for in, want := range map[string]string{
		"**[Source](https://x.com/a)**: text": "[Source](https://x.com/a): text",
		"*see https://x.com/a*, ok":           "see https://x.com/a, ok",
		"(**https://x.com/a**).":              "(https://x.com/a).",
		"https://x.com/_a_.":                  "https://x.com/_a_.",
	} {
		if got := stripEmphasis(in); got != want {
			t.Errorf("stripEmphasis(%q) = %q, want %q", in, got, want)
		}
	}
}

// Blanking emoji during the fade-in must not change which markers pair up.
func TestEmphasisDuringFadeIn(t *testing.T) {
	m := model{}
	for _, body := range []string{"**GOAL 🔥** what a hit", "*🔥* wow", "so **🔥🔥**"} {
		c := comment{id: "t1_a", author: "a", body: body, postedAt: time.Now(), shownAt: time.Now()}
		fading := ansi.Strip(m.renderComment(c, 60))
		c.shownAt = time.Time{}
		settled := ansi.Strip(m.renderComment(c, 60))
		if strings.Contains(fading, "*") {
			t.Errorf("%q: raw markers during fade-in: %q", body, fading)
		}
		if lipgloss.Width(fading) != lipgloss.Width(settled) || strings.Contains(fading, "🔥") {
			t.Errorf("%q: fade-in layout differs: %q vs %q", body, fading, settled)
		}
	}
}

func TestEmphasisAfterOneLineBackticks(t *testing.T) {
	for in, want := range map[string]string{
		"```one-liner``` is *bad*\n\nand **this** too": "```one-liner``` is bad\n\nand this too",
		"```go\n*code*\n```\n*after*":                  "```go\n*code*\n```\nafter",
	} {
		if got := stripEmphasis(in); got != want {
			t.Errorf("stripEmphasis(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEmphasisNextToLetters(t *testing.T) {
	for in, want := range map[string]string{
		"**bold**text":              "boldtext",
		"*word*s":                   "words",
		"**5**th":                   "5th",
		"**重要**です":                  "重要です",
		"これは**重要**です":               "これは重要です",
		"2*3*4":                     "2*3*4",
		"f**k this s**t":            "f**k this s**t",
		"def f(*args, **kwargs)":    "def f(*args, **kwargs)",
		"snake_case_name and a_b_c": "snake_case_name and a_b_c",
	} {
		if got := stripEmphasis(in); got != want {
			t.Errorf("stripEmphasis(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEmphasisHiddenEmojiKeepsStyleCodes(t *testing.T) {
	for _, body := range []string{"*\u20e3 q*", "*a *\ufe0f\u20e3 b*", "**🔥**\u20e3"} {
		out := formatComment(body, false)
		if safeTerm(out) != out || strings.ContainsAny(ansi.Strip(out), "\x1b[") {
			t.Errorf("formatComment(%q) left a broken escape: %q", body, out)
		}
	}
}

// A "*" censoring a letter must not close the emphasis around it.
func TestEmphasisAroundCensoredWords(t *testing.T) {
	for in, want := range map[string]string{
		"**holy sh*t what a goal**": "holy sh*t what a goal",
		"what a **sh*t** ref":       "what a sh*t ref",
		"**what a f***ing joke**":   "what a f***ing joke",
		"*this f***ing team*":       "this f***ing team",
		"**2*3 = 6**":               "2*3 = 6",
		"**f*ck** off":              "f*ck off",
		"**5**th and **6**th":       "5th and 6th",
		// Only "*" is allowed against Chinese and Japanese characters.
		"選手_名前_一覧":    "選手_名前_一覧",
		"サッカー**最高**だ": "サッカー最高だ",
		"コーヒー*うまい*":   "コーヒーうまい",
	} {
		if got := stripEmphasis(in); got != want {
			t.Errorf("stripEmphasis(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEmphasisHidesEmojiInCode(t *testing.T) {
	out := formatComment("**GOAL**\n```\nlineup ⚽\n```\n\n    score ⚽", false)
	if strings.Contains(out, "⚽") {
		t.Errorf("emoji in code lines not hidden during fade-in: %q", out)
	}
}

// A span ending mid-word must survive another closing "*" later on.
func TestEmphasisMidWordBeforeLaterAsterisk(t *testing.T) {
	for in, want := range map[string]string{
		"*see the **5**th minute*":         "see the 5th minute",
		"**the *2*nd half**":               "the 2nd half",
		"**5**th season, rated 4* overall": "5th season, rated 4* overall",
		"**holy sh*t what a goal":          "**holy sh*t what a goal",
	} {
		if got := stripEmphasis(in); got != want {
			t.Errorf("stripEmphasis(%q) = %q, want %q", in, got, want)
		}
	}
}
