// Command redirector-sync merges redirect rules from several sources and
// delivers them to redirector instances. It also lints rules.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/rs/zerolog/log"

	"github.com/PlatformNerds/the-redirector/internal/config"
	"github.com/PlatformNerds/the-redirector/internal/lint"
	"github.com/PlatformNerds/the-redirector/internal/logging"
	"github.com/PlatformNerds/the-redirector/internal/metrics"
	"github.com/PlatformNerds/the-redirector/internal/syncer"
)

// Set by the build
var (
	version   = "dev"
	buildTime = "unknown"
)

// ANSI color codes for lint output.
const (
	colorReset   = "\033[0m"
	colorRed     = "\033[31m"
	colorGreen   = "\033[32m"
	colorYellow  = "\033[33m"
	colorBlue    = "\033[34m"
	colorMagenta = "\033[35m"
	colorCyan    = "\033[36m"
	colorBold    = "\033[1m"
)

func main() {
	if err := run(); err != nil {
		if !errors.Is(err, errLint) {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		}
		os.Exit(1)
	}
}

// errLint means that lint found errors, which have been printed already.
var errLint = errors.New("lint errors")

func run() error {
	configPath := flag.String("config", "syncer.yaml", "Path to syncer configuration")
	oneShot := flag.Bool("one-shot", false, "Sync once and exit")
	dryRun := flag.Bool("dry-run", false, "Fetch and merge once, print the result, and exit")
	lintMode := flag.Bool("lint", false, "Lint the rules of all sources and exit")
	lintJSON := flag.Bool("lint-json", false, "Output lint results as JSON")
	lintQuiet := flag.Bool("lint-quiet", false, "Only show lint errors (no warnings)")
	lintConfig := flag.String("lint-config", "", "With -lint: lint this redirector config file or directory instead")
	showVersion := flag.Bool("version", false, "Print the version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Printf("redirector-sync %s (built %s)\n", version, buildTime)
		return nil
	}
	if *lintMode && *lintConfig != "" {
		return lintLocal(*lintConfig, *lintJSON, *lintQuiet)
	}

	cfg, err := syncer.LoadConfig(*configPath)
	if err != nil {
		return err
	}
	closeLog, err := logging.Setup(config.LoggingConfig{Level: cfg.LogLevel, Format: cfg.LogFormat})
	if err != nil {
		return err
	}
	defer func() { _ = closeLog() }()

	s, err := syncer.New(cfg, metrics.NewSyncerMetrics())
	if err != nil {
		return err
	}
	defer s.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, stop) // a second signal ends the process at once

	switch {
	case *lintMode:
		sources, err := s.LintSources(ctx)
		if err != nil {
			return err
		}
		return lintSources(sources, *lintJSON, *lintQuiet)
	case *dryRun:
		data, report, err := s.Preview(ctx)
		if err != nil {
			return err
		}
		for _, warning := range report.Warnings {
			log.Warn().Msg(warning)
		}
		_, err = os.Stdout.Write(data)
		return err
	case *oneShot:
		return s.Sync(ctx)
	}
	log.Info().Str("version", version).Int("sources", len(cfg.Sources)).Int("targets", len(cfg.Targets)).
		Stringer("interval", cfg.SyncInterval).Msg("redirector-sync starting")
	return s.Run(ctx)
}

func lintLocal(path string, asJSON, quiet bool) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	load := config.Load
	if info.IsDir() {
		load = config.LoadDirectory
	}
	cfg, err := load(path)
	if err != nil {
		return err
	}
	return printResult(lint.New(cfg).Lint(), asJSON, quiet)
}

func lintSources(sources []lint.SourceInput, asJSON, quiet bool) error {
	if len(sources) == 1 {
		return printResult(lint.New(sources[0].Config).Lint(), asJSON, quiet)
	}
	result := lint.NewMultiSource(sources).Lint()
	if asJSON {
		outputJSON(result)
	} else {
		outputMultiSourceText(result, quiet)
	}
	if result.HasErrors() {
		return errLint
	}
	return nil
}

func printResult(result *lint.Result, asJSON, quiet bool) error {
	if asJSON {
		outputJSON(result)
	} else {
		outputText(result, quiet)
	}
	if result.HasErrors() {
		return errLint
	}
	return nil
}

func outputJSON(result any) {
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	encoder.Encode(result)
}

func outputText(result *lint.Result, quiet bool) {
	fmt.Printf("%s%sThe Redirector - Config Linter%s\n", colorBold, colorBlue, colorReset)
	fmt.Printf("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━\n")
	fmt.Printf("Loaded %d rules\n\n", result.RulesCount)

	errors := result.Errors()
	warnings := result.Warnings()
	var infos []lint.Issue
	for _, issue := range result.Issues {
		if issue.Severity == lint.SeverityInfo {
			infos = append(infos, issue)
		}
	}

	if len(errors) > 0 {
		fmt.Printf("%s%s✗ ERRORS (%d)%s\n", colorBold, colorRed, len(errors), colorReset)
		fmt.Println("─────────────────────────────────────────────────────────────────")
		for _, issue := range errors {
			printIssue(issue)
		}
		fmt.Println()
	}

	if len(warnings) > 0 && !quiet {
		fmt.Printf("%s%s⚠ WARNINGS (%d)%s\n", colorBold, colorYellow, len(warnings), colorReset)
		fmt.Println("─────────────────────────────────────────────────────────────────")
		for _, issue := range warnings {
			printIssue(issue)
		}
		fmt.Println()
	}

	if len(infos) > 0 && !quiet {
		fmt.Printf("%s%sℹ SUGGESTIONS (%d)%s\n", colorBold, colorBlue, len(infos), colorReset)
		fmt.Println("─────────────────────────────────────────────────────────────────")
		for _, issue := range infos {
			printIssue(issue)
		}
		fmt.Println()
	}

	fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	if len(errors) == 0 && len(warnings) == 0 {
		fmt.Printf("%s%s✓ No issues found!%s\n", colorBold, colorGreen, colorReset)
	} else {
		fmt.Printf("Found: %s%d errors%s, %s%d warnings%s, %d suggestions\n",
			colorRed, len(errors), colorReset,
			colorYellow, len(warnings), colorReset,
			len(infos))
	}
}

func outputMultiSourceText(result *lint.MultiSourceResult, quiet bool) {
	fmt.Printf("%s%sThe Redirector - Multi-Team Config Linter%s\n", colorBold, colorBlue, colorReset)
	fmt.Printf("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━\n")

	fmt.Printf("Sources: %d | Total Rules: %d\n", len(result.Sources), result.TotalRules)
	for _, src := range result.Sources {
		fmt.Printf("  • %s%s%s: %d rules\n", colorCyan, src, colorReset, result.RulesPerSource[src])
	}
	fmt.Println()

	if len(result.Conflicts) > 0 {
		fmt.Printf("%s%s⚠ TEAM CONFLICTS (%d)%s\n", colorBold, colorRed, len(result.Conflicts), colorReset)
		fmt.Println("─────────────────────────────────────────────────────────────────")
		fmt.Println("These rules from different teams may conflict at runtime:")
		fmt.Println()

		for i, conflict := range result.Conflicts {
			fmt.Printf("  %s%d. %s%s\n", colorYellow, i+1, conflict.Description, colorReset)
			fmt.Printf("     Path: %s%s%s\n", colorMagenta, conflict.Path, colorReset)
			fmt.Printf("     Teams: %s\n", strings.Join(conflict.Sources, " vs "))
			fmt.Printf("     Rules: %s\n", strings.Join(conflict.RuleIDs, ", "))
			fmt.Printf("     Type: %s\n", conflict.MatchType)
			fmt.Println()
		}
	}

	errors := make([]lint.Issue, 0)
	warnings := make([]lint.Issue, 0)
	for _, issue := range result.Issues {
		switch issue.Severity {
		case lint.SeverityError:
			errors = append(errors, issue)
		case lint.SeverityWarning:
			warnings = append(warnings, issue)
		}
	}

	if len(errors) > 0 {
		fmt.Printf("%s%s✗ ERRORS (%d)%s\n", colorBold, colorRed, len(errors), colorReset)
		fmt.Println("─────────────────────────────────────────────────────────────────")
		for _, issue := range errors {
			printIssue(issue)
		}
		fmt.Println()
	}

	if len(warnings) > 0 && !quiet {
		fmt.Printf("%s%s⚠ WARNINGS (%d)%s\n", colorBold, colorYellow, len(warnings), colorReset)
		fmt.Println("─────────────────────────────────────────────────────────────────")
		for _, issue := range warnings {
			printIssue(issue)
		}
		fmt.Println()
	}

	fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	if len(result.Conflicts) == 0 && len(errors) == 0 && len(warnings) == 0 {
		fmt.Printf("%s%s✓ No conflicts or issues found between teams!%s\n", colorBold, colorGreen, colorReset)
	} else {
		fmt.Printf("Found: %s%d conflicts%s, %s%d errors%s, %s%d warnings%s\n",
			colorRed, len(result.Conflicts), colorReset,
			colorRed, len(errors), colorReset,
			colorYellow, len(warnings), colorReset)

		if len(result.Conflicts) > 0 {
			fmt.Printf("\n%sRecommendation:%s Teams should coordinate on conflicting paths or use\n", colorBold, colorReset)
			fmt.Printf("different path prefixes to avoid runtime conflicts.\n")
		}
	}
}

func printIssue(issue lint.Issue) {
	var color string
	switch issue.Severity {
	case lint.SeverityError:
		color = colorRed
	case lint.SeverityWarning:
		color = colorYellow
	case lint.SeverityInfo:
		color = colorBlue
	}

	ruleInfo := ""
	if issue.RuleID != "" {
		ruleInfo = fmt.Sprintf("[%s] ", issue.RuleID)
	}

	fmt.Printf("  %s%s%s%s\n", color, ruleInfo, issue.Message, colorReset)

	if issue.Suggestion != "" {
		fmt.Printf("    %s→ %s%s\n", colorGreen, issue.Suggestion, colorReset)
	}
}
