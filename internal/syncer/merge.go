package syncer

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp/syntax"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/PlatformNerds/the-redirector/internal/config"
	"github.com/PlatformNerds/the-redirector/internal/lint"
)

// MergeReport describes the result of combining the sources.
type MergeReport struct {
	Sources    []SourceContribution `json:"sources"`
	TotalRules int                  `json:"total_rules"`
	Conflicts  []MergeConflict      `json:"conflicts,omitempty"`
	Warnings   []string             `json:"warnings,omitempty"`
	MergedAt   time.Time            `json:"merged_at"`
}

// SourceContribution tracks what a source contributed. Error is set if the
// last fetch failed; RuleCount then refers to the last good version, if any.
type SourceContribution struct {
	Name      string    `json:"name"`
	Type      string    `json:"type"`
	Prefix    string    `json:"prefix"`
	RuleCount int       `json:"rule_count"`
	RuleIDs   []string  `json:"rule_ids"`
	FetchedAt time.Time `json:"fetched_at"`
	Error     string    `json:"error,omitempty"`
}

// MergeConflict is a path that more than one source defines.
type MergeConflict struct {
	Path       string   `json:"path"`
	Sources    []string `json:"sources"`
	RuleIDs    []string `json:"rule_ids"`
	Resolution string   `json:"resolution,omitempty"`
}

// LintError is returned when lint finds errors in the rules of a source, or
// in the merged result.
type LintError struct {
	Source string
	Result *lint.Result
}

func (e *LintError) Error() string {
	return fmt.Sprintf("lint errors found in config from source %s (%d errors)", e.Source, len(e.Result.Errors()))
}

// fetchAndMerge fetches the sources and combines them. It returns rules only
// if every source is accounted for: leaving one out would silently delete its
// redirects everywhere.
func (s *Syncer) fetchAndMerge(ctx context.Context) (*config.Config, error) {
	report := &MergeReport{MergedAt: time.Now()}
	defer func() {
		s.mu.Lock()
		s.lastReport = report
		s.mu.Unlock()
	}()

	var configs []*config.Config
	var err error
	if s.cfg.Mode == ModeFailover {
		configs, err = s.fetchFirst(ctx, report)
	} else {
		configs, err = s.fetchAll(ctx, report)
	}
	if err != nil {
		return nil, err
	}

	merged, err := s.merge(configs, report)
	if err != nil {
		return nil, err
	}

	// Check the exact document that will be delivered.
	data, err := config.MarshalRules(merged)
	if err != nil {
		return nil, err
	}
	if merged, err = config.ParseRules(data); err != nil {
		return nil, fmt.Errorf("merged rules: %w", err)
	}
	if err := s.lint("merged", merged); err != nil {
		return nil, err
	}
	report.TotalRules = len(merged.Rules)
	log.Info().Int("rules", len(merged.Rules)).Int("conflicts", len(report.Conflicts)).
		Int("warnings", len(report.Warnings)).Msg("Rules merged")
	return merged, nil
}

func (s *Syncer) lint(name string, cfg *config.Config) error {
	result := lint.New(cfg).Lint()
	for _, issue := range result.Warnings() {
		log.Debug().Str("source", name).Str("rule", issue.RuleID).Msg(issue.Message)
	}
	if !result.HasErrors() {
		return nil
	}
	for _, issue := range result.Errors() {
		log.Error().Str("source", name).Str("rule", issue.RuleID).Msg(issue.Message)
	}
	if s.metrics != nil {
		s.metrics.RecordLintError(name)
	}
	return &LintError{Source: name, Result: result}
}

func (s *Syncer) fetch(ctx context.Context, i int) (*config.Config, error) {
	start := time.Now()
	cfg, err := s.sources[i].Fetch(ctx)
	if err == nil && cfg == nil {
		err = errors.New("source returned nil config without error")
	}
	if s.metrics != nil {
		s.metrics.RecordFetch(s.sourceConfigs[i].Name, err == nil, time.Since(start).Seconds())
	}
	return cfg, err
}

func (s *Syncer) contribution(i int) SourceContribution {
	c := s.sourceConfigs[i]
	return SourceContribution{Name: c.Name, Type: c.Type, Prefix: c.Prefix, FetchedAt: time.Now()}
}

// fetchAll fetches every source. One that fails is represented by its last
// good version.
func (s *Syncer) fetchAll(ctx context.Context, report *MergeReport) ([]*config.Config, error) {
	type result struct {
		cfg *config.Config
		err error
	}
	results := make([]chan result, len(s.sources))
	for i := range s.sources {
		results[i] = make(chan result, 1)
		go func() {
			cfg, err := s.fetch(ctx, i)
			results[i] <- result{cfg, err}
		}()
	}

	configs := make([]*config.Config, len(s.sources))
	var missing []error
	for i := range s.sources {
		r := <-results[i]
		contribution := s.contribution(i)
		name := contribution.Name
		if r.err != nil {
			contribution.Error = r.err.Error()
			log.Error().Err(r.err).Str("source", name).Msg("Failed to fetch from source")
			if r.cfg = s.lastGood[i]; r.cfg == nil {
				missing = append(missing, fmt.Errorf("source %q: %w", name, r.err))
			} else {
				report.Warnings = append(report.Warnings, fmt.Sprintf("Source %q failed, using its last good version", name))
			}
		}
		if r.cfg != nil {
			contribution.RuleCount = len(r.cfg.Rules)
		}
		configs[i] = r.cfg
		report.Sources = append(report.Sources, contribution)
	}
	if len(missing) > 0 {
		return nil, errors.Join(missing...)
	}
	for i, cfg := range configs {
		if err := s.lint(s.sourceConfigs[i].Name, cfg); err != nil {
			return nil, err
		}
		s.lastGood[i] = cfg
	}
	return configs, nil
}

// fetchFirst returns the first source, by descending priority, that delivers
// valid rules.
func (s *Syncer) fetchFirst(ctx context.Context, report *MergeReport) ([]*config.Config, error) {
	configs := make([]*config.Config, len(s.sources))
	var failures []error
	for _, i := range s.byPriority() {
		contribution := s.contribution(i)
		cfg, err := s.fetch(ctx, i)
		if err == nil {
			err = s.lint(contribution.Name, cfg)
		}
		if err != nil {
			contribution.Error = err.Error()
			report.Sources = append(report.Sources, contribution)
			failures = append(failures, fmt.Errorf("source %q: %w", contribution.Name, err))
			log.Warn().Err(err).Str("source", contribution.Name).Msg("Source failed, trying the next one")
			continue
		}
		contribution.RuleCount = len(cfg.Rules)
		report.Sources = append(report.Sources, contribution)
		configs[i] = cfg
		return configs, nil
	}
	return nil, fmt.Errorf("all sources failed: %w", errors.Join(failures...))
}

// byPriority returns source indexes, highest priority first. Sources of equal
// priority keep their order in the file.
func (s *Syncer) byPriority() []int {
	order := make([]int, len(s.sourceConfigs))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		return cmp.Compare(s.sourceConfigs[b].Priority, s.sourceConfigs[a].Priority)
	})
	return order
}

// merge combines the configs, which are indexed like the sources and nil for
// unused ones. The first source to claim a path keeps it, so the order of
// processing implements the conflict resolution.
func (s *Syncer) merge(configs []*config.Config, report *MergeReport) (*config.Config, error) {
	order := s.byPriority()
	if s.cfg.Merge.ConflictResolution == ConflictFirst {
		slices.Sort(order)
	}

	type claim struct {
		source int
		ruleID string
	}
	claims := map[string]claim{}
	merged := &config.Config{Version: "1.0", Rules: []config.Rule{}}
	for _, i := range order {
		if configs[i] == nil {
			continue
		}
		src := s.sourceConfigs[i]
		var ids []string
		for _, rule := range configs[i].Rules {
			if src.Prefix != "" {
				rule.ID = src.Prefix + "/" + rule.ID
			}
			if !pathAllowed(src.AllowedPaths, &rule) {
				report.Warnings = append(report.Warnings, fmt.Sprintf(
					"Source %q rule %q path %q not in allowed paths, skipped", src.Name, rule.ID, rule.Match.Path+rule.Match.Pattern))
				continue
			}
			key, label := conflictKey(&rule)
			if existing, taken := claims[key]; taken && existing.source != i {
				winner := s.sourceConfigs[existing.source].Name
				conflict := MergeConflict{
					Path:    label,
					Sources: []string{winner, src.Name},
					RuleIDs: []string{existing.ruleID, rule.ID},
				}
				if s.cfg.Merge.ConflictResolution != ConflictError {
					conflict.Resolution = fmt.Sprintf("resolved by %s (source %q wins)", s.cfg.Merge.ConflictResolution, winner)
				}
				report.Conflicts = append(report.Conflicts, conflict)
				continue
			} else if !taken {
				claims[key] = claim{i, rule.ID}
			}
			merged.Rules = append(merged.Rules, rule)
			ids = append(ids, rule.ID)
		}
		for j := range report.Sources {
			if report.Sources[j].Name == src.Name {
				report.Sources[j].RuleIDs = ids
			}
		}
	}

	if s.cfg.Merge.ConflictResolution == ConflictError && len(report.Conflicts) > 0 {
		first := report.Conflicts[0]
		return nil, fmt.Errorf("merge failed: %d path conflicts detected, first: %s (%s)",
			len(report.Conflicts), first.Path, strings.Join(first.RuleIDs, ", "))
	}
	return merged, nil
}

// conflictKey identifies what a rule matches, and names it for the report.
func conflictKey(rule *config.Rule) (key, label string) {
	label = rule.Match.Path
	if label == "" {
		label = rule.Match.Pattern
	}
	path := label
	if rule.Match.Type == config.MatchTypePrefix && len(path) > 1 {
		path = strings.TrimSuffix(path, "/")
	}
	host := strings.ToLower(rule.Match.Host)
	if host != "" {
		label = host + ":" + label
	}
	return string(rule.Match.Type) + "\x00" + host + "\x00" + path, label
}

// pathAllowed reports whether everything the rule can match lies below one of
// the allowed paths. If that cannot be established, the answer is no.
func pathAllowed(allowed []string, rule *config.Rule) bool {
	if len(allowed) == 0 {
		return true
	}
	return slices.ContainsFunc(allowed, func(base string) bool {
		below := strings.TrimRight(base, "/") + "/"
		switch rule.Match.Type {
		case config.MatchTypeRegex:
			return strings.HasPrefix(regexLiteralPrefix(rule.Match.Pattern), below)
		case config.MatchTypeGlob:
			literal := rule.Match.Pattern
			if i := strings.IndexAny(literal, "*?"); i >= 0 {
				return strings.HasPrefix(literal[:i], below)
			}
			return config.PrefixMatches(base, literal)
		default:
			return config.PrefixMatches(base, rule.Match.Path)
		}
	})
}

// regexLiteralPrefix returns the text that every match of an anchored pattern
// starts with.
func regexLiteralPrefix(pattern string) string {
	re, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil || re.Op != syntax.OpConcat || len(re.Sub) == 0 || re.Sub[0].Op != syntax.OpBeginText {
		return ""
	}
	var prefix strings.Builder
	for _, sub := range re.Sub[1:] {
		if sub.Op != syntax.OpLiteral || sub.Flags&syntax.FoldCase != 0 {
			break
		}
		prefix.WriteString(string(sub.Rune))
	}
	return prefix.String()
}

// LintSources fetches every source and returns its rules for a lint report.
func (s *Syncer) LintSources(ctx context.Context) ([]lint.SourceInput, error) {
	var out []lint.SourceInput
	for i, src := range s.sourceConfigs {
		cfg, err := s.fetch(ctx, i)
		if err != nil {
			return nil, fmt.Errorf("source %q: %w", src.Name, err)
		}
		out = append(out, lint.SourceInput{Name: src.Name, Prefix: src.Prefix, Priority: src.Priority, Config: cfg})
	}
	return out, nil
}
