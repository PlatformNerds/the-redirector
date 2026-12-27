package main

import (
	"io"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/PlatformNerds/the-redirector/internal/lint"
)

// IDs, paths and names come from other teams' repositories.
func TestTextOutput_ShowsControlCharacters(t *testing.T) {
	const evil = "x\x1b]0;owned\a\x1b[2J\u009b1m\u202e\r"
	issue := lint.Issue{Severity: lint.SeverityError, RuleID: evil, Message: evil, Suggestion: evil}

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	outputText(&lint.Result{Issues: []lint.Issue{issue}}, false)
	outputMultiSourceText(&lint.MultiSourceResult{
		Sources: []string{evil}, RulesPerSource: map[string]int{evil: 3}, Issues: []lint.Issue{issue},
		Conflicts: []lint.MultiSourceConflict{{Path: evil, Sources: []string{evil}, RuleIDs: []string{evil}, MatchType: evil, Description: evil}},
	}, false)
	outputJSON(issue)
	os.Stdout = old
	w.Close()
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	got := regexp.MustCompile("\x1b\\[[0-9]+m").ReplaceAllString(string(data), "") // our own colors
	if i := strings.IndexAny(got, "\x1b\a\r\u009b\u202e"); i >= 0 {
		t.Errorf("control characters in the output: %q", got[i:min(i+40, len(got))])
	}
	if !strings.Contains(got, "3 rules") {
		t.Errorf("rules per source are missing: %s", got)
	}
}
