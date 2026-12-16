package main

import (
	"net/http"
	"regexp"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// nonSGR matches anything that could drive the terminal other than an SGR
// colour code: a non-CSI escape, a CSI with any final byte but 'm' (or private
// parameters), a stray BEL, or an 8-bit C1 control.
var nonSGR = regexp.MustCompile(`\x1b[^\[]|\x1b$|\x1b\[[0-9;:]*[^0-9;:m]|\x07|[\x{80}-\x{9f}]`)

// The frame itself opens with autowrap off (ESC [ ? 7 l, see View). Drop that
// one known prefix before scanning a whole frame.
func frameBody(v string) string { return strings.TrimPrefix(v, ansi.ResetModeAutoWrap) }

// Self-text payloads an author can post. Reddit returns a typed &#27; as
// &amp;#27;, which survives one unescape and stripControl, then goldmark used
// to decode it into a raw ESC.
var injectedSelftexts = map[string]string{
	"osc52 clipboard":   "hi &amp;#27;]52;c;cHduZWQ=&amp;#7; there",
	"osc52 hex":         "x &amp;#x1b;]52;c;cHduZWQ=&amp;#x07; y",
	"osc8 hyperlink":    "click &amp;#27;]8;;https://evil.example&amp;#27;\\here&amp;#27;]8;;&amp;#27;\\ now",
	"osc8 bel":          "x &amp;#27;]8;;https://evil.example&amp;#7;here&amp;#27;]8;;&amp;#7; y",
	"osc0 title":        "&amp;#27;]0;pwned&amp;#7; text",
	"csi clear screen":  "&amp;#27;[2J&amp;#27;[H fake prompt",
	"csi split bracket": "x &amp;#27;&#91;2J y",
	"c1 csi":            "&amp;#155;31m red &amp;#x9b;2J",
	"decimal padded":    "&amp;#0027;]52;c;eA==&amp;#007;",
}

func selfPost(body string) *post {
	return parsePost([]byte(`{"data":{"children":[{"data":{"title":"t","author":"a","is_self":true,"selftext":` +
		jsonString(body) + `}}]}}`))
}

func jsonString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func TestRenderMarkdownNoInjectedEscapes(t *testing.T) {
	for name, in := range injectedSelftexts {
		p := selfPost(in)
		if p == nil {
			t.Fatalf("%s: fixture did not parse", name)
		}
		if out := renderMarkdown(p.body, 80); nonSGR.MatchString(out) {
			t.Errorf("%s: non-SGR escape survived: %q", name, out)
		}
	}
	// Literal control references typed straight into markdown, too.
	for _, in := range []string{"&#27;]52;c;eA==&#7;", "&#x1b;]8;;https://e.x&#7;a&#27;]8;;&#7;", "&#27;]0;t&#7;", "&#155;31m"} {
		if out := renderMarkdown(in, 80); nonSGR.MatchString(out) {
			t.Errorf("non-SGR escape survived for %q: %q", in, out)
		}
	}
}

// End to end: the crafted self-post goes through parsePost, a poll batch and
// the 't' key, and the frame on screen carries nothing but SGR codes.
func TestOPModalViewNoInjectedEscapes(t *testing.T) {
	for name, in := range injectedSelftexts {
		m := requestModel(t)
		m = updateModel(m, tea.WindowSizeMsg{Width: 100, Height: 40})
		m.startFeed("https://www.reddit.com/r/x/comments/abc/t/", "t", "r/x", true)
		m.stopFetch()
		m = updateModel(m, batchMsg{post: selfPost(in)})
		m = openOP(t, m)
		v := frameBody(m.View())
		if nonSGR.MatchString(v) {
			t.Errorf("%s: View has a non-SGR escape: %q", name, nonSGR.FindString(v))
		}
		for _, bad := range []string{"\x1b]52", "\x1b]8;;", "\x1b]0;", "\x1b[2J"} {
			if strings.Contains(v, bad) {
				t.Errorf("%s: View contains %q", name, bad)
			}
		}
	}
}

// Sanitising must not cost glamour its colours.
func TestRenderMarkdownKeepsColour(t *testing.T) {
	out := renderMarkdown("# Match Thread\n\nThis is **bold** and *italic*, see [docs](https://go.dev/).", 80)
	if !strings.Contains(out, "\x1b[") || !regexp.MustCompile(`\x1b\[[0-9;]*m`).MatchString(out) {
		t.Fatalf("no SGR left in rendered markdown: %q", out)
	}
	if nonSGR.MatchString(out) {
		t.Fatalf("plain markdown produced a non-SGR escape: %q", out)
	}
	if s := ansi.Strip(out); !strings.Contains(s, "Match Thread") || strings.Contains(s, "**bold**") {
		t.Fatalf("markdown not rendered: %q", s)
	}
}

func TestSafeTerm(t *testing.T) {
	cases := []struct{ in, safe, plain string }{
		{"plain\ttext\n", "plain\ttext\n", "plain\ttext\n"},
		{"\x1b[1;38;5;203mred\x1b[0m", "\x1b[1;38;5;203mred\x1b[0m", "red"},
		{"a\x1b]52;c;eA==\x07b", "ab", "ab"},
		{"a\x1b]8;;https://e.x\x1b\\l\x1b]8;;\x1b\\b", "alb", "alb"},
		{"a\x1b[2Jb\x1b[?25lc\x1b[>4;1md", "abcd", "abcd"},
		{"a\x1bcb\x1b7c", "abc", "abc"},
		{"a\u009b31mb\u009d0;t\u009cc", "a31mb0;tc", "a31mb0;tc"},
		{"a\x1b", "a", "a"},
		{"a\x1b]0;unterminated\nb", "a0;unterminated\nb", "a0;unterminated\nb"},
		{"bad\xff\x9b2Jutf8", "bad2Jutf8", "bad2Jutf8"},
		{"emoji 🔥 ok", "emoji 🔥 ok", "emoji 🔥 ok"},
	}
	for _, c := range cases {
		if got := safeTerm(c.in); got != c.safe {
			t.Errorf("safeTerm(%q) = %q, want %q", c.in, got, c.safe)
		}
		if got := plainTerm(c.in); got != c.plain {
			t.Errorf("plainTerm(%q) = %q, want %q", c.in, got, c.plain)
		}
	}
}

func TestDropControlRefs(t *testing.T) {
	for in, want := range map[string]string{
		"a&#27;b&#x1B;c&#0007;d": "abcd",
		"&#155;&#x9f;&#127;":     "",
		"&#10;&#9;&#38;&#x41;":   "&#10;&#9;&#38;&#x41;",
		"&#99999999999;":         "&#99999999999;",
		"no refs":                "no refs",
	} {
		if got := dropControlRefs(in); got != want {
			t.Errorf("dropControlRefs(%q) = %q, want %q", in, got, want)
		}
	}
}

// A link post's URL is remote: control characters must not reach the screen,
// and only absolute http(s) destinations are shown.
func TestPostLinkSanitised(t *testing.T) {
	p := parsePost([]byte(`{"data":{"children":[{"data":{"title":"t","is_self":false,"url":"https://x.example/\u001b]0;pwned\u0007a.png"}}]}}`))
	if p == nil || strings.ContainsAny(p.link, "\x1b\x07") || !strings.HasPrefix(p.link, "https://x.example/") {
		t.Fatalf("link not sanitised: %+v", p)
	}
	requestModel(t)
	m := opScreenModel(100, 30)
	m.op = p
	if body := m.opBody(80); strings.Contains(body, "\x1b]") {
		t.Fatalf("opBody keeps an OSC from the link: %q", body)
	}
	for raw, want := range map[string]string{
		"javascript:alert(1)":           "",
		"file:///etc/passwd":            "",
		"-x":                            "",
		"/r/golang/comments/abc/t/":     "https://www.reddit.com/r/golang/comments/abc/t/",
		" https://i.redd.it/a.png ":     "https://i.redd.it/a.png",
		"https://e.x/\u009b2J\u0007ok":  "https://e.x/2Jok",
		"//evil.example/protocol-relat": "",
	} {
		if got := postLink(raw); got != want {
			t.Errorf("postLink(%q) = %q, want %q", raw, got, want)
		}
	}
}

// LLM output is shaped by thread text, so a prompt-injected reply must not
// carry control sequences into the feed card (or the OpenAI error line).
func TestAIOutputSanitised(t *testing.T) {
	requestModel(t)
	t.Setenv("OPENAI_API_KEY", "test-key")
	mockReddit(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api.openai.com" {
			t.Fatalf("unexpected host %s", r.URL.Host)
		}
		return testResponse(200, `{"choices":[{"message":{"role":"assistant","content":"ok \u001b]52;c;cHduZWQ=\u0007 done\n\u001b[2Jline"}}]}`), nil
	})
	out, err := chatComplete("s", "u", 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(out, "\x1b\x07") || !strings.Contains(out, "ok ") || !strings.Contains(out, "\n") {
		t.Fatalf("chatComplete = %q", out)
	}
	m := newModel()
	m.width, m.height = 100, 40
	m.screen = screenFeed
	card := m.renderSummary(comment{id: "ai-1", isSummary: true, aiHeader: "asked: \x1b]0;t\x07q", body: "x\x1b]52;c;eA==\x07y"}, 80)
	if nonSGR.MatchString(card) {
		t.Fatalf("AI card has a non-SGR escape: %q", card)
	}

	mockReddit(t, func(*http.Request) (*http.Response, error) {
		return testResponse(400, `{"error":{"message":"bad \u001b]52;c;eA==\u0007 key"}}`), nil
	})
	if _, err := chatComplete("s", "u", 10, 0); err == nil || strings.ContainsAny(err.Error(), "\x1b\x07") {
		t.Fatalf("OpenAI error not sanitised: %v", err)
	}
}

// Every screen that draws remote strings outside glamour (titles, authors,
// subreddit names, recents, errors) shows them as plain text.
func TestRemoteStringsRenderPlain(t *testing.T) {
	const evil = "x\x1b]52;c;eA==\x07\x1b[2J\u009b31my"
	requestModel(t) // isolate the config dir that newModel reads recents from
	m := opScreenModel(100, 30)
	m.op = &post{title: evil, author: evil, body: "body", hasScore: true}
	m.username = evil
	m.subLabel = evil
	m.title = evil
	m.comments = []comment{{id: "t1_a", author: evil, body: evil, parentID: "t1_b"}}
	m.byName["t1_b"] = comment{id: "t1_b", author: evil, body: evil}
	m = settleOP(t, m)
	frames := map[string]string{"op": m.View()}
	m.opOpen = false
	m.refreshFeed()
	frames["feed"] = m.View()

	l := newModel()
	l.width, l.height = 100, 30
	l.screen = screenList
	l.subreddit = evil
	l.username = evil
	l.threads = []thread{{id: "a", title: evil, author: evil}}
	l.recomputeResults()
	frames["list"] = l.View()
	l.threads, l.err = nil, errString(evil)
	frames["list error"] = l.View()

	in := newModel()
	in.width, in.height = 100, 30
	in.screen = screenInput
	in.username = evil
	in.recentSubs = []string{evil}
	in.recentThreads = []recentThread{{Sub: evil, Title: evil, URL: "/comments/a"}}
	in.updateLatest = evil
	in.err = errString(evil)
	frames["input"] = in.View()

	au := newModel()
	au.width, au.height = 100, 30
	au.screen = screenAuth
	au.authMode = authPicking
	au.authAccounts = []account{{username: evil, source: evil}}
	frames["auth"] = au.View()

	for name, v := range frames {
		if nonSGR.MatchString(frameBody(v)) {
			t.Errorf("%s: frame has a non-SGR escape: %q", name, nonSGR.FindString(frameBody(v)))
		}
	}
}

type errString string

func (e errString) Error() string { return string(e) }

// openOP presses 't' on the feed and returns the model with the post open.
func openOP(t *testing.T, m model) model {
	t.Helper()
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("t")})
	m = runCmd(t, next.(model), cmd)
	if !m.opOpen {
		t.Fatal("OP modal did not open")
	}
	return m
}
