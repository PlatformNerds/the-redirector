// Package chart renders the Helm chart and loads the configuration that comes
// out. The tests need helm, or $HELM, and are skipped without it unless
// REQUIRE_HELM is set.
package chart

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/PlatformNerds/the-redirector/internal/config"
)

const chartDir = "../../charts/the-redirector"

type object struct {
	Kind     string `yaml:"kind"`
	Metadata struct{ Name string }
	Data     map[string]string `yaml:"data"`
	Spec     yaml.Node         `yaml:"spec"`
}

// render returns the objects by "Kind/name", or the error output.
func render(t *testing.T, values string) (map[string]object, string) {
	t.Helper()
	helm := os.Getenv("HELM")
	if helm == "" {
		helm = "helm"
	}
	if _, err := exec.LookPath(helm); err != nil {
		if os.Getenv("REQUIRE_HELM") != "" {
			t.Fatal(err)
		}
		t.Skip("helm is not installed")
	}
	cmd := exec.Command(helm, "template", "test", chartDir, "--values", "-")
	cmd.Stdin = strings.NewReader(values)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, stderr.String()
	}
	objects := map[string]object{}
	for dec := yaml.NewDecoder(bytes.NewReader(out)); ; {
		var o object
		if err := dec.Decode(&o); err == io.EOF {
			return objects, ""
		} else if err != nil {
			t.Fatal(err)
		}
		objects[o.Kind+"/"+o.Metadata.Name] = o
	}
}

func load(t *testing.T, objects map[string]object) *config.Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(objects["ConfigMap/test-the-redirector"].Data["config.yaml"]), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

const exposed = `
managementService: {enabled: true}
networkPolicy: {managementFrom: [{podSelector: {}}]}
serviceMonitor: {enabled: true, apiKeySecret: {name: prometheus-key, key: token}}
secrets: {DEPLOY_KEY: "0123456789abcdef0123456789abcdef"}
config:
  server: {trusted_proxies: [10.0.0.0/8]}
  auth:
    enabled: true
    api_keys: [{name: deploy, key: "${DEPLOY_KEY}", permissions: [write]}]
  rate_limit: {enabled: true, per_ip_rps: 100, per_ip_burst: 200}
  rules:
    - {id: a, match: {type: regex, pattern: "^/a/(.+)$"}, redirect: {to: "https://example.com/$1"}}
`

func TestDefaults(t *testing.T) {
	objects, failure := render(t, "")
	if failure != "" {
		t.Fatal(failure)
	}
	cfg := load(t, objects)
	if cfg.Server.ManagementAddress != "127.0.0.1" || cfg.Server.HealthAddress != ":8082" {
		t.Errorf("server %+v", cfg.Server)
	}
	for _, name := range []string{"Service/test-the-redirector-management", "Secret/test-the-redirector"} {
		if _, ok := objects[name]; ok {
			t.Errorf("unexpected %s", name)
		}
	}
	for _, name := range []string{"Service/test-the-redirector", "NetworkPolicy/test-the-redirector", "Deployment/test-the-redirector"} {
		if _, ok := objects[name]; !ok {
			t.Errorf("no %s", name)
		}
	}
	if policy := text(t, objects["NetworkPolicy/test-the-redirector"]); strings.Contains(policy, "management") {
		t.Errorf("the management port is open:\n%s", policy)
	}
}

func text(t *testing.T, o object) string {
	t.Helper()
	b, err := yaml.Marshal(&o.Spec)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestExposedManagement(t *testing.T) {
	const key = "0123456789abcdef0123456789abcdef"
	objects, failure := render(t, exposed)
	if failure != "" {
		t.Fatal(failure)
	}
	if strings.Contains(objects["ConfigMap/test-the-redirector"].Data["config.yaml"], key) {
		t.Error("the key is in the ConfigMap")
	}
	t.Setenv("DEPLOY_KEY", key)
	cfg := load(t, objects)
	if cfg.Server.ManagementAddress != "0.0.0.0" || cfg.Auth.APIKeys[0].Key != key || cfg.Rules[0].Redirect.To != "https://example.com/$1" {
		t.Errorf("config %+v", cfg)
	}
	if _, ok := objects["Service/test-the-redirector-management"]; !ok {
		t.Error("no management service")
	}
	if policy := text(t, objects["NetworkPolicy/test-the-redirector"]); !strings.Contains(policy, "management") || !strings.Contains(policy, "podSelector: {}") {
		t.Errorf("policy:\n%s", policy)
	}
	if monitor := text(t, objects["ServiceMonitor/test-the-redirector"]); !strings.Contains(monitor, "type: ApiKey") {
		t.Errorf("monitor:\n%s", monitor)
	}
}

func TestUnsafeValuesAreRefused(t *testing.T) {
	for values, want := range map[string]string{
		`managementService: {enabled: true}`:                                       "needs config.auth.enabled",
		`serviceMonitor: {enabled: true}`:                                          "needs managementService.enabled",
		`config: {server: {management_address: 0.0.0.0}}`:                          "set by the chart",
		`config: {auth: {enabled: true, api_keys: [{name: a, key: literal}]}}`:     "has to be a reference",
		`config: {auth: {enabled: true, jwt: {enabled: true, secret: "literal"}}}`: "has to be a reference",
	} {
		if _, failure := render(t, values); !strings.Contains(failure, want) {
			t.Errorf("%s: error %q, want %q", values, failure, want)
		}
	}
}

// The values in the deployment guide have to work.
func TestDocumentedValues(t *testing.T) {
	guide, err := os.ReadFile("../../docs/DEPLOYMENT.md")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEPLOY_API_KEY", "0123456789abcdef0123456789abcdef")
	t.Setenv("METRICS_API_KEY", "fedcba9876543210fedcba9876543210")
	n := 0
	for _, block := range regexp.MustCompile("(?ms)^```yaml\n(.*?)^```").FindAllSubmatch(guide, -1) {
		if !regexp.MustCompile("(?m)^config:").Match(block[1]) {
			continue
		}
		n++
		objects, failure := render(t, string(block[1]))
		if failure != "" {
			t.Fatal(failure)
		}
		if cfg := load(t, objects); len(cfg.Rules) != 1 {
			t.Errorf("rules %+v", cfg.Rules)
		}
	}
	if n != 2 {
		t.Errorf("found %d examples, want 2", n)
	}
}

// Values for 0.x would otherwise be ignored, or crash the pods.
func TestOldValuesAreRefused(t *testing.T) {
	for values, want := range map[string]string{
		`config: {inline: "rules: []"}`:                              "config.inline",
		`config: {existingConfigMap: mine}`:                          "config.existingConfigMap",
		`{existingConfigMap: new, config: {existingConfigMap: old}}`: "config.existingConfigMap",
		`config: {server: {managementPort: 8081}}`:                   "config.server.managementPort",
		`config: {defaults: {statusCode: 302}}`:                      "config.defaults.statusCode",
		`config: {stats: {bufferSize: 5}}`:                           "config.stats.bufferSize",
		`config: {auth: {allowIPs: [10.0.0.0/8]}}`:                   "config.auth.allowIPs",
		`config: {rateLimit: {enabled: true}}`:                       "config.rateLimit",
		`livenessProbe: {httpGet: {port: management}}`:               "livenessProbe",
		`readinessProbe: {httpGet: {port: 8081}}`:                    "readinessProbe",
		`image: {repository: ghcr.io/jamengual/the-redirector}`:      "image.repository",
	} {
		_, failure := render(t, values)
		if !strings.Contains(failure, want) || !strings.Contains(failure, "CHANGELOG.md#migrating-from-0x") {
			t.Errorf("%s: error %q, want %q", values, failure, want)
		}
	}

	// All of them at once, as after "helm upgrade --reuse-values"
	old, err := os.ReadFile("testdata/values-0.3.0.yaml")
	if err != nil {
		t.Fatal(err)
	}
	_, failure := render(t, string(old))
	for _, want := range []string{"config.inline", "config.server.readTimeout", "config.tracing.serviceName", "readinessProbe", "--reset-then-reuse-values"} {
		if !strings.Contains(failure, want) {
			t.Errorf("no %q in %q", want, failure)
		}
	}

	if _, failure := render(t, exposed+"livenessProbe: {httpGet: {port: management}}\n"); failure != "" {
		t.Errorf("the management port is reachable in this case: %s", failure)
	}
}
