package main

import (
	"errors"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
)

// errBrowserURL is returned for anything openBrowser won't hand to the OS.
var errBrowserURL = errors.New("can only open http(s) links")

// openBrowser opens url in the user's default browser, returning any error from
// launching the opener. No-op (nil) on empty url.
func openBrowser(url string) error {
	if url == "" {
		return nil
	}
	name, args, err := browserCommand(runtime.GOOS, url)
	if err != nil {
		return err
	}
	return exec.Command(name, args...).Start()
}

// browserCommand builds the opener's argv. Only absolute http(s) URLs pass, so
// the argument always starts with "http" and can't be read as an option, and a
// local path or another scheme (file:, javascript:) never reaches the opener.
// That's why xdg-open gets no "--": xdg-utils rejects it as an unknown option.
func browserCommand(goos, raw string) (string, []string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		strings.ContainsAny(raw, " \t\r\n") {
		return "", nil, errBrowserURL
	}
	s := u.String()
	switch goos {
	case "darwin":
		return "open", []string{s}, nil
	case "windows":
		return "rundll32", []string{"url.dll,FileProtocolHandler", s}, nil
	default:
		return "xdg-open", []string{s}, nil
	}
}

// threadBrowserURL is the canonical reddit URL for a thread reference the user
// typed (a full URL, "reddit.com/…", "/comments/…" or a redd.it link).
func threadBrowserURL(ref string) string {
	path := threadPath(ref)
	if path == "" {
		return ""
	}
	return "https://www.reddit.com" + path
}
