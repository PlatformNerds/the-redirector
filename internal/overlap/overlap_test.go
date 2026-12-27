package overlap

import (
	"fmt"
	"math/rand"
	"slices"
	"testing"

	"github.com/PlatformNerds/the-redirector/internal/config"
)

func rule(t *testing.T, match string) Rule {
	t.Helper()
	cfg, err := config.ParseBytes([]byte("rules: [{match: {" + match + "}, redirect: {to: /}}]"))
	if err != nil {
		t.Fatalf("%s: %v", match, err)
	}
	return Of(&cfg.Rules[0])
}

func TestCovers(t *testing.T) {
	tests := []struct {
		a, b    string
		ab, ba  bool
		samePat bool
	}{
		{"path: /x", "path: /x", true, true, true},
		{"path: /x", "path: /x/", false, false, true},
		{"type: prefix, path: /x", "path: /x", true, false, true},
		{"type: prefix, path: /x/", "path: /x", false, false, true},
		{"type: prefix, path: /x", "type: prefix, path: /x/", true, false, true},
		{"type: prefix, path: /x", "type: prefix, path: /xy", false, false, false},
		{"type: prefix, path: /", "type: regex, pattern: 'x'", true, false, false},
		{"type: prefix, path: /x", "type: regex, pattern: '^/x/(a|b)$'", true, false, false},
		{"type: prefix, path: /x", "type: regex, pattern: '^/x'", false, true, false},
		{"type: regex, pattern: '^/x'", "type: prefix, path: /x", true, false, false},
		{"type: regex, pattern: '^/x/(.*)$'", "type: glob, pattern: '/x/**'", true, true, false},
		{"type: regex, pattern: '^/x/(.+)$'", "type: prefix, path: /x/", false, true, false},
		{"type: regex, pattern: '(?i)^/x'", "path: /X", true, false, false},
		{"type: regex, pattern: '^/x$'", "path: /x", true, true, true},
		{"type: regex, pattern: '.*'", "type: prefix, path: /", true, true, false},
		{"type: glob, pattern: '/*'", "path: /x/y", false, false, false},
		{"path: /x", "host: a.example, path: /x", true, false, false},
		{"host: A.example.:443, path: /x", "host: a.example, path: /x", true, true, true},
	}
	for _, tt := range tests {
		a, b := rule(t, tt.a), rule(t, tt.b)
		if a.Covers(b) != tt.ab || b.Covers(a) != tt.ba || a.SamePath(b) != tt.samePat || b.SamePath(a) != tt.samePat {
			t.Errorf("%s | %s: covers %v and %v, same path %v and %v", tt.a, tt.b, a.Covers(b), b.Covers(a), a.SamePath(b), b.SamePath(a))
		}
	}
}

// The index has to find the same pairs as comparing everything, and a rule
// that covers another has to match its paths.
func TestIndex_AgreesWithAllPairs(t *testing.T) {
	random := rand.New(rand.NewSource(1))
	paths := []string{"/", "/a", "/a/", "/ab", "/a/b", "/a/b/", "/a/b/c", "/b", "/b/a"}
	pick := func(list []string) string { return list[random.Intn(len(list))] }
	var all []Rule
	index := NewIndex()
	for range 400 {
		host := pick([]string{"", "", "host: h.example, "})
		m := pick([]string{
			"path: " + pick(paths), "type: prefix, path: " + pick(paths),
			fmt.Sprintf("type: regex, pattern: '^%s%s'", pick(paths), pick([]string{"", "$", "(.*)$", "(.+)", "[ab]?$"})),
			fmt.Sprintf("type: glob, pattern: '%s%s'", pick(paths), pick([]string{"", "*", "**", "*/b"})),
			"type: regex, pattern: " + pick([]string{"b", ".*", "^"}),
		})
		r := rule(t, host+m)
		var covering, covered, wantCovering, wantCovered []int
		index.Covering(r, func(i int) { covering = append(covering, i) })
		index.CoveredBy(r, func(i int) { covered = append(covered, i) })
		for i, other := range all {
			if other.Covers(r) || other.SamePath(r) {
				wantCovering = append(wantCovering, i)
			}
			if r.Covers(other) {
				wantCovered = append(wantCovered, i)
				for _, path := range paths {
					if other.Matches(path) && !r.Matches(path) {
						t.Fatalf("%+v covers %+v, but does not match %s", r.Match, other.Match, path)
					}
				}
			}
		}
		slices.Sort(covering)
		slices.Sort(covered)
		if !slices.Equal(covering, wantCovering) || !slices.Equal(covered, wantCovered) {
			t.Fatalf("%+v: covering %v, want %v; covered %v, want %v", r.Match, covering, wantCovering, covered, wantCovered)
		}
		index.Add(r)
		all = append(all, r)
	}
}
