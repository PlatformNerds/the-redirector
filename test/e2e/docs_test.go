package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/PlatformNerds/the-redirector/internal/config"
	"github.com/PlatformNerds/the-redirector/internal/syncer"
)

var (
	yamlBlock = regexp.MustCompile("(?ms)^```yaml\n(.*?)^```")
	envVar    = regexp.MustCompile(`\$\{(\w+)\}`)
)

// Every YAML example in the documentation has to load.
func TestDocumentationExamples(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(root, "docs", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	files = append(files, filepath.Join(root, "README.md"))
	tested := 0
	for _, file := range files {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range yamlBlock.FindAllSubmatchIndex(text, -1) {
			block := string(text[m[2]:m[3]])
			line := strings.Count(string(text[:m[2]]), "\n") + 1
			t.Run(fmt.Sprintf("%s:%d", filepath.Base(file), line), func(t *testing.T) {
				checkExample(t, block)
				tested++
			})
		}
	}
	if tested < 50 {
		t.Errorf("found only %d examples", tested)
	}
}

func checkExample(t *testing.T, block string) {
	var node yaml.Node
	if err := yaml.Unmarshal([]byte(block), &node); err != nil {
		t.Fatal(err)
	}
	if node.Content[0].Kind == yaml.SequenceNode { // a list of rules
		block = "rules:\n" + block
	}
	var keys map[string]any
	if err := yaml.Unmarshal([]byte(block), &keys); err != nil {
		t.Fatal(err)
	}
	has := func(names ...string) bool {
		return slices.ContainsFunc(names, func(name string) bool { _, ok := keys[name]; return ok })
	}

	for _, m := range envVar.FindAllStringSubmatch(block, -1) {
		t.Setenv(m[1], "https://0123456789abcdef.example.com")
	}
	t.Setenv("AZURE_STORAGE_KEY", "a2V5")
	t.Setenv("AZURE_STORAGE_CONNECTION_STRING", "DefaultEndpointsProtocol=https;AccountName=a;AccountKey=a2V5;EndpointSuffix=example.com")
	t.Setenv("STORAGE_EMULATOR_HOST", "127.0.0.1:1") // no Google credentials needed
	dir := t.TempDir()
	path := filepath.Join(dir, "example.yaml")
	write := func() {
		if err := os.WriteFile(path, []byte(block), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	switch {
	case has("on", "groups", "scrape_configs", "changelog"): // other tools
	case has("config"): // Helm values, see test/chart
	case has("sources", "webhook", "monitoring", "output", "log_level"):
		if !has("sources") {
			block += "\nsources: [{type: file, config: {path: rules.yaml}}]\n"
		}
		if !has("targets", "output") {
			block += "\ntargets: [{name: a, url: http://localhost:8081}]\n"
		}
		write()
		cfg, err := syncer.LoadConfig(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, source := range cfg.Sources {
			if source.Type == "etcd" {
				delete(source.Config, "username") // would log in right away
			}
		}
		// Creating the sources checks their settings.
		s, err := syncer.New(cfg, nil)
		if err != nil && !strings.Contains(err.Error(), "no such file") {
			t.Fatal(err)
		}
		if err == nil {
			_ = s.Close()
		}
	default:
		if !has("rules") {
			block += "\nrules: []\n"
		}
		write()
		if includes, ok := keys["rules_include"].([]any); ok {
			if err := os.Mkdir(filepath.Join(dir, "rules"), 0o700); err != nil {
				t.Fatal(err)
			}
			for _, include := range includes {
				if err := os.WriteFile(filepath.Join(dir, include.(string)), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
		if _, err := config.Load(path); err != nil {
			t.Fatal(err)
		}
	}
}
