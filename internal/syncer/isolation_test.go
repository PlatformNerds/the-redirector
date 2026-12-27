package syncer

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/PlatformNerds/the-redirector/internal/config"
	"github.com/PlatformNerds/the-redirector/internal/router"
)

func noPrefix(c *Config) {
	for i := range c.Sources {
		c.Sources[i].Prefix = ""
	}
}

func TestMerge_CollidingRuleIDs(t *testing.T) {
	const unnamed = "- {match: {path: %s}, redirect: {to: https://example.com/}}\n"
	tests := []struct {
		name      string
		low, high *fakeSource
		change    func(*Config)
		want      string
	}{
		{"generated", rules(fmt.Sprintf(unnamed, "/a")), rules(fmt.Sprintf(unnamed, "/b")), noPrefix, "high/rule-1 low/rule-1"},
		{"explicit", rules(rule("x", "exact", "/a"), rule("only", "exact", "/c")), rules(rule("x", "exact", "/b")), noPrefix, "high/x low/x only"},
		{"same prefix", rules(rule("x", "exact", "/a")), rules(rule("x", "exact", "/b")),
			func(c *Config) { c.Sources[0].Prefix, c.Sources[1].Prefix = "p", "p" }, "high/p/x low/p/x"},
		{"qualified name is taken", rules(rule("x", "exact", "/a"), rule("high/x", "exact", "/c")), rules(rule("x", "exact", "/b")), noPrefix, "high/x-2 low/x high/x"},
	}
	for _, tt := range tests {
		for _, mode := range []string{ConflictError, ConflictPriority} {
			got, err := build(t, twoSources(tt.change, conflicts(mode)), tt.low, tt.high).fetchAndMerge(context.Background())
			if err != nil {
				t.Errorf("%s, %s: %v", tt.name, mode, err)
			} else if ids(got) != tt.want {
				t.Errorf("%s, %s: rules %q, want %q", tt.name, mode, ids(got), tt.want)
			}
		}
	}
}

// winner merges the sources and returns the rule that handles a request.
func winner(t *testing.T, cfg *Config, host, path string, sources ...*fakeSource) (string, error) {
	t.Helper()
	merged, err := build(t, cfg, sources...).fetchAndMerge(context.Background())
	if err != nil {
		return "", err
	}
	r, err := router.New(merged.Rules)
	if err != nil {
		t.Fatal(err)
	}
	if match, _ := r.Match(host, path); match != nil {
		return match.ID, nil
	}
	return "", nil
}

func match(id string, priority int, match string) string {
	return fmt.Sprintf("- {id: %s, priority: %d, match: {%s}, redirect: {to: 'https://%s.example.net/'}}\n", id, priority, match, id)
}

// Whatever a team writes, it cannot take a path from a team with a higher
// priority.
func TestMerge_SourcePriorityBoundsRulePriority(t *testing.T) {
	high := match("x", 0, "host: www.example.com, path: /pay")
	for _, low := range []string{
		"host: www.example.com, path: /pay",
		"host: www.example.com., path: /pay",
		"host: 'WWW.example.com:443', path: /pay",
		"host: www.example.com, type: prefix, path: /pay",
		"host: www.example.com, type: prefix, path: /",
		"path: /pay",
		"type: prefix, path: /",
		"type: regex, pattern: '^/pay$'",
		"type: regex, pattern: '^/(pay|x)$'",
		"type: regex, pattern: 'pa'",
		"type: glob, pattern: '/p*'",
		"type: glob, pattern: '/**'",
	} {
		for _, mode := range []string{ConflictPriority, ConflictError} {
			got, err := winner(t, twoSources(conflicts(mode)), "www.example.com", "/pay", rules(match("x", 1<<40, low)), rules(high))
			if mode == ConflictError && err != nil {
				continue // refusing is fine too
			}
			if err != nil || got != "h/x" {
				t.Errorf("%s mode, %s: %q handles the path, error %v", mode, low, got, err)
			}
		}
	}

	// The same for a higher-priority team with a broad rule.
	for _, broad := range []string{"type: prefix, path: /", "type: glob, pattern: '/**'", "type: regex, pattern: '^/p'", "type: regex, pattern: 'pa?y'"} {
		got, err := winner(t, twoSources(conflicts(ConflictPriority)), "", "/pay",
			rules(match("x", 1<<40, "path: /pay")), rules(match("x", -100, broad)))
		if err != nil || got != "h/x" {
			t.Errorf("%s: %q handles the path, error %v", broad, got, err)
		}
	}

	// With "first", the order in the file counts instead.
	got, err := winner(t, twoSources(conflicts(ConflictFirst)), "", "/pay",
		rules(match("x", 0, "path: /pay")), rules(match("x", 9, "type: prefix, path: /")))
	if err != nil || got != "l/x" {
		t.Errorf("first: %q handles the path, error %v", got, err)
	}
}

// Rule priorities keep their meaning inside a source and between sources of
// equal priority.
func TestMerge_KeepsRulePriorities(t *testing.T) {
	own := rules(match("wide", 10, "type: prefix, path: /a"), match("narrow", 0, "path: /a/b"))
	if got, err := winner(t, twoSources(), "", "/a/b", own, rules(match("x", 0, "path: /other"))); err != nil || got != "l/wide" {
		t.Errorf("within a source: %q, %v", got, err)
	}
	s := build(t, twoSources(noPrefix), rules(match("a", 7, "path: /a")), rules(match("b", -3, "path: /b")))
	s.sourceConfigs[0].Priority = s.sourceConfigs[1].Priority
	merged, err := s.fetchAndMerge(context.Background())
	if err != nil || merged.Rules[0].Priority != 7 || merged.Rules[1].Priority != -3 {
		t.Errorf("equal sources: %+v, %v", merged, err)
	}
}

func TestMerge_ConflictsBetweenTeams(t *testing.T) {
	equal := func(c *Config) { c.Sources[0].Priority = c.Sources[1].Priority }
	tests := []struct {
		name      string
		low, high string
		change    func(*Config)
		conflict  bool
	}{
		{"exact and prefix on the same path", "type: prefix, path: /x", "path: /x", nil, true},
		{"literal regex on the same path", "type: regex, pattern: '^/x$'", "path: /x", nil, true},
		{"glob without wildcard", "type: glob, pattern: /x", "path: /x", nil, true},
		{"trailing dot", "host: a.example., path: /x", "host: a.example, path: /x", nil, true},
		{"port", "host: 'a.example:443', path: /x", "host: a.example, path: /x", nil, true},
		{"fallback of the lower team", "type: prefix, path: /", "path: /x", nil, false},
		{"rule below the higher team's prefix", "path: /x/y", "type: prefix, path: /x", nil, true},
		{"rule below the higher team's regex", "path: /x/y", "type: regex, pattern: '^/x/'", nil, true},
		{"all hosts against one", "host: a.example, path: /x", "path: /x", nil, true},
		{"one host against all", "path: /x", "host: a.example, path: /x", nil, false},
		{"unrelated", "type: prefix, path: /y", "type: prefix, path: /x", nil, false},
		{"path boundary", "type: prefix, path: /xy", "type: prefix, path: /x", nil, false},
		{"equal teams, specific rule wins", "type: prefix, path: /x", "path: /x/y", equal, false},
	}
	for _, tt := range tests {
		cfg := twoSources()
		if tt.change != nil {
			tt.change(cfg)
		}
		_, err := winner(t, cfg, "", "/", rules(match("x", 0, tt.low)), rules(match("x", 0, tt.high)))
		if (err != nil) != tt.conflict || (err != nil && !strings.Contains(err.Error(), "conflict")) {
			t.Errorf("%s: error %v", tt.name, err)
		}
	}

	// A broad rule may not outrank the specific one of an equal team.
	for i, sources := range [][]*fakeSource{
		{rules(match("wide", 5, "type: prefix, path: /x")), rules(match("narrow", 0, "path: /x/y"))},
		{rules(match("narrow", 0, "path: /x/y")), rules(match("wide", 5, "type: prefix, path: /x"))},
		{rules(match("narrow", 0, "path: /x/y")), rules(match("wide", 5, "type: regex, pattern: '^/x/(y|z)$'"))},
	} {
		if _, err := winner(t, twoSources(equal), "", "/x/y", sources...); err == nil || !strings.Contains(err.Error(), "conflict") {
			t.Errorf("override %d: error %v", i, err)
		}
	}
}

// If the higher team has a rule for a request, exactly that rule handles it,
// for any combination of rules.
func TestMerge_HigherTeamAlwaysWins(t *testing.T) {
	random := rand.New(rand.NewSource(1))
	pick := func(list ...string) string { return list[random.Intn(len(list))] }
	paths := []string{"/", "/a", "/a/", "/ab", "/a/b", "/a/b/c", "/b", "/b/a"}
	team := func(name string) *fakeSource {
		var lines []string
		for i := range 5 {
			m := pick("path: "+pick(paths...), "type: prefix, path: "+pick(paths...),
				"type: glob, pattern: '"+pick("/*", "/**", "/a*", "/*/b", "/a/**")+"'",
				"type: regex, pattern: '"+pick("b", "^/a", "^/(a|b)", "^/a/.+$", ".*")+"'")
			host := pick("", "", "host: h.example, ", "host: 'H.example.:80', ")
			lines = append(lines, match(fmt.Sprintf("%s%d", name, i), random.Intn(7)-3, host+m))
		}
		return rules(lines...)
	}
	for range 300 {
		low, high := team("l"), team("h")
		alone, err := config.ParseBytes([]byte(high.yaml))
		if err != nil {
			t.Fatal(err)
		}
		own, err := router.New(alone.Rules)
		if err != nil {
			t.Fatal(err)
		}
		merged, err := build(t, twoSources(noPrefix, conflicts(ConflictPriority)), low, high).fetchAndMerge(context.Background())
		var lintErr *LintError
		if errors.As(err, &lintErr) {
			continue
		} else if err != nil {
			t.Fatal(err)
		}
		all, err := router.New(merged.Rules)
		if err != nil {
			t.Fatal(err)
		}
		for _, host := range []string{"h.example", "other.example"} {
			for _, path := range paths {
				want, _ := own.Match(host, path)
				if want == nil {
					continue
				}
				if got, _ := all.Match(host, path); got == nil || got.ID != want.ID {
					t.Fatalf("%s%s: %+v handles it instead of %s\nhigh %s\nlow %s", host, path, got, want.ID, high.yaml, low.yaml)
				}
			}
		}
	}
}
