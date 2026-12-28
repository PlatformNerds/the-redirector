package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// Load reads a local configuration file, expanding ${VAR} and ${VAR:-default}
// and resolving rules_include.
func Load(path string) (*Config, error) {
	cfg, _, err := readFile(path)
	if err != nil {
		return nil, err
	}
	return finish(cfg)
}

// ParseBytes parses configuration that came from a remote source. Environment
// variables are never expanded and rules_include is rejected, because whoever
// writes the remote content must not be able to read this process's secrets or
// files. An empty rule set is rejected so that a truncated source cannot wipe
// all redirects.
func ParseBytes(data []byte) (*Config, error) {
	var cfg Config
	if err := decode(data, &cfg, false); err != nil {
		return nil, err
	}
	if len(cfg.RulesInclude) > 0 {
		return nil, errors.New("rules_include is only supported in local config files")
	}
	if len(cfg.Rules) == 0 {
		return nil, errors.New("no rules defined")
	}
	for i := range cfg.Rules {
		if ref := cfg.Rules[i].envReference(); ref != "" {
			return nil, fmt.Errorf("rule %s: environment variables such as %s are not expanded in remote or pushed configuration; write the value out, or fill it in before publishing", cfg.Rules[i].ID, ref)
		}
	}
	return finish(&cfg)
}

// ParseRules is ParseBytes for input that may only carry rules, their defaults
// and a version. Any other section is an error rather than being ignored.
func ParseRules(data []byte) (*Config, error) {
	var cfg Config
	if err := decode(data, &cfg, false); err != nil {
		return nil, err
	}
	only := Config{Version: cfg.Version, ExpandEnv: cfg.ExpandEnv, Defaults: cfg.Defaults, Rules: cfg.Rules}
	if !reflect.DeepEqual(cfg, only) {
		return nil, errors.New("only version, defaults and rules can be set this way")
	}
	return ParseBytes(data)
}

// LoadDirectory loads path. The files of a directory are found by FindFiles and
// its YAML files are merged in alphabetical
// order: rules are concatenated, and every other section may be defined once.
func LoadDirectory(path string) (*Config, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("accessing path: %w", err)
	}
	if !info.IsDir() {
		return Load(path)
	}

	found, err := FindFiles(path)
	if err != nil {
		return nil, fmt.Errorf("walking directory: %w", err)
	}
	files := found.YAML

	parsed := make([]*Config, len(files))
	included := make(map[string]bool)
	for i, file := range files {
		cfg, includes, err := readFile(file)
		if err != nil {
			return nil, err
		}
		parsed[i] = cfg
		for _, inc := range includes {
			included[realPath(inc)] = true
		}
	}

	var merged Config
	definedIn := make(map[string]string)
	for i, file := range files {
		if included[realPath(file)] {
			continue // already loaded through rules_include
		}
		if err := mergeInto(&merged, parsed[i], definedIn, file); err != nil {
			return nil, err
		}
	}
	return finish(&merged)
}

func realPath(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	return filepath.Clean(path)
}

// MarshalRules renders the rules of cfg for delivery to a redirector. Other
// sections are left out on purpose: the authors of redirect rules do not get
// to change server or auth settings. expand_env is off so that remote text
// stays inert when the output is later loaded as a local file.
func MarshalRules(cfg *Config) ([]byte, error) {
	return yaml.Marshal(struct {
		ExpandEnv bool   `yaml:"expand_env"`
		Version   string `yaml:"version,omitempty"`
		Rules     []Rule `yaml:"rules"`
	}{Version: cfg.Version, Rules: cfg.Rules})
}

// envReference returns the first reference in r to what must be a variable,
// because the pattern has no capture group of that name.
func (r *Rule) envReference() string {
	groups := map[string]bool{}
	for _, m := range namedGroupRegex.FindAllStringSubmatch(r.Match.Pattern, -1) {
		groups[m[1]] = true
	}
	for _, s := range []string{r.Match.Host, r.Match.Path, r.Match.Pattern, r.Redirect.To, r.Redirect.Location} {
		for _, m := range envRegex.FindAllStringSubmatch(s, -1) {
			if !groups[m[1]] || m[2] != "" {
				return m[0]
			}
		}
	}
	return ""
}

func finish(cfg *Config) (*Config, error) {
	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validating config: %w", err)
	}
	return cfg, nil
}

// readFile parses one local file and appends the rules it includes. It
// returns the cleaned paths of the included files.
func readFile(path string) (*Config, []string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("reading config file: %w", err)
	}
	var cfg Config
	if err := DecodeLocal(data, &cfg); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(cfg.RulesInclude) == 0 {
		cfg.ExpandEnv = nil
		return &cfg, nil, nil
	}

	// os.Root refuses "..", absolute paths and symlinks that leave the directory.
	dir := filepath.Dir(path)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("opening config directory: %w", err)
	}
	defer root.Close()

	var included []string
	for _, inc := range cfg.RulesInclude {
		rules, err := readInclude(root, inc)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: including %s: %w", path, inc, err)
		}
		cfg.Rules = append(cfg.Rules, rules...)
		included = append(included, filepath.Join(dir, inc))
	}
	cfg.ExpandEnv = nil
	return &cfg, included, nil
}

func readInclude(root *os.Root, name string) ([]Rule, error) {
	data, err := root.ReadFile(name)
	if err != nil {
		return nil, err
	}
	switch ext := strings.ToLower(filepath.Ext(name)); ext {
	case ".csv":
		return parseCSV(bytes.NewReader(data))
	case ".yaml", ".yml":
		var cfg Config
		if err := DecodeLocal(data, &cfg); err != nil {
			return nil, err
		}
		only := Config{Version: cfg.Version, ExpandEnv: cfg.ExpandEnv, Rules: cfg.Rules}
		if !reflect.DeepEqual(cfg, only) {
			return nil, errors.New("an included file may only contain rules")
		}
		return cfg.Rules, nil
	default:
		return nil, fmt.Errorf("unsupported file extension %q (use .csv, .yaml or .yml)", ext)
	}
}

// mergeInto merges src into dst. Slices are concatenated; any other section
// may be set by one file only, unless the values are identical. The version
// is a free-form label, so the first one wins.
func mergeInto(dst, src *Config, definedIn map[string]string, file string) error {
	d, s := reflect.ValueOf(dst).Elem(), reflect.ValueOf(src).Elem()
	for i := 0; i < s.NumField(); i++ {
		from, to := s.Field(i), d.Field(i)
		name, _, _ := strings.Cut(s.Type().Field(i).Tag.Get("yaml"), ",")
		switch {
		case from.IsZero():
		case from.Kind() == reflect.Slice:
			if to.IsNil() { // keep an explicit empty list distinct from none
				to.Set(reflect.MakeSlice(to.Type(), 0, from.Len()))
			}
			to.Set(reflect.AppendSlice(to, from))
		case to.IsZero():
			to.Set(from)
			definedIn[name] = file
		case name == "version" || reflect.DeepEqual(from.Interface(), to.Interface()):
		default:
			return fmt.Errorf("%q is defined differently in %s and %s; keep it in one file", name, definedIn[name], file)
		}
	}
	return nil
}

// DecodeLocal decodes trusted local YAML into out, expanding environment
// variables and rejecting unknown keys.
func DecodeLocal(data []byte, out any) error { return decode(data, out, true) }

func decode(data []byte, out any, expandEnv bool) error {
	var doc yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
		return nil // empty file
	} else if err != nil {
		return fmt.Errorf("parsing config: %w", err)
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return errors.New("parsing config: only one YAML document per file is supported")
	}
	root := doc.Content[0]

	if expandEnv && !expansionDisabled(root) {
		if err := expandNode(root, nil); err != nil {
			return err
		}
	}
	if err := checkKeys(root, reflect.TypeOf(out), ""); err != nil {
		return err
	}
	if err := root.Decode(out); err != nil {
		return fmt.Errorf("parsing config: %w", err)
	}
	return nil
}

func expansionDisabled(root *yaml.Node) bool {
	if root.Kind != yaml.MappingNode {
		return false
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "expand_env" {
			var on bool
			return root.Content[i+1].Decode(&on) == nil && !on
		}
	}
	return false
}

var (
	envRegex        = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(:-([^}]*))?\}`)
	namedGroupRegex = regexp.MustCompile(`\(\?P?<(\w+)>`)
)

// expandNode expands environment references in scalar values. Working on the
// parsed tree means a value can never introduce new YAML structure. keep holds
// the named capture groups of the current rule, which win over the environment.
func expandNode(n *yaml.Node, keep map[string]bool) error {
	switch n.Kind {
	case yaml.ScalarNode:
		var missing []string
		expanded := envRegex.ReplaceAllStringFunc(n.Value, func(ref string) string {
			m := envRegex.FindStringSubmatch(ref)
			if keep[m[1]] {
				return ref
			}
			val, set := os.LookupEnv(m[1])
			switch {
			case m[2] != "" && val == "":
				return m[3]
			case !set:
				missing = append(missing, m[1])
			}
			return val
		})
		if len(missing) > 0 {
			return fmt.Errorf("line %d: environment variable %s is not set (use ${%s:-default} to allow that)", n.Line, missing[0], missing[0])
		}
		if expanded != n.Value {
			n.Value = expanded
			if n.Style == 0 { // unquoted: let ${PORT} resolve to a number
				n.Tag = ""
			}
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			key, val := n.Content[i].Value, n.Content[i+1]
			if key == "rules" && val.Kind == yaml.SequenceNode {
				for _, rule := range val.Content {
					if err := expandNode(rule, namedGroups(rule, map[string]bool{})); err != nil {
						return err
					}
				}
				continue
			}
			if err := expandNode(val, keep); err != nil {
				return err
			}
		}
	default:
		for _, c := range n.Content {
			if err := expandNode(c, keep); err != nil {
				return err
			}
		}
	}
	return nil
}

func namedGroups(n *yaml.Node, found map[string]bool) map[string]bool {
	for _, m := range namedGroupRegex.FindAllStringSubmatch(n.Value, -1) {
		found[m[1]] = true
	}
	for _, c := range n.Content {
		namedGroups(c, found)
	}
	return found
}

// checkKeys rejects mapping keys that the target type does not have. A typo
// such as "authh" must not silently leave a security setting off.
func checkKeys(n *yaml.Node, t reflect.Type, path string) error {
	if n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch {
	case n.Kind == yaml.SequenceNode && t.Kind() == reflect.Slice:
		for _, c := range n.Content {
			if err := checkKeys(c, t.Elem(), path+"[]"); err != nil {
				return err
			}
		}
	case n.Kind == yaml.MappingNode && t.Kind() == reflect.Struct:
		fields := make(map[string]reflect.Type, t.NumField())
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if name, _, _ := strings.Cut(f.Tag.Get("yaml"), ","); f.IsExported() && name != "" && name != "-" {
				fields[name] = f.Type
			}
		}
		for i := 0; i+1 < len(n.Content); i += 2 {
			key := n.Content[i]
			if key.Tag == "!!merge" {
				continue
			}
			ft, ok := fields[key.Value]
			if !ok {
				return fmt.Errorf("line %d: unknown setting %q", key.Line, strings.TrimPrefix(path+"."+key.Value, "."))
			}
			if err := checkKeys(n.Content[i+1], ft, path+"."+key.Value); err != nil {
				return err
			}
		}
	}
	return nil
}
