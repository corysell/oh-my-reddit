package main

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestForkUpdateSource(t *testing.T) {
	mod, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	firstLine, _, _ := strings.Cut(string(mod), "\n")
	if strings.TrimSpace(firstLine) != "module "+repoModule {
		t.Fatal("update source must match the module being installed")
	}
	mockReddit(t, func(req *http.Request) (*http.Response, error) {
		if req.URL.String() != "https://proxy.golang.org/github.com/corysell/oh-my-reddit/@latest" {
			t.Fatalf("unexpected update source %s", req.URL)
		}
		return testResponse(200, `{"Version":"v0.2.1"}`), nil
	})
	previous := releaseVersion
	t.Cleanup(func() { releaseVersion = previous })
	releaseVersion = "v0.2.0"
	if msg := checkUpdateCmd()(); msg != (updateMsg{latest: "v0.2.1"}) {
		t.Fatalf("missing update for packaged build: %v", msg)
	}
	m := model{width: 100, updateLatest: "v0.2.1"}
	if !strings.Contains(ansi.Strip(m.updateNotice()), "https://"+repoModule+"/releases/latest") {
		t.Fatal("downloaded build did not link to releases")
	}
	releaseVersion = "v0.2.1"
	if msg := checkUpdateCmd()(); msg != nil {
		t.Fatal("current release should not prompt for an update")
	}
	releaseVersion = ""
	if !strings.Contains(ansi.Strip(m.updateNotice()), "go install "+repoModule+"@latest") {
		t.Fatal("missing Go install command")
	}
}
