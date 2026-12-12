package main

import (
	"context"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func (m model) Init() tea.Cmd {
	cmds := []tea.Cmd{m.sp.Tick, animTickCmd(m.animGen), checkUpdateCmd()} // fast repaints + the update check
	if m.initCmd != nil {                                                  // nil on the auth screen — detection is user-triggered
		cmds = append(cmds, m.initCmd)
	}
	if m.session.Cookie != "" { // cached session — resolve the username
		cmds = append(cmds, m.usernameCmd())
	}
	return tea.Batch(cmds...)
}

// checkUpdateCmd asks the Go module proxy, in the background, whether a newer
// release exists — reporting updateMsg only when one does. It's silent on any
// error and for dev builds, so it never blocks startup or nags.
func checkUpdateCmd() tea.Cmd {
	return func() tea.Msg {
		cur := buildVersion()
		if cur == "" {
			return nil
		}
		latest, err := latestVersion()
		if err != nil || latest == "" {
			return nil
		}
		if newerVersion(cur, latest) {
			return updateMsg{latest: latest}
		}
		return nil
	}
}

// --- commands --------------------------------------------------------------

func pollEvery(d time.Duration, gen int) tea.Cmd {
	return tea.Tick(d, func(time.Time) tea.Msg { return pollMsg{gen} })
}

func releaseEvery(d time.Duration, gen int) tea.Cmd {
	return tea.Tick(d, func(time.Time) tea.Msg { return releaseMsg{gen} })
}

// The request pointer doubles as an identity token. A canceled request
// can still finish, but its result no longer belongs to the current screen.
type fetchResult struct {
	request *redditRequest
	msg     tea.Msg
}

func (m *model) stopFetch() {
	if m.fetch != nil {
		m.fetch.cancel()
		m.fetch = nil
	}
}

func (m *model) beginFetch() *redditRequest {
	m.stopFetch()
	ctx, cancel := context.WithCancel(context.Background())
	m.fetch = &redditRequest{ctx: ctx, cancel: cancel, session: m.session, cache: m.cache, started: time.Now()}
	return m.fetch
}

func (m *model) pollCmd() tea.Cmd {
	if m.fetch != nil {
		return nil
	}
	r := m.beginFetch()
	url := m.url
	return func() tea.Msg {
		batch, err := r.fetchComments(url)
		if err != nil {
			return fetchResult{r, errMsg{err}}
		}
		return fetchResult{r, batch}
	}
}

func (m *model) fetchThreadsCmd() tea.Cmd {
	r := m.beginFetch()
	sub, sort := m.subreddit, m.listSort
	return func() tea.Msg {
		ts, err := r.fetchThreads(sub, sort)
		if err != nil {
			return fetchResult{r, errMsg{err}}
		}
		return fetchResult{r, threadsMsg(ts)}
	}
}

// AI and image work survives a poll refresh but belongs to just one feed.
type feedResult struct {
	gen int
	msg tea.Msg
}

func (m model) inFeed(cmd tea.Cmd) tea.Cmd {
	gen := m.feedGen
	return func() tea.Msg { return feedResult{gen, cmd()} }
}

// summarizeCmd wraps summarizeSentiment as a tea.Cmd, mapping errors to aiErrMsg.
func summarizeCmd(sub, title, opBody string, bodies []string, through int) tea.Cmd {
	return func() tea.Msg {
		s, err := summarizeSentiment(sub, title, opBody, bodies)
		if err != nil {
			return aiErrMsg{err}
		}
		return summaryMsg{text: s, through: through}
	}
}

// askCmd answers a user's question grounded in the original post + recent
// comments, with the user's prior questions for follow-up context.
func askCmd(sub, title, opBody, question string, bodies, prior []string) tea.Cmd {
	return func() tea.Msg {
		a, err := askThread(sub, title, opBody, question, bodies, prior)
		if err != nil {
			return aiErrMsg{err}
		}
		return answerMsg{question: question, text: a}
	}
}

// detectCookieCmd runs the browser-session lookup off the UI thread (it can take
// a few seconds and may pop a Keychain prompt) and reports every account found.
func detectCookieCmd(gen int) tea.Cmd {
	return func() tea.Msg {
		accounts, checked, reached := detectRedditAccounts()
		return authResultMsg{gen: gen, accounts: accounts, checked: checked, reached: reached}
	}
}

// usernameCmd resolves the active cookie's reddit username for the UI.
func (m model) usernameCmd() tea.Cmd {
	cookie, gen := m.session.Cookie, m.sessionGen
	return func() tea.Msg {
		name, reached := fetchUsernameFor(cookie)
		return usernameMsg{gen: gen, name: name, reached: reached}
	}
}
