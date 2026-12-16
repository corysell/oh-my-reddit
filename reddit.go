package main

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rivo/uniseg"
)

// A realistic browser User-Agent gets served where bot-looking ones get 403.
const browserUA = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) " +
	"AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0 Safari/537.36"

var httpClient = &http.Client{Timeout: 15 * time.Second}

var (
	tagRe        = regexp.MustCompile(`<[^>]*>`)
	wsRe         = regexp.MustCompile(`\s+`)
	blankLinesRe = regexp.MustCompile(`\n{3,}`)
)

// --- Atom parsing ----------------------------------------------------------

type atomFeed struct {
	Title   string      `xml:"title"`
	XMLName xml.Name    `xml:"feed"`
	Entries []atomEntry `xml:"entry"`
}

type atomEntry struct {
	ID      string `xml:"id"`
	Title   string `xml:"title"`
	Updated string `xml:"updated"`
	Content string `xml:"content"`
	Author  struct {
		Name string `xml:"name"`
	} `xml:"author"`
	Links []struct {
		Href string `xml:"href,attr"`
		Rel  string `xml:"rel,attr"`
	} `xml:"link"`
}

// cleanContent turns a comment's escaped HTML into plain text.
func cleanContent(s string) string {
	s = tagRe.ReplaceAllString(s, " ") // drop tags (already XML-unescaped)
	s = html.UnescapeString(s)         // decode &#39; &amp; etc.
	s = wsRe.ReplaceAllString(s, " ")
	return stripControl(strings.TrimSpace(s))
}

// stripControl removes terminal control bytes (C0/C1, except newline and tab)
// from untrusted text — titles, comment bodies, usernames — so a crafted post
// can't smuggle ANSI/OSC escape sequences onto the screen when we render it.
// Note: html.UnescapeString above can DECODE &#27; into a real ESC, so this must
// run after any entity decoding.
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			return -1 // drop C0 and C1 controls (incl. ESC, BEL, 8-bit CSI/ST)
		default:
			return r
		}
	}, s)
}

// parseTime parses an RFC3339 timestamp, returning the zero time on failure
// rather than time.Now(): a bad timestamp sorts as oldest (and so won't be
// mistaken for a just-arrived comment) instead of fabricating "now".
func parseTime(s string) time.Time {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t
	}
	return time.Time{}
}

// --- HTTP with backoff -----------------------------------------------------

// cachedResp lets us make conditional requests: Reddit returns 304 (no body)
// when nothing changed, which is cheap and much less likely to be throttled.
type cachedResp struct {
	etag    string
	lastMod string
	body    []byte
}

// A cache belongs to one login. An old request cannot populate the next user's cache.
type responseCache struct {
	sync.Mutex
	entries map[string]cachedResp
}

func newResponseCache() *responseCache {
	return &responseCache{entries: make(map[string]cachedResp)}
}

// Each fetch owns its session snapshot, including any proposed renewal.
// Only Update can commit it, after checking the request is still active.
type redditRequest struct {
	ctx     context.Context
	cancel  context.CancelFunc
	session sessionFile
	cache   *responseCache
	started time.Time
}

func waitForRetry(ctx context.Context, delay time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(delay):
		return nil
	}
}

// fetchBytes GETs url with conditional caching, honoring Retry-After on 429/5xx
// and falling back to jittered backoff.
func (r *redditRequest) fetchBytes(rawURL string) ([]byte, error) {
	r.cache.Lock()
	cached := r.cache.entries[rawURL]
	r.cache.Unlock()

	var lastErr error
	for attempt := 0; attempt < 6; attempt++ {
		if attempt > 0 {
			if err := waitForRetry(r.ctx, backoff(attempt)); err != nil {
				return nil, err
			}
		}

		req, err := http.NewRequestWithContext(r.ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", browserUA)
		req.Header.Set("Accept", "application/atom+xml, text/xml, */*")
		if cached.etag != "" {
			req.Header.Set("If-None-Match", cached.etag)
		}
		if cached.lastMod != "" {
			req.Header.Set("If-Modified-Since", cached.lastMod)
		}

		resp, err := doReddit(req, r.session.Cookie)
		if err != nil {
			if r.ctx.Err() != nil || errors.Is(err, errThreadURL) {
				return nil, err
			}
			lastErr = err
			continue
		}
		body, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()

		switch {
		case resp.StatusCode == http.StatusNotModified:
			return cached.body, nil // unchanged since last poll
		case resp.StatusCode == http.StatusOK:
			if readErr != nil {
				return nil, readErr
			}
			cached = cachedResp{
				etag:    resp.Header.Get("ETag"),
				lastMod: resp.Header.Get("Last-Modified"),
				body:    body,
			}
			r.cache.Lock()
			if r.ctx.Err() == nil {
				r.cache.entries[rawURL] = cached
			}
			r.cache.Unlock()
			return body, nil
		case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
			if d := retryAfter(resp.Header.Get("Retry-After")); d > 0 {
				if err := waitForRetry(r.ctx, d); err != nil {
					return nil, err
				}
			}
			lastErr = fmt.Errorf("reddit busy (%s)", resp.Status)
			continue
		case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized:
			if r.ctx.Err() != nil {
				return nil, r.ctx.Err()
			}
			// Private, quarantined and banned subreddits answer 403 too, with a
			// JSON reason. That's about the subreddit, not the session, so it
			// must never cost the user their login.
			if resp.StatusCode == http.StatusForbidden {
				if reason := forbiddenReason(body); reason != "" {
					return nil, &forbiddenError{sub: subredditOf(rawURL), reason: reason}
				}
				// A bare 403 is ambiguous. Only treat it as an expired session
				// when api/me.json agrees we're logged out; a live session (or an
				// unreachable check) keeps the login.
				if name, reached := sessionCheck(r.session.Cookie); name != "" || !reached {
					return nil, &forbiddenError{sub: subredditOf(rawURL)}
				}
			}
			// A missing/stale session: try to (re)acquire one from the browser
			// and retry immediately; otherwise surface the error.
			if header := renewSession(r.session.Username, r.session.Cookie); header != "" {
				r.session.Cookie = header
				continue // silently rode a fresh browser session; retry
			}
			return nil, errAuth // expired and unrenewable — prompt re-auth
		case resp.StatusCode == http.StatusNotFound:
			return nil, errNotFound // callers turn this into a friendly message
		default:
			return nil, fmt.Errorf("reddit returned %s", resp.Status)
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("request failed")
	}
	return nil, lastErr
}

// backoff returns a jittered, growing delay capped at 8s.
func backoff(attempt int) time.Duration {
	base := time.Duration(attempt) * 1500 * time.Millisecond
	if base > 8*time.Second {
		base = 8 * time.Second
	}
	jitter := time.Duration(time.Now().UnixNano()%500) * time.Millisecond
	return base + jitter
}

// retryAfter parses a Retry-After header (seconds or HTTP-date), capped at 30s.
func retryAfter(h string) time.Duration {
	if h == "" {
		return 0
	}
	if secs, err := strconv.Atoi(strings.TrimSpace(h)); err == nil {
		d := time.Duration(secs) * time.Second
		if d > 30*time.Second {
			d = 30 * time.Second
		}
		return d
	}
	if t, err := http.ParseTime(h); err == nil {
		d := time.Until(t)
		if d > 30*time.Second {
			d = 30 * time.Second
		}
		if d > 0 {
			return d
		}
	}
	return 0
}

// --- public API ------------------------------------------------------------

func cleanSubreddit(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "/")
	s = strings.TrimPrefix(s, "r/")
	return strings.Trim(s, "/ ")
}

// rssURL turns a thread URL or bare path into its Atom feed URL.
func rssURL(raw string) string {
	path := threadPath(raw)
	if path == "" {
		return ""
	}
	path = strings.TrimSuffix(path, "/")
	path = strings.TrimSuffix(path, ".rss")
	path = strings.TrimSuffix(path, "/")
	return "https://www.reddit.com" + path + "/.rss"
}

// jsonListing models a subreddit listing (any sort order). JSON (unlike RSS)
// exposes stickied posts and comment counts.
type jsonListing struct {
	Data struct {
		Children []struct {
			Data struct {
				ID          string `json:"id"`
				Title       string `json:"title"`
				Permalink   string `json:"permalink"`
				Author      string `json:"author"`
				NumComments int    `json:"num_comments"`
				Stickied    bool   `json:"stickied"`
			} `json:"data"`
		} `json:"children"`
	} `json:"data"`
}

// errNotFound is a 404 from reddit, surfaced so callers can show a friendly,
// context-specific message instead of a raw status line.
var errNotFound = errors.New("not found")

// errAuth is a 401 (or a 403 that api/me.json confirms is a logged-out session)
// that a browser-cookie refresh couldn't fix — the reddit session has expired.
// Callers route this to the connect screen for re-auth.
var errAuth = errors.New("session expired")

// Hooks for tests: renewing reads browser cookie stores, and the session check
// calls api/me.json.
var (
	renewSession = renewCookie
	sessionCheck = fetchUsernameFor
)

// forbiddenError is a 403 that is about the content, not the session: a private,
// quarantined, banned or premium-only subreddit. The session stays logged in.
type forbiddenError struct {
	sub    string // bare subreddit name, "" when the URL didn't name one
	reason string // reddit's JSON "reason", "" when it gave none
}

func (e *forbiddenError) Error() string {
	where := "that subreddit"
	if e.sub != "" {
		where = "r/" + e.sub
	}
	switch e.reason {
	case "private":
		return where + " is private"
	case "quarantined":
		return where + " is quarantined (opt in on reddit.com to view it)"
	case "banned":
		return where + " has been banned"
	case "gold_only":
		return where + " is for reddit premium members only"
	case "":
		return "reddit refused access to " + where + " (403)"
	default:
		return "reddit refused access to " + where + " (" + e.reason + ")"
	}
}

// forbiddenReasonRe bounds what we accept as a reason, since it reaches the UI.
var forbiddenReasonRe = regexp.MustCompile(`^[a-z_]{1,32}$`)

// forbiddenReason pulls reddit's "reason" out of a 403 JSON body, e.g.
// {"reason": "private", "message": "Forbidden", "error": 403}. It returns ""
// for a body without one (an HTML block page, an auth failure).
func forbiddenReason(body []byte) string {
	var v struct {
		Reason string `json:"reason"`
	}
	if json.Unmarshal(body, &v) != nil || !forbiddenReasonRe.MatchString(v.Reason) {
		return ""
	}
	return v.Reason
}

// subredditOf returns the subreddit a reddit URL points into ("" if none).
func subredditOf(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 || parts[0] != "r" {
		return ""
	}
	return plainTerm(parts[1])
}

// listSort is a subreddit listing order. Its string value is the Reddit URL
// path segment ("hot", "new", …), so the type doubles as that path component.
type listSort string

const (
	sortHot    listSort = "hot"
	sortNew    listSort = "new"
	sortRising listSort = "rising"
	sortTop    listSort = "top"
)

// listSorts are the orders we cycle through (←/→ on the list screen). "best" is
// deliberately absent — it's the logged-in home-feed sort, not a subreddit
// listing, so Reddit ignores it for /r/<sub>.
var listSorts = []listSort{sortHot, sortNew, sortRising, sortTop}

// fetchThreads lists a subreddit's posts in the given sort order. It prefers
// JSON (pins + comment counts) and falls back to RSS when JSON is blocked.
func (r *redditRequest) fetchThreads(subreddit string, sort listSort) ([]thread, error) {
	sub := cleanSubreddit(subreddit)
	ts, jerr := r.fetchThreadsJSON(sub, sort)
	if jerr == nil && len(ts) > 0 {
		return ts, nil
	}
	if fe := (*forbiddenError)(nil); errors.As(jerr, &fe) && fe.reason != "" {
		return nil, jerr // RSS won't get into a private subreddit either
	}
	if err := r.ctx.Err(); err != nil {
		return nil, err
	}
	ts, err := r.fetchThreadsRSS(sub, sort)
	if errors.Is(err, errNotFound) {
		// Reddit now 404s RSS even for real subreddits, so a 404 here only means
		// "no such subreddit" if JSON said so too; otherwise JSON's error is the
		// real reason.
		if jerr != nil && !errors.Is(jerr, errNotFound) {
			return nil, jerr
		}
		return nil, fmt.Errorf("no subreddit called r/%s", sub)
	}
	return ts, err
}

// apiHost serves the JSON endpoints. www.reddit.com 403s the path-style listing
// (/r/<sub>/<sort>.json) and silently ignores ?sort= on /r/<sub>.json, while
// oauth.reddit.com accepts the browser session cookie and honors the sort.
const apiHost = "https://oauth.reddit.com"

// threadsJSONURL builds a subreddit listing endpoint for the given sort. "top"
// needs a time window; we default to the day so it tracks what's big right now.
func threadsJSONURL(sub string, sort listSort) string {
	u := apiHost + "/r/" + sub + "/" + string(sort) + ".json?limit=100&raw_json=1"
	if sort == sortTop {
		u += "&t=day"
	}
	return u
}

func (r *redditRequest) fetchThreadsJSON(sub string, sort listSort) ([]thread, error) {
	body, err := r.fetchBytes(threadsJSONURL(sub, sort))
	if err != nil {
		return nil, err
	}
	return parseThreadsJSON(body)
}

// parseThreadsJSON turns a subreddit listing into threads, stickies first.
func parseThreadsJSON(body []byte) ([]thread, error) {
	var l jsonListing
	if err := json.Unmarshal(body, &l); err != nil {
		return nil, err
	}
	out := make([]thread, 0, len(l.Data.Children))
	for _, c := range l.Data.Children {
		d := c.Data
		out = append(out, thread{
			id:          d.ID,
			title:       stripControl(strings.TrimSpace(d.Title)),
			permalink:   "https://www.reddit.com" + d.Permalink,
			author:      stripControl(d.Author),
			numComments: d.NumComments,
			stickied:    d.Stickied,
		})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("empty listing")
	}
	// Pin stickied threads to the top, otherwise keep Reddit's order for the
	// requested sort.
	sort.SliceStable(out, func(i, j int) bool { return out[i].stickied && !out[j].stickied })
	return out, nil
}

// threadsRSSURL builds the Atom feed for a subreddit listing. Hot is the bare
// feed; other sorts live under their own path (top carries a time window).
func threadsRSSURL(sub string, sort listSort) string {
	if sort == sortHot {
		return "https://www.reddit.com/r/" + sub + "/.rss"
	}
	u := "https://www.reddit.com/r/" + sub + "/" + string(sort) + "/.rss"
	if sort == sortTop {
		u += "?t=day"
	}
	return u
}

func (r *redditRequest) fetchThreadsRSS(sub string, sort listSort) ([]thread, error) {
	body, err := r.fetchBytes(threadsRSSURL(sub, sort))
	if err != nil {
		return nil, err
	}

	var feed atomFeed
	if err := xml.Unmarshal(body, &feed); err != nil {
		return nil, fmt.Errorf("could not parse r/%s feed", sub)
	}

	out := make([]thread, 0, len(feed.Entries))
	for _, e := range feed.Entries {
		if !strings.HasPrefix(e.ID, "t3_") {
			continue
		}
		out = append(out, thread{
			id:        strings.TrimPrefix(e.ID, "t3_"),
			title:     stripControl(strings.TrimSpace(e.Title)),
			permalink: entryLink(e),
			author:    stripControl(strings.TrimPrefix(e.Author.Name, "/u/")),
		})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no threads found in r/%s", sub)
	}
	return out, nil
}

// jsonComment models a node in the comment tree. Replies is "" (string) when
// empty, or a nested listing object — hence RawMessage.
type jsonComment struct {
	Kind string `json:"kind"`
	Data struct {
		ID         string          `json:"id"`
		Author     string          `json:"author"`
		Body       string          `json:"body"`
		Score      int             `json:"score"`
		CreatedUTC float64         `json:"created_utc"`
		ParentID   string          `json:"parent_id"`
		Replies    json.RawMessage `json:"replies"`
	} `json:"data"`
}

type jsonCommentListing struct {
	Data struct {
		Children []jsonComment `json:"children"`
	} `json:"data"`
}

// jsonPostListing models listings[0] of a thread response: the OP submission
// itself (title, self-text, score), which we surface in the OP modal.
type jsonPostListing struct {
	Data struct {
		Children []struct {
			Data struct {
				Subreddit  string  `json:"subreddit"`
				Title      string  `json:"title"`
				Author     string  `json:"author"`
				Selftext   string  `json:"selftext"`
				Score      int     `json:"score"`
				CreatedUTC float64 `json:"created_utc"`
				URL        string  `json:"url"`
				IsSelf     bool    `json:"is_self"`
			} `json:"data"`
		} `json:"children"`
	} `json:"data"`
}

// parsePost pulls the OP out of listings[0]. Returns nil if it's absent or
// malformed — the feed still works without it.
func parsePost(raw json.RawMessage) *post {
	var pl jsonPostListing
	if json.Unmarshal(raw, &pl) != nil || len(pl.Data.Children) == 0 {
		return nil
	}
	d := pl.Data.Children[0].Data
	p := &post{
		subreddit: stripControl(strings.TrimSpace(d.Subreddit)),
		title:     stripControl(strings.TrimSpace(d.Title)),
		author:    stripControl(d.Author),
		body:      cleanSelftext(d.Selftext),
		score:     d.Score,
		hasScore:  true,
		postedAt:  time.Unix(int64(d.CreatedUTC), 0),
	}
	if !d.IsSelf {
		p.link = postLink(d.URL) // external destination for link posts
	}
	return p
}

// cleanSelftext decodes entities and collapses runs of blank lines, but keeps
// paragraph breaks so the modal body reads like the original post.
func cleanSelftext(s string) string {
	s = html.UnescapeString(s)
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = blankLinesRe.ReplaceAllString(s, "\n\n")
	return stripControl(strings.TrimSpace(s))
}

// postLink is a link post's destination, kept only when it is an absolute
// http(s) URL with no control characters. Crossposts carry a site-relative
// permalink, which is resolved against www.reddit.com.
func postLink(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//") {
		s = "https://www.reddit.com" + s
	}
	return displayLink(s)
}

// emojiToken is the fixed-width slot we reserve for every emoji while glamour
// lays out (tables, wrapping). glamour mis-sizes wide glyphs but handles ASCII
// exactly, so we reserve two Private-Use runes — each width-1 to glamour, two
// cells total, matching how the terminal draws an emoji — then drop the real
// glyph back into that slot. PUA runes never appear in reddit text, so restore
// can't mis-target.
const emojiToken = ""

// reserveEmoji replaces each emoji grapheme cluster with emojiToken, returning
// the rewritten text and the emoji pulled out, in document order. Detection is
// generic (Unicode block, never a hardcoded list); text arrows (↑ ↓ → ↳) stay.
func reserveEmoji(s string) (string, []string) {
	var b strings.Builder
	b.Grow(len(s))
	var picked []string
	g := uniseg.NewGraphemes(s)
	for g.Next() {
		if isEmojiCluster(g.Runes()) {
			picked = append(picked, g.Str())
			b.WriteString(emojiToken)
		} else {
			b.WriteString(g.Str())
		}
	}
	return b.String(), picked
}

// restoreEmoji swaps each token back to its emoji, left to right. A 2-cell emoji
// fills the same slot the token held, so glamour's column math still holds.
func restoreEmoji(s string, picked []string) string {
	for _, e := range picked {
		i := strings.Index(s, emojiToken)
		if i < 0 {
			break
		}
		s = s[:i] + e + s[i+len(emojiToken):]
	}
	return s
}

// isEmojiCluster reports whether a grapheme cluster is an emoji, by testing its
// runes against the Unicode blocks emoji live in. The whole cluster (incl. ZWJ
// sequences and skin tones) is handled as one unit.
func isEmojiCluster(runes []rune) bool {
	for _, r := range runes {
		switch {
		case r >= 0x1F000 && r <= 0x1FAFF, // emoji & pictographic supplements
			r >= 0x2600 && r <= 0x27BF, // misc symbols + dingbats
			r >= 0x2B00 && r <= 0x2BFF, // misc symbols & arrows (stars…)
			r >= 0x2300 && r <= 0x23FF, // misc technical (⌚ ⏱ ⏰…)
			r == 0x20E3,                // combining enclosing keycap
			r == 0x2049 || r == 0x203C: // ‼ ⁉
			return true
		}
	}
	return false
}

// jsonURL builds the .json endpoint for a thread. sort=new puts the freshest
// comments last so the live feed streams the newest edge; limit=200 caps the
// fetch so a huge thread stays cheap.
func jsonURL(raw string) string {
	path := threadPath(raw)
	if path == "" {
		return ""
	}
	path = strings.TrimSuffix(path, "/")
	path = strings.TrimSuffix(path, ".json")
	path = strings.TrimSuffix(path, ".rss")
	path = strings.TrimSuffix(path, "/")
	return apiHost + path + ".json?sort=new&limit=200&raw_json=1"
}

// fetchUsernameFor returns the reddit username for a given Cookie header (via
// api/me.json) and whether reddit was actually reached. reached is false only on
// a transport error, so callers can tell "definitely anonymous" (reached, name
// "") apart from "couldn't check" (a network blip) and not force re-auth on the
// latter.
func fetchUsernameFor(cookie string) (name string, reached bool) {
	if strings.TrimSpace(cookie) == "" {
		return "", true // no cookie is definitively anonymous
	}
	req, err := http.NewRequest(http.MethodGet, "https://www.reddit.com/api/me.json", nil)
	if err != nil {
		return "", false
	}
	req.Header.Set("User-Agent", browserUA)
	resp, err := doReddit(req, cookie)
	if err != nil {
		return "", false // couldn't reach reddit — unknown, not "anonymous"
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// 401/403 = a definitive "not logged in". 429/5xx = rate-limited or down,
		// so we can't tell — report unreached so a busy server isn't mistaken for
		// an expired session (which would wrongly boot a logged-in user).
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return "", true
		}
		return "", false
	}
	var me struct {
		Data struct {
			Name string `json:"name"`
		} `json:"data"`
	}
	if json.NewDecoder(resp.Body).Decode(&me) != nil {
		return "", true
	}
	return plainTerm(me.Data.Name), true
}

// fetchComments pulls a thread's OP and comments, preferring JSON (score +
// parent_id for threading, plus the OP submission) and falling back to RSS when
// JSON is blocked. The post is nil on the RSS path (RSS carries no OP body).
func (r *redditRequest) fetchComments(threadRef string) (batchMsg, error) {
	if threadPath(threadRef) == "" {
		return batchMsg{}, errThreadURL
	}
	p, cs, jerr := r.fetchCommentsJSON(threadRef)
	// A valid submission can have no replies yet. RSS cannot improve on it.
	if jerr == nil && (p != nil || len(cs) > 0) {
		return batchMsg{post: p, comments: cs}, nil
	}
	if fe := (*forbiddenError)(nil); errors.As(jerr, &fe) && fe.reason != "" {
		return batchMsg{}, jerr // RSS won't get into a private subreddit either
	}
	if err := r.ctx.Err(); err != nil {
		return batchMsg{}, err
	}
	batch, err := r.fetchCommentsRSS(threadRef)
	if errors.Is(err, errNotFound) {
		// As with listings, an RSS 404 is only trustworthy when JSON agrees.
		if jerr != nil && !errors.Is(jerr, errNotFound) {
			return batchMsg{}, jerr
		}
		return batchMsg{}, fmt.Errorf("that thread isn't on reddit anymore (it may have been deleted)")
	}
	return batch, err
}

func (r *redditRequest) fetchCommentsJSON(threadRef string) (*post, []comment, error) {
	body, err := r.fetchBytes(jsonURL(threadRef))
	if err != nil {
		return nil, nil, err
	}
	return parseThreadJSON(body)
}

// parseThreadJSON turns a thread response into its OP (listings[0]) and comments
// (listings[1]), walking the reply tree oldest-first and dropping deleted nodes.
func parseThreadJSON(body []byte) (*post, []comment, error) {
	var listings []json.RawMessage
	if err := json.Unmarshal(body, &listings); err != nil {
		return nil, nil, err
	}
	if len(listings) < 2 {
		return nil, nil, fmt.Errorf("unexpected response shape")
	}
	op := parsePost(listings[0])
	var cl jsonCommentListing
	if err := json.Unmarshal(listings[1], &cl); err != nil {
		return nil, nil, err
	}

	var out []comment
	var walk func(children []jsonComment)
	walk = func(children []jsonComment) {
		for _, c := range children {
			if c.Kind != "t1" {
				continue // skip "more" stubs
			}
			b := stripControl(strings.TrimSpace(c.Data.Body))
			if b != "" && b != "[deleted]" && b != "[removed]" {
				out = append(out, comment{
					id:       "t1_" + c.Data.ID,
					author:   stripControl(c.Data.Author),
					body:     b,
					score:    c.Data.Score,
					hasScore: true,
					parentID: c.Data.ParentID,
					postedAt: time.Unix(int64(c.Data.CreatedUTC), 0),
				})
			}
			// Recurse into nested replies (Replies is "" when there are none).
			if len(c.Data.Replies) > 0 && c.Data.Replies[0] == '{' {
				var rep jsonCommentListing
				if json.Unmarshal(c.Data.Replies, &rep) == nil {
					walk(rep.Data.Children)
				}
			}
		}
	}
	walk(cl.Data.Children)

	sort.Slice(out, func(i, j int) bool { return out[i].postedAt.Before(out[j].postedAt) })
	return op, out, nil
}

// fetchCommentsRSS pulls a thread's comments via RSS, oldest-first.
func (r *redditRequest) fetchCommentsRSS(threadRef string) (batchMsg, error) {
	body, err := r.fetchBytes(rssURL(threadRef))
	if err != nil {
		return batchMsg{}, err
	}

	var feed atomFeed
	if err := xml.Unmarshal(body, &feed); err != nil {
		return batchMsg{}, fmt.Errorf("could not parse thread feed")
	}

	title := feed.Title
	out := make([]comment, 0, len(feed.Entries))
	for _, e := range feed.Entries {
		if strings.HasPrefix(e.ID, "t3_") && e.Title != "" {
			title = e.Title
		}
		if !strings.HasPrefix(e.ID, "t1_") {
			continue // skip the post entry itself (t3_)
		}
		body := cleanContent(e.Content)
		if body == "" {
			continue
		}
		out = append(out, comment{
			id:       e.ID,
			author:   stripControl(strings.TrimPrefix(e.Author.Name, "/u/")),
			body:     body, // already stripped by cleanContent
			postedAt: parseTime(e.Updated),
		})
	}

	// RSS order isn't guaranteed; sort oldest-first for appending.
	sort.Slice(out, func(i, j int) bool { return out[i].postedAt.Before(out[j].postedAt) })
	return batchMsg{rssTitle: stripControl(strings.TrimSpace(title)), comments: out}, nil
}

// entryLink returns the human (alternate) link for an entry.
func entryLink(e atomEntry) string {
	for _, l := range e.Links {
		if l.Rel == "alternate" || l.Rel == "" {
			return l.Href
		}
	}
	if len(e.Links) > 0 {
		return e.Links[0].Href
	}
	return ""
}
