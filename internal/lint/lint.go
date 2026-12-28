// Package lint provides configuration validation and analysis.
package lint

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/PlatformNerds/the-redirector/internal/config"
	"github.com/PlatformNerds/the-redirector/internal/overlap"
)

// Severity indicates the severity of an issue.
type Severity string

const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
	SeverityInfo    Severity = "info"
)

// Issue represents a linting issue.
type Issue struct {
	Severity   Severity `json:"severity"`
	RuleID     string   `json:"rule_id,omitempty"`
	RuleIDs    []string `json:"rule_ids,omitempty"` // all rules of a loop
	File       string   `json:"file,omitempty"`
	Line       int      `json:"line,omitempty"`
	Message    string   `json:"message"`
	Suggestion string   `json:"suggestion,omitempty"`
}

// Result contains all linting results.
type Result struct {
	Issues     []Issue `json:"issues"`
	RulesCount int     `json:"rules_count"`
	FilesCount int     `json:"files_count"`
}

// HasErrors returns true if there are any error-severity issues.
func (r *Result) HasErrors() bool {
	for _, issue := range r.Issues {
		if issue.Severity == SeverityError {
			return true
		}
	}
	return false
}

// Errors returns only error-severity issues.
func (r *Result) Errors() []Issue {
	var errors []Issue
	for _, issue := range r.Issues {
		if issue.Severity == SeverityError {
			errors = append(errors, issue)
		}
	}
	return errors
}

// Warnings returns only warning-severity issues.
func (r *Result) Warnings() []Issue {
	var warnings []Issue
	for _, issue := range r.Issues {
		if issue.Severity == SeverityWarning {
			warnings = append(warnings, issue)
		}
	}
	return warnings
}

// Linter validates and analyzes configuration.
type Linter struct {
	cfg *config.Config
}

// New creates a new linter.
func New(cfg *config.Config) *Linter {
	return &Linter{cfg: cfg}
}

// Lint runs all checks and returns the result.
func (l *Linter) Lint() *Result {
	result := &Result{
		Issues:     []Issue{},
		RulesCount: len(l.cfg.Rules),
	}

	// Run all checks
	result.Issues = append(result.Issues, l.checkDuplicateIDs()...)
	result.Issues = append(result.Issues, l.checkOverlappingPatterns()...)
	result.Issues = append(result.Issues, l.checkGreedyPatterns()...)
	result.Issues = append(result.Issues, l.checkRegexPerformance()...)
	result.Issues = append(result.Issues, l.checkUnreachableRules()...)
	result.Issues = append(result.Issues, l.checkMissingDefaults()...)
	result.Issues = append(result.Issues, l.checkCircularRedirects()...)

	// Sort issues by severity
	sort.SliceStable(result.Issues, func(i, j int) bool {
		severityOrder := map[Severity]int{
			SeverityError:   0,
			SeverityWarning: 1,
			SeverityInfo:    2,
		}
		return severityOrder[result.Issues[i].Severity] < severityOrder[result.Issues[j].Severity]
	})

	return result
}

// checkDuplicateIDs finds rules with duplicate IDs.
func (l *Linter) checkDuplicateIDs() []Issue {
	var issues []Issue
	seen := make(map[string]int) // ID -> first occurrence index

	for i, rule := range l.cfg.Rules {
		if firstIdx, exists := seen[rule.ID]; exists {
			issues = append(issues, Issue{
				Severity: SeverityError,
				RuleID:   rule.ID,
				Message:  fmt.Sprintf("Duplicate rule ID '%s' (first seen at index %d)", rule.ID, firstIdx),
			})
		} else {
			seen[rule.ID] = i
		}
	}

	return issues
}

// checkOverlappingPatterns finds rules that may match the same paths.
func (l *Linter) checkOverlappingPatterns() []Issue {
	var issues []Issue
	index := overlap.NewIndex()
	for i := range l.cfg.Rules {
		rule := overlap.Of(&l.cfg.Rules[i])
		var candidates []int
		collect := func(j int) { candidates = append(candidates, j) }
		index.Covering(rule, collect)
		index.CoveredBy(rule, collect)
		slices.Sort(candidates)
		for _, j := range slices.Compact(candidates) {
			earlier := l.cfg.Rules[j]
			// Only warn if priorities are the same
			if earlier.Priority != rule.Priority {
				continue
			}
			if reason := l.detectOverlap(earlier, *rule.Rule); reason != "" {
				issues = append(issues, Issue{
					Severity:   SeverityWarning,
					RuleID:     earlier.ID,
					Message:    fmt.Sprintf("Rule '%s' may overlap with '%s': %s", earlier.ID, rule.ID, reason),
					Suggestion: "Consider setting different priorities to control matching order",
				})
			}
		}
		index.Add(rule)
	}
	return issues
}

// detectOverlap checks if two rules may match the same paths.
func (l *Linter) detectOverlap(r1, r2 config.Rule) string {
	// A rule for a host takes precedence over one for all hosts.
	if config.NormalizeHost(r1.Match.Host) != config.NormalizeHost(r2.Match.Host) {
		return ""
	}
	// Exact matches don't overlap unless identical
	if r1.Match.Type == config.MatchTypeExact && r2.Match.Type == config.MatchTypeExact {
		if r1.Match.Path == r2.Match.Path {
			return fmt.Sprintf("Both match exact path '%s'", r1.Match.Path)
		}
		return ""
	}

	// Prefix overlaps
	if r1.Match.Type == config.MatchTypePrefix && r2.Match.Type == config.MatchTypePrefix {
		if config.PrefixMatches(r2.Match.Path, r1.Match.Path) {
			return fmt.Sprintf("Prefix '%s' is contained in '%s'", r2.Match.Path, r1.Match.Path)
		}
		if config.PrefixMatches(r1.Match.Path, r2.Match.Path) {
			return fmt.Sprintf("Prefix '%s' is contained in '%s'", r1.Match.Path, r2.Match.Path)
		}
	}

	// Prefix vs exact
	if r1.Match.Type == config.MatchTypePrefix && r2.Match.Type == config.MatchTypeExact {
		if config.PrefixMatches(r1.Match.Path, r2.Match.Path) {
			return fmt.Sprintf("Prefix '%s' matches exact path '%s'", r1.Match.Path, r2.Match.Path)
		}
	}
	if r2.Match.Type == config.MatchTypePrefix && r1.Match.Type == config.MatchTypeExact {
		if config.PrefixMatches(r2.Match.Path, r1.Match.Path) {
			return fmt.Sprintf("Prefix '%s' matches exact path '%s'", r2.Match.Path, r1.Match.Path)
		}
	}

	// Glob catch-all overlaps
	for _, pair := range [][2]config.Rule{{r1, r2}, {r2, r1}} {
		glob, other := pair[0].Match, pair[1].Match
		base, found := strings.CutSuffix(glob.Pattern, "/**")
		if glob.Type == config.MatchTypeGlob && found && (base == "" || config.PrefixMatches(base, other.Path+other.Pattern)) {
			return fmt.Sprintf("Glob pattern '%s' may catch paths meant for other rules", glob.Pattern)
		}
	}

	return ""
}

// checkGreedyPatterns finds overly greedy patterns.
func (l *Linter) checkGreedyPatterns() []Issue {
	var issues []Issue

	for _, rule := range l.cfg.Rules {
		switch rule.Match.Type {
		case config.MatchTypeGlob:
			if rule.Match.Pattern == "/**" || rule.Match.Pattern == "/*" {
				if rule.Priority >= 0 && rule.Match.Host == "" {
					issues = append(issues, Issue{
						Severity:   SeverityWarning,
						RuleID:     rule.ID,
						Message:    fmt.Sprintf("Greedy glob pattern '%s' will match many paths", rule.Match.Pattern),
						Suggestion: "Set a negative priority (e.g., -100) to ensure it's evaluated last",
					})
				}
			}

		case config.MatchTypeRegex:
			if strings.HasPrefix(rule.Match.Pattern, ".*") || rule.Match.Pattern == ".*" {
				issues = append(issues, Issue{
					Severity:   SeverityWarning,
					RuleID:     rule.ID,
					Message:    "Pattern starting with '.*' is greedy and slow",
					Suggestion: "Anchor with ^ or use a more specific prefix",
				})
			}

		case config.MatchTypePrefix:
			if rule.Match.Path == "/" && rule.Match.Host == "" && rule.Priority >= 0 {
				issues = append(issues, Issue{
					Severity:   SeverityWarning,
					RuleID:     rule.ID,
					Message:    "Prefix '/' matches all paths",
					Suggestion: "Set a negative priority to ensure it's evaluated last",
				})
			}
		}
	}

	return issues
}

// checkRegexPerformance analyzes regex patterns. Go's regexp runs in linear
// time, so there is no catastrophic backtracking to look for.
func (l *Linter) checkRegexPerformance() []Issue {
	var issues []Issue

	for _, rule := range l.cfg.Rules {
		if rule.Match.Type != config.MatchTypeRegex {
			continue
		}

		pattern := rule.Match.Pattern

		// Check for unanchored patterns
		if !strings.HasPrefix(pattern, "^") && !strings.HasPrefix(pattern, "/") {
			issues = append(issues, Issue{
				Severity:   SeverityInfo,
				RuleID:     rule.ID,
				Message:    "Pattern is not anchored to start",
				Suggestion: "Add ^ to anchor pattern and improve performance",
			})
		}

		// Check for inefficient character classes
		if strings.Contains(pattern, "[^/]*") {
			// This is actually good, but let's suggest it for .*
			continue
		}
		if strings.Contains(pattern, ".*") && !strings.Contains(pattern, "[^/]") {
			issues = append(issues, Issue{
				Severity:   SeverityInfo,
				RuleID:     rule.ID,
				Message:    "Pattern uses '.*' which matches across path segments",
				Suggestion: "Use '[^/]*' to match within a single path segment",
			})
		}

		// Check pattern complexity
		if len(pattern) > 100 {
			issues = append(issues, Issue{
				Severity:   SeverityInfo,
				RuleID:     rule.ID,
				Message:    fmt.Sprintf("Pattern is very long (%d chars)", len(pattern)),
				Suggestion: "Consider breaking into multiple simpler rules",
			})
		}
	}

	return issues
}

// checkUnreachableRules finds exact rules that a rule of higher priority hides.
// At equal priority the router prefers the exact one.
func (l *Linter) checkUnreachableRules() []Issue {
	var issues []Issue
	broad := overlap.NewIndex()
	for i := range l.cfg.Rules {
		if l.cfg.Rules[i].Match.Type != config.MatchTypeExact {
			broad.Add(overlap.Of(&l.cfg.Rules[i]))
		}
	}
	for i := range l.cfg.Rules {
		rule := &l.cfg.Rules[i]
		if rule.Match.Type != config.MatchTypeExact {
			continue
		}
		shape := overlap.Of(rule)
		broad.Covering(shape, func(j int) {
			if other := broad.Get(j); other.Priority > rule.Priority && other.Covers(shape) {
				issues = append(issues, Issue{
					Severity:   SeverityWarning,
					RuleID:     rule.ID,
					Message:    fmt.Sprintf("Rule '%s' may be unreachable - shadowed by '%s'", rule.ID, other.ID),
					Suggestion: fmt.Sprintf("Rule '%s' matches path '%s' first", other.ID, rule.Match.Path),
				})
			}
		})
	}
	return issues
}

// checkMissingDefaults finds rules that might benefit from defaults.
func (l *Linter) checkMissingDefaults() []Issue {
	var issues []Issue

	// Count rules without explicit status
	noStatus := 0
	for _, rule := range l.cfg.Rules {
		if rule.Redirect.Status == 0 {
			noStatus++
		}
	}

	if noStatus > 0 && l.cfg.Defaults.StatusCode == 0 {
		issues = append(issues, Issue{
			Severity:   SeverityInfo,
			Message:    fmt.Sprintf("%d rules have no explicit status code and no default is set", noStatus),
			Suggestion: "Set defaults.status_code in your config",
		})
	}

	return issues
}

// generateRegexSamples produces sample paths from a regex pattern by
// replacing common capture groups with representative values.
func generateRegexSamples(pattern string) []string {
	// Strip anchors for replacement
	p := strings.TrimPrefix(pattern, "^")
	p = strings.TrimSuffix(p, "$")

	// Replace common capture group patterns with sample values
	replacements := []struct {
		re   *regexp.Regexp
		repl string
	}{
		{regexp.MustCompile(`\(\\d\+\)`), "123"},
		{regexp.MustCompile(`\(\[^/\]\+\)`), "sample"},
		{regexp.MustCompile(`\(\[^/\]\*\)`), "sample"},
		{regexp.MustCompile(`\(\.\+\)`), "test/path"},
		{regexp.MustCompile(`\(\.\*\)`), "test"},
		{regexp.MustCompile(`\(\.\+\?\)`), "t"},
		{regexp.MustCompile(`\(\.\*\?\)`), "t"},
		{regexp.MustCompile(`\\d\+`), "123"},
		{regexp.MustCompile(`\[^/\]\+`), "sample"},
		{regexp.MustCompile(`\[^/\]\*`), "sample"},
		{regexp.MustCompile(`\.\+`), "test/path"},
		{regexp.MustCompile(`\.\*`), "test"},
	}

	sample := p
	for _, r := range replacements {
		sample = r.re.ReplaceAllString(sample, r.repl)
	}

	// Ensure it starts with /
	if !strings.HasPrefix(sample, "/") {
		sample = "/" + sample
	}

	return []string{sample}
}

// generateGlobSamples produces sample paths from a glob pattern.
func generateGlobSamples(pattern string) []string {
	sample := pattern
	sample = strings.ReplaceAll(sample, "**", "sub/path")
	sample = strings.ReplaceAll(sample, "*", "sample")
	sample = strings.ReplaceAll(sample, "?", "x")

	if !strings.HasPrefix(sample, "/") {
		sample = "/" + sample
	}

	return []string{sample}
}

// SourceInput represents a config source for multi-source linting.
type SourceInput struct {
	Name     string         // e.g., "marketing", "engineering"
	Prefix   string         // e.g., "marketing", "eng"
	Priority int            // Higher priority wins in conflict resolution
	Config   *config.Config // The loaded config
}

// MultiSourceConflict represents a conflict between two sources.
type MultiSourceConflict struct {
	Path        string   `json:"path"`
	Sources     []string `json:"sources"`
	RuleIDs     []string `json:"rule_ids"`
	MatchType   string   `json:"match_type"` // "exact" or "overlap"
	Description string   `json:"description"`
}

// MultiSourceResult contains the result of multi-source linting.
type MultiSourceResult struct {
	Sources        []string              `json:"sources"`
	TotalRules     int                   `json:"total_rules"`
	Conflicts      []MultiSourceConflict `json:"conflicts"`
	Issues         []Issue               `json:"issues"`
	RulesPerSource map[string]int        `json:"rules_per_source"`
}

// HasConflicts returns true if there are any conflicts.
func (r *MultiSourceResult) HasConflicts() bool {
	return len(r.Conflicts) > 0
}

// HasErrors returns true if there are any error-severity issues.
func (r *MultiSourceResult) HasErrors() bool {
	for _, issue := range r.Issues {
		if issue.Severity == SeverityError {
			return true
		}
	}
	return r.HasConflicts()
}

// MultiSourceLinter validates multiple config sources for conflicts.
type MultiSourceLinter struct {
	sources []SourceInput
}

// NewMultiSource creates a linter for multiple config sources.
func NewMultiSource(sources []SourceInput) *MultiSourceLinter {
	return &MultiSourceLinter{sources: sources}
}

// Lint checks all sources for conflicts and issues.
func (m *MultiSourceLinter) Lint() *MultiSourceResult {
	result := &MultiSourceResult{
		Sources:        make([]string, 0, len(m.sources)),
		RulesPerSource: make(map[string]int),
	}

	// Collect source names and rule counts
	for _, src := range m.sources {
		result.Sources = append(result.Sources, src.Name)
		result.RulesPerSource[src.Name] = len(src.Config.Rules)
		result.TotalRules += len(src.Config.Rules)
	}

	// Lint each source individually
	for _, src := range m.sources {
		linter := New(src.Config)
		srcResult := linter.Lint()

		// Prefix issues with source name
		for _, issue := range srcResult.Issues {
			issue.Message = fmt.Sprintf("[%s] %s", src.Name, issue.Message)
			if issue.RuleID != "" && src.Prefix != "" {
				issue.RuleID = src.Prefix + "/" + issue.RuleID
			}
			result.Issues = append(result.Issues, issue)
		}
	}

	// Check for cross-source conflicts
	result.Conflicts = m.checkCrossSourceConflicts()

	return result
}

// checkCrossSourceConflicts finds rules of different sources that match the
// same requests.
func (m *MultiSourceLinter) checkCrossSourceConflicts() []MultiSourceConflict {
	conflicts := []MultiSourceConflict{}
	index := overlap.NewIndex()
	var owners []int
	id := func(source int, rule overlap.Rule) string {
		if prefix := m.sources[source].Prefix; prefix != "" {
			return prefix + "/" + rule.ID
		}
		return rule.ID
	}
	for s, src := range m.sources {
		for i := range src.Config.Rules {
			rule := overlap.Of(&src.Config.Rules[i])
			var others []int
			collect := func(j int) {
				if owners[j] != s {
					others = append(others, j)
				}
			}
			index.Covering(rule, collect)
			index.CoveredBy(rule, collect)
			slices.Sort(others)
			for _, j := range slices.Compact(others) {
				other := index.Get(j)
				a, b := other.Match.Path+other.Match.Pattern, rule.Match.Path+rule.Match.Pattern
				c := MultiSourceConflict{
					Path:        a + " vs " + b,
					Sources:     []string{m.sources[owners[j]].Name, src.Name},
					RuleIDs:     []string{id(owners[j], other), id(s, rule)},
					MatchType:   "overlap",
					Description: fmt.Sprintf("%s '%s' and %s '%s' match the same paths", other.Match.Type, a, rule.Match.Type, b),
				}
				if other.SamePath(rule) {
					c.Path, c.MatchType = b, "exact"
					c.Description = fmt.Sprintf("Multiple teams define rules for the same path '%s'", b)
				}
				conflicts = append(conflicts, c)
			}
			index.Add(rule)
			owners = append(owners, s)
		}
	}
	return conflicts
}
