package router

import (
	"cmp"
	"net"
	"slices"
	"strings"

	"github.com/PlatformNerds/the-redirector/internal/config"
)

// Router matches requests to rules. The highest priority wins across all match
// types. Ties are broken by match type (exact, prefix, regex, glob), then rules
// with a host before rules without, then the longer prefix, then config order.
type Router struct {
	// exactMatches holds the winning rule for each host and path.
	exactMatches map[matchKey]*config.Rule

	// prefixMatches and patternMatches are in evaluation order.
	prefixMatches  []*config.Rule
	patternMatches []*config.Rule // regex and glob

	// Host allowlist for early rejection of unknown hosts
	allowedHosts map[string]struct{}
	allowAnyHost bool
}

type matchKey struct{ host, path string }

// New creates a new router from the given rules.
func New(rules []config.Rule) (*Router, error) {
	r := &Router{
		exactMatches: make(map[matchKey]*config.Rule),
		allowedHosts: make(map[string]struct{}),
	}

	sorted := slices.Clone(rules)
	for i := range sorted {
		sorted[i].Match.Host = normalizeHost(sorted[i].Match.Host)
	}
	slices.SortStableFunc(sorted, compareRules)

	for i := range sorted {
		rule := &sorted[i]
		switch rule.Match.Type {
		case config.MatchTypeExact:
			key := matchKey{rule.Match.Host, rule.Match.Path}
			if _, taken := r.exactMatches[key]; !taken {
				r.exactMatches[key] = rule
			}
		case config.MatchTypePrefix:
			r.prefixMatches = append(r.prefixMatches, rule)
		case config.MatchTypeRegex, config.MatchTypeGlob:
			r.patternMatches = append(r.patternMatches, rule)
		}

		if rule.Match.Host == "" {
			r.allowAnyHost = true
		} else {
			r.allowedHosts[rule.Match.Host] = struct{}{}
		}
	}

	return r, nil
}

// compareRules orders rules by the documented precedence. Config order is kept
// by the stable sort.
func compareRules(a, b config.Rule) int {
	return cmp.Or(
		cmp.Compare(b.Priority, a.Priority),
		cmp.Compare(typeRank(a.Match.Type), typeRank(b.Match.Type)),
		cmp.Compare(hostRank(a.Match.Host), hostRank(b.Match.Host)),
		cmp.Compare(prefixLen(b), prefixLen(a)),
	)
}

func typeRank(t config.MatchType) int {
	return slices.Index([]config.MatchType{
		config.MatchTypeExact, config.MatchTypePrefix, config.MatchTypeRegex, config.MatchTypeGlob,
	}, t)
}

func hostRank(host string) int {
	if host == "" {
		return 1
	}
	return 0
}

func prefixLen(r config.Rule) int {
	if r.Match.Type == config.MatchTypePrefix {
		return len(r.Match.Path)
	}
	return 0
}

// IsAllowedHost reports whether the given host is present in the allowlist.
// Returns true if allowAnyHost is set (a rule with empty host exists) or if the
// host (after stripping any port) appears in the allowedHosts map.
func (r *Router) IsAllowedHost(host string) bool {
	if r.allowAnyHost {
		return true
	}
	_, ok := r.allowedHosts[normalizeHost(host)]
	return ok
}

// AllowedHosts returns the list of explicitly allowed hostnames.
func (r *Router) AllowedHosts() []string {
	hosts := make([]string, 0, len(r.allowedHosts))
	for h := range r.allowedHosts {
		hosts = append(hosts, h)
	}
	return hosts
}

// normalizeHost lowercases a host and removes the port and trailing dot.
// It handles plain hosts ("example.com:8080") and IPv6 ("[::1]:8080").
func normalizeHost(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.ToLower(strings.TrimSuffix(host, "."))
}

// Match finds the winning rule for the given host and path.
// Returns the matched rule and any capture groups from regex matching.
func (r *Router) Match(host, path string) (*config.Rule, []string) {
	host = normalizeHost(host)

	best := r.matchExact(host, path)
	// Lists are sorted by priority and later match types lose ties, so a scan
	// can stop at the first rule that does not outrank the current best.
	for _, rule := range r.prefixMatches {
		if best != nil && rule.Priority <= best.Priority {
			break
		}
		if hostMatches(rule, host) && config.PrefixMatches(rule.Match.Path, path) {
			best = rule
			break
		}
	}
	for _, rule := range r.patternMatches {
		if best != nil && rule.Priority <= best.Priority {
			break
		}
		regex := rule.CompiledRegex()
		if regex == nil || !hostMatches(rule, host) {
			continue
		}
		if m := regex.FindStringSubmatch(path); m != nil {
			if len(m) == 1 {
				return rule, nil
			}
			return rule, m[1:]
		}
	}
	return best, nil
}

func (r *Router) matchExact(host, path string) *config.Rule {
	anyHost := r.exactMatches[matchKey{"", path}]
	if host == "" {
		return anyHost
	}
	forHost := r.exactMatches[matchKey{host, path}]
	if forHost == nil || (anyHost != nil && anyHost.Priority > forHost.Priority) {
		return anyHost
	}
	return forHost
}

func hostMatches(rule *config.Rule, host string) bool {
	return rule.Match.Host == "" || rule.Match.Host == host
}

// Stats returns statistics about the router.
type Stats struct {
	ExactRules        int
	PrefixRules       int
	RegexRules        int
	TotalRules        int
	AllowedHostsCount int
	AllowAnyHost      bool
}

// GetStats returns statistics about the router's rule distribution.
func (r *Router) GetStats() Stats {
	return Stats{
		ExactRules:        len(r.exactMatches),
		PrefixRules:       len(r.prefixMatches),
		RegexRules:        len(r.patternMatches),
		TotalRules:        len(r.exactMatches) + len(r.prefixMatches) + len(r.patternMatches),
		AllowedHostsCount: len(r.allowedHosts),
		AllowAnyHost:      r.allowAnyHost,
	}
}
