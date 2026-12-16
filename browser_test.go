package main

import (
	"errors"
	"slices"
	"testing"
)

func TestBrowserCommand(t *testing.T) {
	const u = "https://www.reddit.com/r/golang/comments/abc/t/"
	for goos, want := range map[string][]string{
		"linux":   {"xdg-open", u}, // no "--": xdg-utils rejects it
		"freebsd": {"xdg-open", u},
		"darwin":  {"open", u},
		"windows": {"rundll32", "url.dll,FileProtocolHandler", u},
	} {
		name, args, err := browserCommand(goos, u)
		if err != nil || !slices.Equal(append([]string{name}, args...), want) {
			t.Errorf("%s: %s %q (%v), want %q", goos, name, args, err, want)
		}
	}
	for _, bad := range []string{
		"-x", "--help", "file:///etc/passwd", "javascript:alert(1)", "reddit.com/comments/abc",
		"/comments/abc", "https://", "http:///nohost", "ftp://example.org/", "https://e.x/a b",
	} {
		if name, args, err := browserCommand("linux", bad); !errors.Is(err, errBrowserURL) {
			t.Errorf("accepted %q: %s %q", bad, name, args)
		}
	}
	if err := openBrowser("-x"); !errors.Is(err, errBrowserURL) {
		t.Errorf("openBrowser(-x) = %v", err)
	}
}

func TestThreadBrowserURL(t *testing.T) {
	for in, want := range map[string]string{
		"reddit.com/r/golang/comments/abc/t/": "https://www.reddit.com/r/golang/comments/abc/t/",
		"/comments/abc":                       "https://www.reddit.com/comments/abc",
		"https://redd.it/abc":                 "https://www.reddit.com/comments/abc",
		"https://old.reddit.com/comments/abc": "https://www.reddit.com/comments/abc",
		"https://example.org/comments/abc":    "",
		"":                                    "",
	} {
		if got := threadBrowserURL(in); got != want {
			t.Errorf("threadBrowserURL(%q) = %q, want %q", in, got, want)
		}
	}
}
