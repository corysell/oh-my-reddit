package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func TestDirectThreadWithoutComments(t *testing.T) {
	m := requestModel(t)
	m.subreddit = "previous"
	m.routeFromArg("https://redd.it/abc")
	m = updateModel(m, tea.WindowSizeMsg{Width: 120, Height: 40})
	mockReddit(t, func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "oauth.reddit.com" {
			t.Fatal("valid JSON should not trigger RSS fallback")
		}
		return testResponse(200, `[{"data":{"children":[{"data":{"title":"Match day","subreddit":"soccer","selftext":"Game starts soon","is_self":true}}]}},{"data":{"children":[]}}]`), nil
	})
	batch, err := m.fetch.fetchComments(m.url)
	if err != nil {
		t.Fatal(err)
	}
	next, timer := m.Update(fetchResult{m.fetch, batch})
	m = next.(model)
	if m.op == nil || m.title != "Match day" || m.subreddit != "soccer" || m.subLabel != "r/soccer" {
		t.Fatal("missing direct-link metadata")
	}
	if timer == nil || !strings.Contains(ansi.Strip(m.View()), "no comments yet") || !strings.Contains(ansi.Strip(m.View()), "Match day") {
		t.Fatal("expected a settled empty feed with continuing polls")
	}
	m = updateModel(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("t")})
	if !m.opOpen || !strings.Contains(ansi.Strip(m.View()), "Game starts soon") {
		t.Fatal("post unavailable")
	}
	m = updateModel(m, tea.KeyMsg{Type: tea.KeyEsc})
	m = updateModel(m, batchMsg{comments: []comment{{id: "t1_first", body: "first reply"}}})
	m.releaseOne()
	if strings.Contains(ansi.Strip(m.View()), "no comments yet") || !strings.Contains(ansi.Strip(m.View()), "first reply") {
		t.Fatal("empty state did not clear")
	}
}

func TestDirectThreadRSSMetadata(t *testing.T) {
	m := requestModel(t)
	m.routeFromArg("https://www.reddit.com/r/example/comments/abc/title/")
	mockReddit(t, func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "oauth.reddit.com" {
			return testResponse(404, ""), nil
		}
		return testResponse(200, "<feed><title>Feed</title><entry><id>t3_abc</id><title>RSS title</title></entry></feed>"), nil
	})
	batch, err := m.fetch.fetchComments(m.url)
	if err != nil {
		t.Fatal(err)
	}
	m = updateModel(m, fetchResult{m.fetch, batch})
	if m.title != "RSS title" || m.subreddit != "example" || m.op != nil {
		t.Fatal("missing RSS metadata")
	}
}

func TestActivityIncludesCappedComments(t *testing.T) {
	m := newModel()
	now := time.Now()
	cs := make([]comment, 100)
	for i := range cs {
		cs[i] = comment{id: fmt.Sprint(i), postedAt: now.Add(-time.Duration(100-i) * time.Millisecond)}
	}
	m.enqueue(cs)
	m.enqueue(cs)
	if len(m.pending) != initialCap || m.velocity() != 100 || len(m.activityTimes) != 100 {
		t.Fatalf("pending=%d velocity=%d timestamps=%d", len(m.pending), m.velocity(), len(m.activityTimes))
	}
	m.activityTimes[0] = now.Add(-time.Hour)
	m.enqueue(nil)
	if len(m.activityTimes) != 99 {
		t.Fatal("old activity retained")
	}
	m.startFeed("/comments/next", "next", "live", true)
	if m.velocity() != 0 {
		t.Fatal("metrics survived a change of thread")
	}
}

func TestEditedCommentsAndCachedPreviews(t *testing.T) {
	m := feedTestModel()
	m.startFeed("/comments/test", "test", "live", true)
	old := time.Now().Add(-time.Minute)
	parent := comment{id: "t1_p", author: "p", body: "before", postedAt: old}
	reply := comment{id: "t1_r", author: "r", body: "reply", parentID: parent.id, postedAt: old}
	waiting := comment{id: "t1_q", author: "q", body: "queued", postedAt: old}
	m.enqueue([]comment{parent, reply, waiting})
	m.releaseOne()
	m.releaseOne()
	for i := range m.comments {
		m.comments[i].shownAt = old
	}
	m.refreshFeed()
	if len(m.feedCache) != 2 {
		t.Fatal("expected settled cached comments")
	}
	parent.body = "after"
	waiting.body = "changed"
	m.enqueue([]comment{parent, waiting})
	content, _, _ := m.feedContent()
	if strings.Contains(content, "before") || strings.Count(content, "after") != 2 {
		t.Fatal("stale body or reply preview")
	}
	if len(m.pending) != 1 || m.pending[0].body != "changed" || !m.comments[0].shownAt.Equal(old) {
		t.Fatal("edit altered queue or replayed animation")
	}
	m.feedQuery = "after"
	if len(m.displayedComments()) != 1 || m.recentBodies(10)[0] != "after" {
		t.Fatal("search or AI still sees old body")
	}
}

func TestNewestCommentsFitCorpus(t *testing.T) {
	bodies := []string{"oldest"}
	for range 60 {
		bodies = append(bodies, strings.Repeat("x", 399)+"⚽")
	}
	bodies = append(bodies, "almost last", "newest")
	got := threadCorpus("sport", "test", strings.Repeat("x", 3999)+"⚽", bodies)
	if !utf8.ValidString(got) || len(got) > 16000 || strings.Contains(got, "- oldest\n") || !strings.HasSuffix(got, "- almost last\n- newest\n") {
		t.Fatalf("bad context, bytes=%d valid=%v", len(got), utf8.ValidString(got))
	}
}

func TestSentimentWindow(t *testing.T) {
	m := requestModel(t)
	m.startFeed("/comments/test", "test", "live", true)
	m.aiEnabled = true
	t.Setenv("OPENAI_API_KEY", "fake")
	mockReddit(t, func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "api.openai.com" {
			t.Fatal("unexpected host")
		}
		return testResponse(200, `{"choices":[{"message":{"content":"result"}}]}`), nil
	})
	m.comments = []comment{{body: "initial"}}
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")})
	m = next.(model)
	m.comments = append(m.comments, comment{body: "during request"})
	m = updateModel(m, cmd())
	m = updateModel(m, answerMsg{"question", "answer"})
	if got := m.commentsSinceLastSummary(); len(got) != 1 || got[0] != "during request" {
		t.Fatalf("wrong window %v", got)
	}
	m = updateModel(m, aiErrMsg{err: fmt.Errorf("failed")})
	if len(m.commentsSinceLastSummary()) != 1 {
		t.Fatal("failed request advanced window")
	}
	m.startFeed("/comments/next", "next", "live", true)
	if len(m.commentsSinceLastSummary()) != 0 {
		t.Fatal("sentiment boundary leaked")
	}
}
