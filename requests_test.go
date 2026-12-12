package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

type mockTransport func(*http.Request) (*http.Response, error)

func (f mockTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func mockReddit(t *testing.T, f mockTransport) {
	t.Helper()
	original := httpClient
	t.Cleanup(func() { httpClient = original })
	httpClient = &http.Client{Transport: f}
}

func testResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func requestModel(t *testing.T) model {
	t.Helper()
	dir := t.TempDir()
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "AppData"} {
		t.Setenv(key, dir)
	}
	if !strings.HasPrefix(sessionPath(), dir+string(os.PathSeparator)) {
		t.Fatal("missing isolated test config")
	}
	return model{session: sessionFile{Cookie: "test=one", Username: "one"}, cache: newResponseCache(), listSort: sortHot}
}

func updateModel(m model, msg tea.Msg) model {
	next, _ := m.Update(msg)
	return next.(model)
}

func TestRedditDestinations(t *testing.T) {
	for _, raw := range []string{"https://old.reddit.com/comments/abc/?q=1", "reddit.com/comments/abc", "https://redd.it/abc", "/comments/abc"} {
		if got := jsonURL(raw); got != apiHost+"/comments/abc.json?sort=new&limit=200&raw_json=1" {
			t.Errorf("%q mapped to %q", raw, got)
		}
	}
	m := requestModel(t)
	for _, raw := range []string{"https://example.org/comments/abc", "https://www.reddit.com:8080/comments/abc", "https://reddit.com/", "https://bad%"} {
		m.routeFromArg(raw)
		if !errors.Is(m.err, errThreadURL) || m.fetch != nil || jsonURL(raw) != "" || rssURL(raw) != "" {
			t.Errorf("accepted %q", raw)
		}
	}
	calls := 0
	mockReddit(t, func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.Host != "www.reddit.com" || req.Header.Get("Cookie") != "test=one" {
			t.Fatal("unexpected destination or missing test session")
		}
		res := testResponse(http.StatusFound, "")
		res.Header.Set("Location", "https://example.org/")
		return res, nil
	})
	for _, raw := range []string{"http://www.reddit.com/", "https://example.org/", "https://www.reddit.com:5000/"} {
		req, _ := http.NewRequest(http.MethodGet, raw, nil)
		if _, err := doReddit(req, m.session.Cookie); !errors.Is(err, errThreadURL) || req.Header.Get("Cookie") != "" {
			t.Errorf("accepted %q", raw)
		}
	}
	req, _ := http.NewRequest(http.MethodGet, "https://www.reddit.com/", nil)
	res, err := doReddit(req, m.session.Cookie)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if calls != 1 || res.StatusCode != http.StatusFound {
		t.Fatal("followed external redirect")
	}
}

func TestPollLifecycle(t *testing.T) {
	m := requestModel(t)
	m.startFeed("/comments/abc", "title", "live", true)
	calls := 0
	mockReddit(t, func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Header.Get("Cookie") != "test=one" {
			t.Fatal("missing session")
		}
		switch req.URL.Host {
		case "oauth.reddit.com":
			return testResponse(404, ""), nil
		case "www.reddit.com":
			return testResponse(200, "<feed><entry><id>t1_a</id><content>reply</content></entry></feed>"), nil
		default:
			t.Fatalf("unexpected host %s", req.URL.Host)
			return nil, nil
		}
	})
	next, cmd := m.Update(pollMsg{m.loopGen})
	m = next.(model)
	active := m.fetch
	if active == nil || cmd == nil {
		t.Fatal("poll did not start")
	}
	if _, duplicate := m.Update(pollMsg{m.loopGen}); duplicate != nil {
		t.Fatal("duplicate poll")
	}
	m = updateModel(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	if m.fetch != active || active.ctx.Err() != nil {
		t.Fatal("refresh duplicated an active poll")
	}
	m.interval = time.Millisecond
	next, timer := m.Update(cmd())
	m = next.(model)
	if calls != 2 || m.fetch != nil || len(m.pending) != 1 || timer == nil {
		t.Fatal("missing RSS result or next timer")
	}
	m = updateModel(m, timer())
	if m.fetch == nil {
		t.Fatal("polling did not resume")
	}
	req := m.fetch
	m = updateModel(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("p")})
	if m.fetch != nil || !m.paused || req.ctx.Err() == nil {
		t.Fatal("pause left poll running")
	}
	if !errors.Is(waitForRetry(req.ctx, time.Hour), context.Canceled) {
		t.Fatal("retry survived cancellation")
	}
	m = updateModel(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("p")})
	if m.fetch == nil || m.paused {
		t.Fatal("resume failed")
	}
	m.stopFetch()
}

func TestStaleResults(t *testing.T) {
	m := requestModel(t)
	m.routeFromArg("soccer")
	staleList := m.fetch
	m = updateModel(m, tea.KeyMsg{Type: tea.KeyRight})
	current := m.fetch
	m = updateModel(m, fetchResult{staleList, threadsMsg{{title: "wrong"}}})
	if staleList.ctx.Err() == nil || m.fetch != current || len(m.threads) != 0 {
		t.Fatal("late list replaced newer sort")
	}
	m = updateModel(m, fetchResult{current, threadsMsg{{title: "current", permalink: "/comments/a"}}})
	m = updateModel(m, tea.KeyMsg{Type: tea.KeyEnter})
	old := m.fetch
	ai := m.inFeed(func() tea.Msg { return answerMsg{"question", "answer"} })
	m = updateModel(m, tea.KeyMsg{Type: tea.KeyEsc})
	m = updateModel(m, tea.KeyMsg{Type: tea.KeyEnter})
	active := m.fetch
	if old == nil || old.ctx.Err() == nil || active == nil {
		t.Fatal("navigation failed to replace request")
	}
	m = updateModel(m, fetchResult{old, batchMsg{post: &post{title: "old"}, comments: []comment{{id: "a"}}}})
	m = updateModel(m, fetchResult{old, errMsg{errAuth}})
	m = updateModel(m, ai())
	if m.screen != screenFeed || m.fetch != active || m.op != nil || len(m.pending)+len(m.comments) != 0 || m.err != nil {
		t.Fatal("late result affected reopened feed")
	}
	m.stopFetch()
}

func TestSessionRenewal(t *testing.T) {
	accounts := []account{{username: "other", header: "test=other"}, {username: "One", header: "test=one"}, {username: "ONE", header: "test=new"}}
	if replacementCookie(accounts, "one", "test=one") != "test=new" {
		t.Fatal("failed to find matching replacement")
	}
	for _, name := range []string{"", "absent"} {
		if replacementCookie(accounts, name, "test=one") != "" {
			t.Fatal("switched accounts")
		}
	}
	m := requestModel(t)
	m.startFeed("/comments/abc", "title", "live", true)
	req := m.beginFetch()
	req.session.Cookie = "test=new"
	m = updateModel(m, usernameMsg{gen: m.sessionGen, reached: true})
	m = updateModel(m, fetchResult{req, batchMsg{}})
	if got := loadSession(); got.Cookie != "test=new" || got.Username != "one" {
		t.Fatal("renewal not committed")
	}
	req = m.beginFetch()
	prior := m.sessionGen
	m.logout()
	req.session.Cookie = "test=late"
	m = updateModel(m, fetchResult{req, batchMsg{}})
	m = updateModel(m, usernameMsg{gen: prior, name: "one", reached: true})
	if m.session.Cookie != "" || m.username != "" || loadSession().Cookie != "" || m.screen != screenAuth {
		t.Fatal("logout was undone")
	}
}

func TestExistingCookieAndAccountSwitch(t *testing.T) {
	m := requestModel(t)
	saveCookie(sessionFile{Cookie: "test=legacy"})
	m.session = loadSession()
	m = updateModel(m, usernameMsg{gen: m.sessionGen, name: "one", reached: true})
	if got := loadSession(); got.Cookie != "test=legacy" || got.Username != "one" {
		t.Fatal("legacy session was not upgraded")
	}
	oldGen := m.sessionGen
	oldCache := m.cache
	m.logout()
	m.setSession(sessionFile{Cookie: "test=two", Username: "two"})
	m.screen = screenInput
	m = updateModel(m, usernameMsg{gen: oldGen, reached: true})
	if m.screen != screenInput || m.username != "two" || m.cache == oldCache {
		t.Fatal("session crossed account boundary")
	}
}

func TestPollErrorRestartsLoop(t *testing.T) {
	m := requestModel(t)
	m.session = sessionFile{}
	m.startFeed("/comments/abc", "title", "live", true)
	m.interval = time.Millisecond
	req := m.beginFetch()
	next, cmd := m.Update(fetchResult{req, errMsg{errNotFound}})
	if cmd == nil || next.(model).err == nil {
		t.Fatal("missing error or retry timer")
	}
	m = updateModel(next.(model), cmd())
	if m.fetch == nil {
		t.Fatal("failed poll stopped the loop")
	}
	m.stopFetch()
}
