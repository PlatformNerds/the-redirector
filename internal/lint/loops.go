package lint

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/PlatformNerds/the-redirector/internal/config"
	"github.com/PlatformNerds/the-redirector/internal/router"
)

// maxRedirects is how many redirects browsers follow before they give up.
const maxRedirects = 20

// checkCircularRedirects follows the redirects for sample requests to each
// rule, using the router itself, until they leave this service. Requests for
// exact and prefix rules are certain to occur, so their loops are errors. For
// regex and glob rules the samples are guesses, so theirs are warnings.
func (l *Linter) checkCircularRedirects() []Issue {
	routes, err := router.New(l.cfg.Rules)
	if err != nil {
		return nil
	}
	hosts := make(map[string]bool)
	for i := range l.cfg.Rules {
		if host := config.NormalizeHost(l.cfg.Rules[i].Match.Host); host != "" {
			hosts[host] = true
		}
	}

	var issues []Issue
	seen := make(map[string]bool)
	for _, guess := range []bool{false, true} {
		for i := range l.cfg.Rules {
			rule := &l.cfg.Rules[i]
			isPattern := rule.Match.Type == config.MatchTypeRegex || rule.Match.Type == config.MatchTypeGlob
			if isPattern != guess || !rule.Redirect.IsRedirect() {
				continue
			}
			if _, _, local := follow(rule.Redirect.GetLocation(), "", hosts); !local {
				continue
			}
			for _, path := range samplePaths(rule) {
				loop := findLoop(routes, hosts, rule, path)
				if loop == nil || seen[loopKey(loop)] {
					continue
				}
				seen[loopKey(loop)] = true
				issues = append(issues, loopIssue(rule, path, loop, guess))
			}
		}
	}
	return issues
}

func loopIssue(rule *config.Rule, path string, loop []string, guess bool) Issue {
	issue := Issue{
		Severity:   SeverityError,
		RuleID:     loop[0],
		RuleIDs:    loop[:len(loop)-1],
		Message:    "Circular redirect detected: " + strings.Join(loop, " -> "),
		Suggestion: "Remove one rule from the chain or change a destination to break the cycle",
	}
	switch {
	case guess:
		issue.Severity = SeverityWarning
		issue.Message = fmt.Sprintf("Potential circular redirect: %s (sample path: '%s')", strings.Join(loop, " -> "), path)
		issue.Suggestion = "Verify the destination does not fall within the rule's match pattern"
	case len(loop) == 2 && loop[0] == rule.ID && rule.Redirect.PreservePath:
		issue.Message = fmt.Sprintf("Prefix rule '%s' with preserve_path creates a self-loop: match '%s' redirects to '%s'",
			rule.ID, rule.Match.Path, rule.Redirect.GetLocation())
		issue.Suggestion = "Change the destination to a path outside the match prefix, or disable preserve_path"
	}
	return issue
}

// samplePaths returns requests that the rule matches.
func samplePaths(rule *config.Rule) []string {
	switch rule.Match.Type {
	case config.MatchTypeRegex:
		return generateRegexSamples(rule.Match.Pattern)
	case config.MatchTypeGlob:
		return generateGlobSamples(rule.Match.Pattern)
	case config.MatchTypePrefix:
		return []string{rule.Match.Path, strings.TrimSuffix(rule.Match.Path, "/") + "/sample"}
	}
	return []string{rule.Match.Path}
}

// findLoop follows the redirects for a request to rule. It returns the IDs of
// the rules in the loop, with the first one repeated at the end, or nil.
func findLoop(routes *router.Router, hosts map[string]bool, rule *config.Rule, path string) []string {
	type request struct{ host, path string }
	at := request{config.NormalizeHost(rule.Match.Host), path}
	visited := make(map[request]int)
	var ids []string
	for len(ids) <= maxRedirects {
		match, captures := routes.Match(at.host, at.path)
		if match == nil || !match.Redirect.IsRedirect() {
			return nil
		}
		if len(ids) == 0 && match.ID != rule.ID {
			return nil // another rule handles this request
		}
		if first, again := visited[at]; again {
			return append(ids[first:], match.ID)
		}
		visited[at] = len(ids)
		ids = append(ids, match.ID)

		location, err := match.Location(at.path, captures, "")
		if err != nil {
			return nil
		}
		host, next, local := follow(location, at.host, hosts)
		if !local {
			return nil
		}
		at = request{host, next}
	}
	// Each request differs from the ones before, for example because the path
	// grows. Report the rules that repeat.
	last := ids[len(ids)-1]
	for i := len(ids) - 2; i >= 0; i-- {
		if ids[i] == last {
			return ids[i:]
		}
	}
	return nil
}

// follow returns the request that a browser makes for a Location that it got
// from host. local is false if the request goes elsewhere: to a host that no
// rule names.
func follow(location, host string, hosts map[string]bool) (string, string, bool) {
	u, err := url.Parse(location)
	if err != nil || u.Opaque != "" || (u.Host == "" && u.Scheme != "") {
		return "", "", false
	}
	if u.Host != "" {
		if host = config.NormalizeHost(u.Host); !hosts[host] {
			return "", "", false
		}
	}
	return host, "/" + strings.TrimPrefix(u.Path, "/"), true
}

// loopKey identifies a loop, whichever of its rules it was found from.
func loopKey(loop []string) string {
	ids := slices.Clone(loop[:len(loop)-1])
	slices.Sort(ids)
	return strings.Join(ids, "\x00")
}
