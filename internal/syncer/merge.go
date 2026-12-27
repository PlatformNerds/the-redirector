package syncer

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/PlatformNerds/the-redirector/internal/config"
	"github.com/PlatformNerds/the-redirector/internal/lint"
	"github.com/PlatformNerds/the-redirector/internal/overlap"
	"github.com/PlatformNerds/the-redirector/internal/router"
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

// MergeConflict is a path that more than one source claims. The first source
// and rule are the ones that win.
type MergeConflict struct {
	Path       string   `json:"path"`
	Sources    []string `json:"sources"`
	RuleIDs    []string `json:"rule_ids"`
	Reason     string   `json:"reason"`
	Resolution string   `json:"resolution,omitempty"`
}

// LintError is returned when lint finds errors in the rules of a source, or
// in the merged result.
type LintError struct {
	Source  string   // "merged" if every source is fine on its own
	Sources []string // whose rules are involved
	Result  *lint.Result
}

func (e *LintError) Error() string {
	errs := e.Result.Errors()
	from := "source " + e.Source
	if e.Source == "merged" {
		from = "the merged rules of " + strings.Join(e.Sources, ", ")
	}
	return fmt.Sprintf("%d lint errors in %s, first: %s", len(errs), from, errs[0].Message)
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
		var lintErr *LintError
		if errors.As(err, &lintErr) {
			lintErr.Sources = report.sourcesOf(lintErr.Result.Errors())
		}
		return nil, err
	}
	report.TotalRules = len(merged.Rules)
	log.Info().Int("rules", len(merged.Rules)).Int("conflicts", len(report.Conflicts)).
		Int("warnings", len(report.Warnings)).Msg("Rules merged")
	return merged, nil
}

// sourcesOf returns the names of the sources whose rules the issues mention.
func (r *MergeReport) sourcesOf(issues []lint.Issue) []string {
	owner := map[string]string{}
	for _, source := range r.Sources {
		for _, id := range source.RuleIDs {
			owner[id] = source.Name
		}
	}
	var names []string
	for _, issue := range issues {
		for _, id := range append([]string{issue.RuleID}, issue.RuleIDs...) {
			if name := owner[id]; name != "" && !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	slices.Sort(names)
	return names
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
	return &LintError{Source: name, Sources: []string{name}, Result: result}
}

// fetch fetches a source within its timeout, even if the source ignores that.
func (s *Syncer) fetch(ctx context.Context, i int) (*config.Config, error) {
	type result struct {
		cfg *config.Config
		err error
	}
	src := s.sourceConfigs[i]
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, src.Timeout)
	defer cancel()

	done := make(chan result, 1)
	started := false
	select {
	case s.fetching[i] <- struct{}{}:
		started = true
		go func() {
			defer func() { <-s.fetching[i] }()
			cfg, err := s.sources[i].Fetch(ctx)
			done <- result{cfg, err}
		}()
	case <-ctx.Done():
	}

	var r result
	select {
	case r = <-done:
	case <-ctx.Done():
		r.err = ctx.Err()
	}
	if r.err == nil && r.cfg == nil {
		r.err = errors.New("source returned nil config without error")
	}
	if r.err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		if !started {
			r.err = fmt.Errorf("an earlier request is still hanging: %w", ctx.Err())
		} else if !errors.Is(r.err, context.DeadlineExceeded) {
			r.err = errors.Join(ctx.Err(), r.err) // some clients report other errors
		}
		r.err = fmt.Errorf("no answer within %s: %w", src.Timeout, r.err)
	}
	if s.metrics != nil {
		s.metrics.RecordFetch(src.Name, r.err, time.Since(start).Seconds())
	}
	return r.cfg, r.err
}

func (s *Syncer) contribution(i int) SourceContribution {
	c := s.sourceConfigs[i]
	return SourceContribution{Name: c.Name, Type: c.Type, Prefix: c.Prefix, FetchedAt: time.Now()}
}

// fetchAll fetches every source. One that fails, or whose rules have lint
// errors, is represented by its last good version.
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
		if r.err == nil {
			r.err = s.lint(name, r.cfg)
		}
		s.recordSource(i, r.err)
		if r.err != nil {
			contribution.Error = r.err.Error()
			log.Error().Err(r.err).Str("source", name).Msg("Source failed")
			if r.cfg = s.lastGood[i]; r.cfg == nil {
				missing = append(missing, fmt.Errorf("source %q: %w", name, r.err))
			} else {
				report.Warnings = append(report.Warnings, fmt.Sprintf("Source %q failed, using its last good version", name))
			}
		}
		if r.cfg != nil {
			contribution.RuleCount = len(r.cfg.Rules)
			s.lastGood[i] = r.cfg
		}
		configs[i] = r.cfg
		report.Sources = append(report.Sources, contribution)
	}
	if len(missing) > 0 {
		return nil, errors.Join(missing...)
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
		s.recordSource(i, err)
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
// unused ones. Sources are processed in the order in which they win, so the
// first rule for a path keeps it.
func (s *Syncer) merge(configs []*config.Config, report *MergeReport) (*config.Config, error) {
	order := s.byPriority()
	if s.cfg.Merge.ConflictResolution == ConflictFirst {
		slices.Sort(order)
	}
	// equal reports whether neither source is above the other.
	equal := func(a, b int) bool {
		return a == b || (s.cfg.Merge.ConflictResolution != ConflictFirst && s.sourceConfigs[a].Priority == s.sourceConfigs[b].Priority)
	}

	type owned struct {
		rule   config.Rule
		source int
	}
	var rules []owned
	for _, i := range order {
		if configs[i] == nil {
			continue
		}
		src := s.sourceConfigs[i]
		for _, rule := range configs[i].Rules {
			if src.Prefix != "" {
				rule.ID = src.Prefix + "/" + rule.ID
			}
			if !pathAllowed(src.AllowedPaths, &rule) {
				report.Warnings = append(report.Warnings, fmt.Sprintf(
					"Source %q rule %q path %q not in allowed paths, skipped", src.Name, rule.ID, rule.Match.Path+rule.Match.Pattern))
				continue
			}
			rules = append(rules, owned{rule, i})
		}
	}

	// IDs have to be unique. Sources without a prefix, or with the same one,
	// can use the same ID, which is then qualified with the source's name.
	count := make(map[string]int, len(rules))
	for _, r := range rules {
		count[r.rule.ID]++
	}
	used := make(map[string]bool, len(rules))
	for id, n := range count {
		used[id] = n == 1
	}
	for i := range rules {
		r := &rules[i].rule
		if count[r.ID] == 1 {
			continue
		}
		base := s.sourceConfigs[rules[i].source].Name + "/" + r.ID
		r.ID = base
		for n := 2; used[r.ID]; n++ {
			r.ID = fmt.Sprintf("%s-%d", base, n)
		}
		used[r.ID] = true
	}

	merged := &config.Config{Version: "1.0", Rules: []config.Rule{}}
	var sources []int // of the merged rules
	index := overlap.NewIndex()
	ids := map[string][]string{}
	for i := range rules {
		rule, source := &rules[i].rule, rules[i].source
		shape := overlap.Of(rule)
		winner := -1 // position of the first conflicting rule
		consider := func(j int) {
			if sources[j] != source && (winner < 0 || j < winner) && conflicting(index.Get(j), shape, equal(sources[j], source)) {
				winner = j
			}
		}
		index.Covering(shape, consider)
		if len(sources) > 0 && equal(sources[len(sources)-1], source) {
			index.CoveredBy(shape, consider)
		}
		if winner >= 0 {
			report.Conflicts = append(report.Conflicts, s.conflict(index.Get(winner).Rule, sources[winner], rule, source))
			continue
		}
		index.Add(shape)
		merged.Rules = append(merged.Rules, *rule)
		sources = append(sources, source)
		name := s.sourceConfigs[source].Name
		ids[name] = append(ids[name], rule.ID)
	}
	for j := range report.Sources {
		report.Sources[j].RuleIDs = ids[report.Sources[j].Name]
	}

	if s.cfg.Merge.ConflictResolution == ConflictError && len(report.Conflicts) > 0 {
		first := report.Conflicts[0]
		return nil, fmt.Errorf("merge failed: %d path conflicts detected, first: %s (%s): %s",
			len(report.Conflicts), first.Path, strings.Join(first.RuleIDs, ", "), first.Reason)
	}
	rankPriorities(merged.Rules, sources, equal)
	return merged, nil
}

// conflicting reports whether two teams compete for a path. a belongs to the
// source that wins. A specific rule and a broader one that includes its path
// can coexist if the specific one has the last word: always for a source of
// higher priority, or by the router's precedence between equal sources.
func conflicting(a, b overlap.Rule, equal bool) bool {
	switch {
	case a.SamePath(b):
		return true
	case !equal:
		return a.Covers(b)
	case a.Covers(b):
		return router.Compare(a.Rule, b.Rule) < 0
	default:
		return b.Covers(a) && router.Compare(b.Rule, a.Rule) < 0
	}
}

func (s *Syncer) conflict(winner *config.Rule, winnerSource int, loser *config.Rule, loserSource int) MergeConflict {
	name := func(i int) string { return s.sourceConfigs[i].Name }
	label := loser.Match.Path + loser.Match.Pattern
	if host := config.NormalizeHost(loser.Match.Host); host != "" {
		label = host + ":" + label
	}
	c := MergeConflict{
		Path:    label,
		Sources: []string{name(winnerSource), name(loserSource)},
		RuleIDs: []string{winner.ID, loser.ID},
		Reason: fmt.Sprintf("%s %q of source %q and %s %q of source %q match the same requests",
			winner.Match.Type, winner.Match.Path+winner.Match.Pattern, name(winnerSource),
			loser.Match.Type, loser.Match.Path+loser.Match.Pattern, name(loserSource)),
	}
	if s.cfg.Merge.ConflictResolution != ConflictError {
		c.Resolution = fmt.Sprintf("resolved by %s (source %q wins)", s.cfg.Merge.ConflictResolution, name(winnerSource))
	}
	return c
}

// rankPriorities makes the priority of the source count before the priority
// of the rule, which is all that the redirector knows. That also settles
// overlaps that cannot be detected, such as those of two regular expressions.
// The priorities are renumbered if the rules come from unequal sources.
func rankPriorities(rules []config.Rule, sources []int, equal func(a, b int) bool) {
	next := 0
	for end := len(rules); end > 0; { // from the lowest source up
		start := end - 1
		for start > 0 && equal(sources[start-1], sources[end-1]) {
			start--
		}
		if start == 0 && end == len(rules) {
			return
		}
		var priorities []int
		for _, rule := range rules[start:end] {
			priorities = append(priorities, rule.Priority)
		}
		slices.Sort(priorities)
		priorities = slices.Compact(priorities)
		for i := start; i < end; i++ {
			at, _ := slices.BinarySearch(priorities, rules[i].Priority)
			rules[i].Priority = next + at
		}
		next += len(priorities)
		end = start
	}
}

// pathAllowed reports whether everything the rule can match lies below one of
// the allowed paths. If that cannot be established, the answer is no.
func pathAllowed(allowed []string, rule *config.Rule) bool {
	return len(allowed) == 0 || slices.ContainsFunc(allowed, overlap.Of(rule).Below)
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
