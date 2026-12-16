package main

import (
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
)

// stubSession replaces the browser renewal and api/me.json check, so these
// tests never read a real cookie store. It returns the renewal call count.
func stubSession(t *testing.T, renewTo, meName string, meReached bool) *int {
	t.Helper()
	calls := 0
	origRenew, origCheck := renewSession, sessionCheck
	t.Cleanup(func() { renewSession, sessionCheck = origRenew, origCheck })
	renewSession = func(string, string) string { calls++; return renewTo }
	sessionCheck = func(string) (string, bool) { return meName, meReached }
	return &calls
}

func sessionFileExists(t *testing.T) bool {
	t.Helper()
	_, err := os.Stat(sessionPath())
	return err == nil
}

// A private, quarantined or banned subreddit answers 403 with a JSON reason.
// That must show an inline message and keep the session (and session.json).
func TestSubreddit403KeepsSession(t *testing.T) {
	for reason, want := range map[string]string{
		"private":     "r/someprivatesub is private",
		"quarantined": "r/someprivatesub is quarantined",
		"banned":      "r/someprivatesub has been banned",
		"gold_only":   "premium",
	} {
		m := requestModel(t)
		saveCookie(m.session)
		renewals := stubSession(t, "", "", true)
		calls := 0
		mockReddit(t, func(r *http.Request) (*http.Response, error) {
			calls++
			if !strings.HasPrefix(r.URL.Path, "/r/someprivatesub/") {
				t.Fatalf("unexpected request %s", r.URL)
			}
			return testResponse(http.StatusForbidden, `{"reason": "`+reason+`", "message": "Forbidden", "error": 403}`), nil
		})
		cmd := m.routeFromArg("someprivatesub")
		next, follow := m.Update(cmd())
		m = next.(model)
		if m.screen != screenList || m.authExpired || m.session.Cookie == "" {
			t.Fatalf("%s: screen=%v authExpired=%v cookie=%q", reason, m.screen, m.authExpired, m.session.Cookie)
		}
		if !sessionFileExists(t) {
			t.Fatalf("%s: session.json was deleted", reason)
		}
		if *renewals != 0 || calls != 1 || follow != nil {
			t.Fatalf("%s: renewals=%d requests=%d follow-up=%v (want no renewal, no RSS fallback, no re-check)", reason, *renewals, calls, follow != nil)
		}
		var fe *forbiddenError
		if !errors.As(m.err, &fe) || !strings.Contains(m.err.Error(), want) {
			t.Fatalf("%s: err = %v, want %q", reason, m.err, want)
		}
		if v := m.View(); !strings.Contains(v, want) {
			t.Fatalf("%s: message not on screen", reason)
		}
	}
}

// A thread inside a private subreddit gets the same treatment from the poll.
func TestThread403KeepsSession(t *testing.T) {
	m := requestModel(t)
	saveCookie(m.session)
	stubSession(t, "", "", true)
	mockReddit(t, func(r *http.Request) (*http.Response, error) {
		return testResponse(http.StatusForbidden, `{"reason":"private","message":"Forbidden","error":403}`), nil
	})
	m.startFeed("https://www.reddit.com/r/secret/comments/abc/t/", "t", "r/secret", true)
	cmd := m.pollCmd()
	m = updateModel(m, cmd())
	if m.screen != screenFeed || !sessionFileExists(t) || m.err == nil || !strings.Contains(m.err.Error(), "r/secret is private") {
		t.Fatalf("screen=%v session=%v err=%v", m.screen, sessionFileExists(t), m.err)
	}
	m.stopFetch()
}

// A bare 403 (no reason) only counts as an expired session when api/me.json
// says we're logged out. While the session is still good it stays.
func TestBare403ChecksSession(t *testing.T) {
	m := requestModel(t)
	saveCookie(m.session)
	renewals := stubSession(t, "", "one", true)
	mockReddit(t, func(*http.Request) (*http.Response, error) {
		return testResponse(http.StatusForbidden, `<html>blocked</html>`), nil
	})
	r := m.beginFetch()
	_, err := r.fetchBytes(threadsJSONURL("x", sortHot))
	var fe *forbiddenError
	if !errors.As(err, &fe) || errors.Is(err, errAuth) || *renewals != 0 {
		t.Fatalf("live session: err=%v renewals=%d", err, *renewals)
	}
	m.stopFetch()

	stubSession(t, "", "", false) // can't reach me.json: don't log out on a guess
	r = m.beginFetch()
	if _, err := r.fetchBytes(threadsJSONURL("x", sortHot)); errors.Is(err, errAuth) {
		t.Fatal("unreachable session check logged the user out")
	}
	m.stopFetch()

	renewals = stubSession(t, "", "", true) // me.json: logged out
	r = m.beginFetch()
	if _, err := r.fetchBytes(threadsJSONURL("x", sortHot)); !errors.Is(err, errAuth) || *renewals != 1 {
		t.Fatalf("logged-out 403: err=%v renewals=%d", err, *renewals)
	}
	m.stopFetch()
}

// A genuine auth failure (401) still tries a silent browser renewal, and with
// none available prompts re-auth.
func TestAuthFailureStillRenews(t *testing.T) {
	m := requestModel(t)
	saveCookie(m.session)
	renewals := stubSession(t, "", "", true)
	mockReddit(t, func(*http.Request) (*http.Response, error) {
		return testResponse(http.StatusUnauthorized, `{"message": "Unauthorized", "error": 401}`), nil
	})
	cmd := m.routeFromArg("golang")
	m = updateModel(m, cmd())
	if *renewals == 0 || m.screen != screenAuth || !m.authExpired || sessionFileExists(t) {
		t.Fatalf("renewals=%d screen=%v authExpired=%v session=%v", *renewals, m.screen, m.authExpired, sessionFileExists(t))
	}

	// With a fresh browser session the request is retried with it.
	m = requestModel(t)
	renewals = stubSession(t, "test=fresh", "", true)
	var cookies []string
	mockReddit(t, func(r *http.Request) (*http.Response, error) {
		cookies = append(cookies, r.Header.Get("Cookie"))
		if r.Header.Get("Cookie") == "test=fresh" {
			return testResponse(http.StatusOK, `{"data":{"children":[{"data":{"id":"a","title":"ok","permalink":"/r/golang/comments/a/ok/"}}]}}`), nil
		}
		return testResponse(http.StatusUnauthorized, ``), nil
	})
	cmd = m.routeFromArg("golang")
	m = updateModel(m, cmd())
	if *renewals != 1 || len(m.threads) != 1 || m.session.Cookie != "test=fresh" || strings.Join(cookies, ",") != "test=one,test=fresh" {
		t.Fatalf("renewals=%d threads=%d cookie=%q requests=%v", *renewals, len(m.threads), m.session.Cookie, cookies)
	}
}

func TestForbiddenReason(t *testing.T) {
	for body, want := range map[string]string{
		`{"reason":"private","message":"Forbidden","error":403}`: "private",
		`{"reason": "quarantined", "quarantine_message": "x"}`:   "quarantined",
		`{"message":"Forbidden","error":403}`:                    "",
		`{"reason":"\u001b]0;x"}`:                                "",
		`<html>blocked</html>`:                                   "",
		``:                                                       "",
	} {
		if got := forbiddenReason([]byte(body)); got != want {
			t.Errorf("forbiddenReason(%s) = %q, want %q", body, got, want)
		}
	}
	if got := subredditOf(threadsJSONURL("Golang", sortTop)); got != "Golang" {
		t.Errorf("subredditOf = %q", got)
	}
	if got := subredditOf(apiHost + "/comments/abc.json"); got != "" {
		t.Errorf("subredditOf(no sub) = %q", got)
	}
}
