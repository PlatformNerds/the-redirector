package config

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// ShortFormRule represents a compact rule definition.
// Supports formats:
//   - "/old -> https://new.com"
//   - "/old -> https://new.com [301]"
//   - "/old -> https://new.com [301, preserve_path]"
//   - "/old -> https://new.com [preserve_path, preserve_query]"
type ShortFormRule struct {
	Source        string
	Destination   string
	Status        int
	PreservePath  bool
	PreserveQuery bool
	Host          string
}

// shortFormRegex parses: /path -> https://dest [options]
var shortFormRegex = regexp.MustCompile(`^(.+?)\s*->\s*(\S+)(?:\s*\[([^\]]+)\])?$`)

// ParseShortForm parses a short-form rule string.
// Examples:
//   - "/old -> https://new.com"
//   - "/old -> https://new.com [301]"
//   - "/old -> https://new.com [301, preserve_path]"
//   - "old.com:/path -> https://new.com [301]"
func ParseShortForm(line string) (*ShortFormRule, error) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return nil, nil // Skip empty lines and comments
	}

	matches := shortFormRegex.FindStringSubmatch(line)
	if matches == nil {
		return nil, fmt.Errorf("invalid short-form rule: %s", line)
	}

	rule := &ShortFormRule{
		Source:      strings.TrimSpace(matches[1]),
		Destination: strings.TrimSpace(matches[2]),
		Status:      301, // Default
	}

	if err := rule.splitHost(); err != nil {
		return nil, err
	}
	if matches[3] != "" {
		if err := rule.applyOptions(strings.Split(matches[3], ",")); err != nil {
			return nil, err
		}
	}
	return rule, nil
}

// splitHost moves the host of a "host:/path" source into its own field.
func (s *ShortFormRule) splitHost() error {
	if strings.HasPrefix(s.Source, "/") || strings.HasPrefix(s.Source, "^") {
		return nil
	}
	if strings.Contains(s.Source, "://") {
		return fmt.Errorf("source %q must be /path or host:/path, without http://", s.Source)
	}
	if host, path, ok := strings.Cut(s.Source, ":"); ok && host != "" && !strings.Contains(host, "/") {
		s.Host, s.Source = host, path
	}
	return nil
}

func (s *ShortFormRule) applyOptions(options []string) error {
	for _, opt := range options {
		switch opt = strings.ToLower(strings.TrimSpace(opt)); opt {
		case "":
		case "preserve_path", "preservepath":
			s.PreservePath = true
		case "preserve_query", "preservequery":
			s.PreserveQuery = true
		default:
			status, err := strconv.Atoi(opt)
			if err != nil || status < 200 || status >= 600 {
				return fmt.Errorf("unknown option %q in rule for %s", opt, s.Source)
			}
			s.Status = status
		}
	}
	return nil
}

// ToRule converts a ShortFormRule to a full Rule.
func (s *ShortFormRule) ToRule(id string) Rule {
	match := Match{Host: s.Host}
	switch {
	case strings.HasPrefix(s.Source, "^") || strings.Contains(s.Source, "("):
		match.Type, match.Pattern = MatchTypeRegex, s.Source
	case strings.Contains(s.Source, "*"):
		match.Type, match.Pattern = MatchTypeGlob, s.Source
	case s.Source == "/" && s.PreservePath: // a whole host
		match.Type, match.Path = MatchTypePrefix, s.Source
	case strings.HasSuffix(s.Source, "/") && len(s.Source) > 1:
		match.Type, match.Path = MatchTypePrefix, s.Source
	default:
		match.Type, match.Path = MatchTypeExact, s.Source
	}

	redirect := Redirect{Status: s.Status, To: s.Destination, PreservePath: s.PreservePath}
	if s.PreserveQuery { // otherwise inherit defaults.preserve_query
		redirect.PreserveQuery = &s.PreserveQuery
	}
	return Rule{ID: id, Match: match, Redirect: redirect}
}

// ParseCSVLine parses a CSV rule line.
// Formats:
//   - "origin,destination"
//   - "origin,destination,status"
//   - "origin,destination,status,options..."
//
// Options can be: preserve_path, preserve_query
// Example: "/old,https://new.com,301,preserve_path"
func ParseCSVLine(line string) (*ShortFormRule, error) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return nil, nil // Skip empty lines and comments
	}

	// Split by comma, but be careful with URLs containing commas (rare but possible)
	parts := strings.Split(line, ",")
	if len(parts) < 2 {
		return nil, fmt.Errorf("CSV line must have at least origin and destination: %s", line)
	}

	rule := &ShortFormRule{
		Source:      strings.TrimSpace(parts[0]),
		Destination: strings.TrimSpace(parts[1]),
		Status:      301, // Default
	}

	if err := rule.splitHost(); err != nil {
		return nil, err
	}
	if err := rule.applyOptions(parts[2:]); err != nil {
		return nil, err
	}
	return rule, nil
}

// LoadCSVFile loads rules from a CSV file. Environment variables are not
// expanded in CSV files.
func LoadCSVFile(path string) ([]Rule, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("opening CSV file: %w", err)
	}
	defer file.Close()
	return parseCSV(file)
}

func parseCSV(in io.Reader) ([]Rule, error) {
	var rules []Rule
	scanner := bufio.NewScanner(in)
	for lineNum := 1; scanner.Scan(); lineNum++ {
		short, err := ParseCSVLine(scanner.Text())
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", lineNum, err)
		}
		if short == nil {
			continue // empty line or comment
		}
		rule := short.ToRule(generateRuleID(short.Host, short.Source, lineNum))
		rule.generatedID = true
		rules = append(rules, rule)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("reading CSV: %w", err)
	}
	return rules, nil
}

// generateRuleID creates a readable rule ID from the host and source path.
func generateRuleID(host, source string, lineNum int) string {
	id := strings.NewReplacer("/", "-", "*", "x", "^", "", "$", "", "(", "", ")", "").
		Replace(strings.TrimPrefix(source, "/"))
	if host != "" {
		id = strings.TrimSuffix(host+"-"+id, "-")
	}
	if id == "" {
		id = fmt.Sprintf("rule-%d", lineNum)
	}
	return id
}

// UnmarshalYAML accepts a full rule mapping or a short-form string.
func (r *Rule) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.ScalarNode {
		short, err := ParseShortForm(value.Value)
		if err != nil {
			return err
		}
		if short == nil {
			return errors.New("empty rule")
		}
		*r = short.ToRule(generateRuleID(short.Host, short.Source, value.Line))
		r.generatedID = true
		return nil
	}
	type rawRule Rule // avoid recursion
	return value.Decode((*rawRule)(r))
}
