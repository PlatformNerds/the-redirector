// Package overlap finds rules that match the same requests.
//
// Whether two regular expressions overlap is not decided in general. Covers
// and SamePath are therefore only true if that is certain.
package overlap

import (
	"regexp/syntax"
	"strings"

	"github.com/PlatformNerds/the-redirector/internal/config"
)

type kind int

const (
	exact  kind = iota // the path is text
	prefix             // the path is text, or below it
	starts             // the path starts with text
	within             // some of the paths that start with text
)

// Rule is a rule together with what is known about the paths it matches.
type Rule struct {
	*config.Rule
	host string
	kind kind
	text string
}

// Of analyzes a rule, whose pattern has been compiled by validation.
func Of(rule *config.Rule) Rule {
	r := Rule{Rule: rule, host: config.NormalizeHost(rule.Match.Host), text: rule.Match.Path}
	switch rule.Match.Type {
	case config.MatchTypeRegex, config.MatchTypeGlob:
		r.kind, r.text = within, "/"
		if re := rule.CompiledRegex(); re != nil {
			r.kind, r.text = analyze(re.String())
		}
	case config.MatchTypePrefix:
		r.kind = prefix
	}
	return r
}

// analyze returns the literal text that an anchored pattern begins with, and
// what may follow it. Every path starts with "/", so that is the minimum.
func analyze(pattern string) (kind, string) {
	re, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return within, "/"
	}
	parts := []*syntax.Regexp{re}
	if re.Op == syntax.OpConcat {
		parts = re.Sub
	}
	if parts[0].Op != syntax.OpBeginText {
		if len(parts) == 1 && matchesAnything(parts[0]) {
			return starts, "/"
		}
		return within, "/"
	}
	parts = parts[1:]
	var text strings.Builder
	for len(parts) > 0 && parts[0].Op == syntax.OpLiteral && parts[0].Flags&syntax.FoldCase == 0 {
		text.WriteString(string(parts[0].Rune))
		parts = parts[1:]
	}
	literal := text.String()
	if len(parts) == 1 && parts[0].Op == syntax.OpEndText {
		return exact, literal
	}
	if literal == "" {
		literal = "/"
	}
	if len(parts) > 0 && matchesAnything(parts[0]) {
		parts = parts[1:]
		if len(parts) > 0 && parts[0].Op == syntax.OpEndText {
			parts = parts[1:]
		}
	}
	if len(parts) == 0 {
		return starts, literal
	}
	return within, literal
}

// matchesAnything reports whether re is ".*", possibly captured.
func matchesAnything(re *syntax.Regexp) bool {
	for re.Op == syntax.OpCapture {
		re = re.Sub[0]
	}
	return re.Op == syntax.OpStar && (re.Sub[0].Op == syntax.OpAnyCharNotNL || re.Sub[0].Op == syntax.OpAnyChar)
}

// Matches reports whether the rule matches a path, on a host that it serves.
func (r Rule) Matches(path string) bool {
	switch {
	case r.kind == prefix:
		return config.PrefixMatches(r.text, path)
	case r.kind == exact:
		return path == r.text
	case !strings.HasPrefix(path, r.text):
		return false
	}
	re := r.CompiledRegex()
	return re != nil && re.MatchString(path)
}

// Below reports whether everything that the rule matches is base or below it.
func (r Rule) Below(base string) bool {
	if r.kind == exact || r.kind == prefix {
		return config.PrefixMatches(base, r.text)
	}
	return strings.HasPrefix(r.text, strings.TrimSuffix(base, "/")+"/")
}

// Covers reports whether r matches every request that other matches.
func (r Rule) Covers(other Rule) bool {
	if r.host != "" && r.host != other.host {
		return false
	}
	if other.kind == exact {
		return r.Matches(other.text)
	}
	switch r.kind {
	case prefix:
		return (other.kind == prefix && r.text == other.text) ||
			strings.HasPrefix(other.text, strings.TrimSuffix(r.text, "/")+"/")
	case starts:
		return strings.HasPrefix(other.text, r.text)
	case within:
		return r.samePattern(other)
	}
	return false
}

// SamePath reports whether the rules are for the same path of the same host,
// even if one of them also includes what is below.
func (r Rule) SamePath(other Rule) bool {
	if r.host != other.host {
		return false
	}
	if r.kind > prefix || other.kind > prefix {
		return r.samePattern(other)
	}
	return trim(r.text) == trim(other.text)
}

func (r Rule) samePattern(other Rule) bool {
	a, b := r.CompiledRegex(), other.CompiledRegex()
	return a != nil && b != nil && a.String() == b.String()
}

func trim(path string) string { return strings.TrimSuffix(path, "/") }

// Index finds rules by what they match, without comparing all pairs.
type Index struct {
	rules    []Rule
	at       map[string][]int // exact and prefix rules by path, without final "/"
	patterns []int
	below    map[string][]int // all rules, by each directory they lie in
}

// NewIndex returns an empty index.
func NewIndex() *Index {
	return &Index{at: map[string][]int{}, below: map[string][]int{}}
}

// Add adds a rule and returns its position, counted from 0.
func (x *Index) Add(r Rule) int {
	i := len(x.rules)
	x.rules = append(x.rules, r)
	if r.kind <= prefix {
		x.at[trim(r.text)] = append(x.at[trim(r.text)], i)
	} else {
		x.patterns = append(x.patterns, i)
	}
	for dir := range directories(r.text) {
		x.below[dir] = append(x.below[dir], i)
	}
	return i
}

// Get returns the rule at a position.
func (x *Index) Get(i int) Rule { return x.rules[i] }

// Covering calls yield for every rule that covers r or has the same path.
func (x *Index) Covering(r Rule, yield func(int)) {
	check := func(i int) {
		if x.rules[i].Covers(r) || x.rules[i].SamePath(r) {
			yield(i)
		}
	}
	for dir := range directories(r.text) {
		for _, i := range x.at[dir] {
			check(i)
		}
	}
	for _, i := range x.patterns {
		check(i)
	}
}

// CoveredBy calls yield for every rule that r covers.
func (x *Index) CoveredBy(r Rule, yield func(int)) {
	dir := trim(r.text)
	if r.kind > prefix {
		dir = r.text[:max(0, strings.LastIndexByte(r.text, '/'))]
	}
	for _, i := range x.below[dir] {
		if r.Covers(x.rules[i]) {
			yield(i)
		}
	}
}

// directories yields "/a/b", "/a" and "" for "/a/b" and for "/a/b/".
func directories(path string) func(func(string) bool) {
	return func(yield func(string) bool) {
		for dir := trim(path); yield(dir) && dir != ""; {
			dir = dir[:max(0, strings.LastIndexByte(dir, '/'))]
		}
	}
}
