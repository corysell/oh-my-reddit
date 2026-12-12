package main

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
)

var errThreadURL = errors.New("enter a Reddit thread link or subreddit name")

// Accept browser links, share links and bare thread paths. Never use the
// supplied authority for a request that carries a session.
func threadPath(raw string) string {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "/") && !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Port() != "" || strings.HasPrefix(u.Path, "//") ||
		strings.Contains(u.Path, "\\") || (u.Scheme != "" && u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	path := u.EscapedPath()
	switch {
	case host == "redd.it" || host == "www.redd.it":
		id := strings.Trim(path, "/")
		if id == "" || strings.Contains(id, "/") {
			return ""
		}
		return "/comments/" + id
	case host == "reddit.com", strings.HasSuffix(host, ".reddit.com"), host == "" && u.Scheme == "":
		if len(strings.Trim(path, "/")) > 0 {
			return path
		}
	}
	return ""
}

func allowedRedditURL(u *url.URL) bool {
	return u.Scheme == "https" && u.User == nil &&
		(u.Host == "oauth.reddit.com" || u.Host == "www.reddit.com")
}

// Apply the same destination policy to the initial request and every redirect.
// The shared image, update and AI clients never receive these credentials.
func doReddit(req *http.Request, cookie string) (*http.Response, error) {
	if !allowedRedditURL(req.URL) {
		return nil, errThreadURL
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	client := *httpClient
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if len(via) >= 10 || !allowedRedditURL(next.URL) {
			return http.ErrUseLastResponse
		}
		return nil
	}
	return client.Do(req)
}
