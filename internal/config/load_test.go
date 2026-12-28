package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const oneRule = `
rules:
  - {id: r1, match: {type: exact, path: /a}, redirect: {to: "https://example.com/"}}
`

func TestLoadDirectory_KeepsAuthRateLimitAndTracing(t *testing.T) {
	d := t.TempDir()
	write(t, d, "00-server.yaml", `
auth: {enabled: true, api_keys: [{name: a, key: k1, permissions: [admin]}]}
rate_limit: {enabled: true, per_ip_rps: 1}
tracing: {enabled: true, endpoint: "localhost:4317"}
`)
	write(t, d, "10-rules.yaml", oneRule)
	cfg, err := LoadDirectory(d)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Auth == nil || !cfg.Auth.Enabled || len(cfg.Auth.APIKeys) != 1 {
		t.Errorf("auth dropped: %+v", cfg.Auth)
	}
	if cfg.RateLimit == nil || cfg.RateLimit.PerIPRPS != 1 {
		t.Errorf("rate_limit dropped: %+v", cfg.RateLimit)
	}
	if cfg.Tracing == nil || !cfg.Tracing.Enabled {
		t.Errorf("tracing dropped: %+v", cfg.Tracing)
	}
}

func TestLoadDirectory_ConflictingSectionsRejected(t *testing.T) {
	d := t.TempDir()
	write(t, d, "a.yaml", "auth: {enabled: true, api_keys: [{name: a, key: k1, permissions: [admin]}]}\n"+oneRule)
	write(t, d, "b.yaml", "auth: {enabled: false}\n")
	_, err := LoadDirectory(d)
	if err == nil || !strings.Contains(err.Error(), "auth") {
		t.Fatalf("want a conflict error naming auth, got %v", err)
	}
	// The same value in two files is not a conflict.
	write(t, d, "b.yaml", "auth: {enabled: true, api_keys: [{name: a, key: k1, permissions: [admin]}]}\n")
	if _, err := LoadDirectory(d); err != nil {
		t.Fatalf("identical sections should be accepted: %v", err)
	}
}

// Every Config field must survive a directory merge. A new field that merge
// does not handle fails here instead of being silently dropped.
func TestMerge_HandlesEveryConfigField(t *testing.T) {
	perFile := map[string]bool{"ExpandEnv": true, "RulesInclude": true} // consumed while loading each file
	typ := reflect.TypeOf(Config{})
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		if perFile[f.Name] {
			continue
		}
		var src, dst Config
		v := reflect.ValueOf(&src).Elem().Field(i)
		switch v.Kind() {
		case reflect.Pointer:
			v.Set(reflect.New(v.Type().Elem()))
		case reflect.Slice:
			v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		case reflect.String:
			v.SetString("x")
		case reflect.Struct:
			set := false
			for j := 0; j < v.NumField() && !set; j++ {
				if v.Field(j).Kind() == reflect.Int {
					v.Field(j).SetInt(7)
					set = true
				}
			}
			if !set {
				t.Fatalf("test cannot populate %s; extend it", f.Name)
			}
		default:
			t.Fatalf("test cannot populate %s (%s); extend it", f.Name, v.Kind())
		}
		if err := mergeInto(&dst, &src, map[string]string{}, "f.yaml"); err != nil {
			t.Fatal(err)
		}
		if reflect.ValueOf(dst).Field(i).IsZero() {
			t.Errorf("Config.%s is lost in directory mode", f.Name)
		}
	}
}

func TestLoadDirectory_ConfigMapMount(t *testing.T) {
	d := t.TempDir()
	write(t, d, "..2026_01_01/config.yaml", oneRule)
	if err := os.Symlink("..2026_01_01", filepath.Join(d, "..data")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("..data/config.yaml", filepath.Join(d, "config.yaml")); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDirectory(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Rules) != 1 {
		t.Fatalf("got %d rules, want 1", len(cfg.Rules))
	}
}

func TestEnvExpansion(t *testing.T) {
	t.Setenv("SET", "https://set.example")
	t.Setenv("EMPTY", "")
	t.Setenv("PORT", "9123")
	t.Setenv("INJECT", "x\nauth: {enabled: false}")
	p := write(t, t.TempDir(), "c.yaml", `
version: "${INJECT}"
server: 
  port: ${PORT}
rules:
  - {id: set, match: {path: /1}, redirect: {to: "${SET:-https://default.example}/x"}}
  - {id: unset, match: {path: /2}, redirect: {to: "${NOPE_UNSET:-https://default.example}/x"}}
  - {id: empty, match: {path: /3}, redirect: {to: "${EMPTY:-https://default.example}/x"}}
  - {id: num, match: {type: regex, pattern: '^/p/(\d+)/(?P<name>\w+)$'}, redirect: {to: "https://x.example/$1/${1}/${name}/$name"}}
  - '^/q/(\d+)$ -> https://x.example/$1'
`)
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"https://set.example/x", "https://default.example/x", "https://default.example/x",
		"https://x.example/$1/${1}/${name}/$name", "https://x.example/$1",
	}
	for i, w := range want {
		if got := cfg.Rules[i].Redirect.GetLocation(); got != w {
			t.Errorf("rule %s: to=%q want %q", cfg.Rules[i].ID, got, w)
		}
	}
	if cfg.Server.Port != 9123 {
		t.Errorf("port=%d", cfg.Server.Port)
	}
	if cfg.Auth != nil {
		t.Error("an environment value injected YAML structure")
	}
}

func TestEnvExpansion_UnsetIsAnError(t *testing.T) {
	p := write(t, t.TempDir(), "c.yaml", "auth: {enabled: true, api_keys: [{name: a, key: \"${NOPE_UNSET}\", permissions: [admin]}]}\n"+oneRule)
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "NOPE_UNSET") {
		t.Fatalf("want an error naming the variable, got %v", err)
	}
}

func TestParseBytes_NeverExpandsEnvironment(t *testing.T) {
	t.Setenv("FAKE_TOKEN", "s3cr3t")
	cfg, err := ParseBytes([]byte(`rules: [{id: a, match: {path: /a}, redirect: {to: "https://x.example/?t=$FAKE_TOKEN", body: "${FAKE_TOKEN}"}}]`))
	if err != nil {
		t.Fatal(err)
	}
	loc, err := cfg.Rules[0].Location("/a", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(loc, "s3cr3t") || cfg.Rules[0].Redirect.Body != "${FAKE_TOKEN}" {
		t.Fatalf("remote config expanded a local secret: %q", loc)
	}
}

// Remote content written to disk by the syncer must stay inert when the
// redirector later loads it as a local file.
func TestMarshalRules_RoundTripStaysInert(t *testing.T) {
	t.Setenv("FAKE_TOKEN", "s3cr3t")
	cfg, err := ParseBytes([]byte(`{expand_env: true, auth: {enabled: false}, defaults: {status_code: 302, preserve_query: true, headers: {X-D: d}}, rules: [{id: a, match: {path: /a}, redirect: {to: "https://x.example/", body: "${FAKE_TOKEN}"}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	out, err := MarshalRules(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "auth") {
		t.Errorf("non-rule sections were delivered:\n%s", out)
	}
	got, err := Load(write(t, t.TempDir(), "synced.yaml", string(out)))
	if err != nil {
		t.Fatal(err)
	}
	r := got.Rules[0].Redirect
	if r.Body != "${FAKE_TOKEN}" {
		t.Fatalf("secret expanded on load: %q", r.Body)
	}
	if r.Status != 302 || r.PreserveQuery == nil || !*r.PreserveQuery || r.Headers["X-D"] != "d" {
		t.Errorf("source defaults lost: %+v", r)
	}
}

func TestStrictKeysAndRejectedSettings(t *testing.T) {
	base := "rules: [{id: a, match: {path: /a}, redirect: {to: https://x.example/}}]\n"
	for name, tc := range map[string]struct{ yaml, want string }{
		"camelCase":           {base + "server: {managementPort: 1}", "managementPort"},
		"typo at root":        {base + "authh: {enabled: true}", "authh"},
		"unknown rule key":    {"rules: [{id: a, macth: {}, redirect: {to: https://x.example/}}]", "macth"},
		"conditions":          {"rules: [{id: a, match: {path: /a, conditions: {x: y}}, redirect: {to: https://x.example/}}]", "conditions"},
		"trust_proxy":         {base + "rate_limit: {enabled: true, trust_proxy: true}", "trusted_proxies"},
		"bad proxy cidr":      {base + "server: {trusted_proxies: [nope]}", "nope"},
		"bad allow ip":        {base + "auth: {enabled: true, allow_ips: [nope]}", "nope"},
		"bad exempt ip":       {base + "rate_limit: {enabled: true, exempt_ips: [nope]}", "nope"},
		"empty api key":       {base + "auth: {enabled: true, api_keys: [{name: a, key: \"\"}]}", "empty"},
		"placeholder key":     {base + "auth: {enabled: true, api_keys: [{name: a, key: \"${X}\"}]}", "placeholder"},
		"placeholder jwt":     {base + "auth: {enabled: true, jwt: {enabled: true, secret: \"${X}\"}}", "placeholder"},
		"header injection":    {"rules: [{id: a, match: {path: /a}, redirect: {to: https://x.example/, headers: {X: \"a\\r\\nB: c\"}}}]", "header"},
		"no rules":            {"version: x", "no rules"},
		"capture in host":     {`rules: [{id: a, match: {type: regex, pattern: '^/(\w+)$'}, redirect: {to: "https://$1.example/"}}]`, "scheme or host"},
		"capture after host":  {`rules: [{id: a, match: {type: regex, pattern: '^/(\w+)$'}, redirect: {to: "https://example.com$1"}}]`, "scheme or host"},
		"capture as dest":     {`rules: [{id: a, match: {type: regex, pattern: '^(/\w+)$'}, redirect: {to: "$1"}}]`, "must"},
		"unknown capture":     {`rules: [{id: a, match: {type: regex, pattern: '^/(\w+)$'}, redirect: {to: "https://x.example/$2"}}]`, "$2"},
		"bare host":           {"rules: [{id: a, match: {path: /a}, redirect: {to: example.com/x}}]", "must"},
		"includes in remote":  {base + "rules_include: [/etc/passwd]", "rules_include"},
		"bad logging level":   {base + "logging: {level: loud}", "loud"},
		"negative path limit": {base + "rate_limit: {enabled: true, path_limits: [{path: /a, rps: 0}]}", "rps"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseBytes([]byte(tc.yaml))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want an error mentioning %q, got %v", tc.want, err)
			}
		})
	}
}

func TestEmptyRules(t *testing.T) {
	if _, err := Load(write(t, t.TempDir(), "c.yaml", "rules: []\n")); err != nil {
		t.Errorf("an explicit empty list is allowed locally: %v", err)
	}
	if _, err := ParseBytes([]byte("rules: []\n")); err == nil {
		t.Error("a remote config with no rules must be rejected")
	}
}

func TestDocumentedDefaults(t *testing.T) {
	cfg, err := ParseBytes([]byte(oneRule + `
defaults: {headers: {X-Default: d, X-Both: default}}
rate_limit: {enabled: true, per_ip_rps: 50, path_limits: [{path: /a, rps: 5}]}
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.ManagementAddress != "127.0.0.1" {
		t.Errorf("management_address=%q", cfg.Server.ManagementAddress)
	}
	if cfg.Server.ReadTimeout != 5*time.Second || cfg.Server.IdleTimeout != 120*time.Second {
		t.Errorf("timeouts: %+v", cfg.Server)
	}
	rl := cfg.RateLimit
	if rl.PerIPBurst != 100 || rl.GlobalRPS != 10000 || rl.GlobalBurst != 20000 || rl.PathLimits[0].Burst != 10 {
		t.Errorf("rate limit defaults: %+v", rl)
	}
	if rl.CleanupInterval != 5*time.Minute || rl.IPTTL != 10*time.Minute {
		t.Errorf("cleanup defaults: %+v", rl)
	}
	if cfg.Rules[0].Redirect.Headers["X-Default"] != "d" {
		t.Errorf("defaults.headers not applied: %v", cfg.Rules[0].Redirect.Headers)
	}
}

func TestRulesInclude(t *testing.T) {
	d := t.TempDir()
	write(t, d, "rules/a.csv", "/csv,https://csv.example/\n/blog/*,https://blog.example/,302,preserve_path\n")
	write(t, d, "rules/b.yaml", "rules:\n  - /yaml -> https://yaml.example/\n")
	main := "defaults: {preserve_query: true}\nrules:\n  - /blog/* -> https://dup-id.example/\nrules_include: [rules/a.csv, rules/b.yaml]\n"
	p := write(t, d, "config.yaml", main)
	for _, path := range []string{p, d} { // file mode, and directory mode where the include is also walked
		cfg, err := LoadDirectory(path)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if len(cfg.Rules) != 4 {
			t.Errorf("%s: got %d rules, want 4", path, len(cfg.Rules))
		}
		if q := cfg.Rules[0].Redirect.PreserveQuery; q == nil || !*q {
			t.Error("short-form rules must inherit defaults.preserve_query")
		}
	}

	outside := write(t, t.TempDir(), "secret.yaml", oneRule)
	if err := os.Symlink(outside, filepath.Join(d, "link.yaml")); err != nil {
		t.Fatal(err)
	}
	for _, inc := range []string{"../" + filepath.Base(filepath.Dir(outside)) + "/secret.yaml", outside, "link.yaml"} {
		p := write(t, d, "config.yaml", fmt.Sprintf("rules_include: [%q]\n", inc))
		if _, err := Load(p); err == nil {
			t.Errorf("include %q escaped the config directory", inc)
		}
	}
	write(t, d, "rules/b.yaml", "auth: {enabled: false}\nrules: []\n")
	p = write(t, d, "config.yaml", "rules_include: [rules/b.yaml]\n")
	if _, err := Load(p); err == nil {
		t.Error("an include must not be able to set auth")
	}
}

func symlink(t *testing.T, target string, name ...string) {
	t.Helper()
	path := filepath.Join(name...)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

func TestLoadDirectory_FollowsLinks(t *testing.T) {
	const rule = "rules: [{id: %s, match: {path: /%[1]s}, redirect: {to: https://example.com/}}]"
	tmp := t.TempDir()
	d := filepath.Join(tmp, "releases", "1")
	write(t, d, "a.yaml", fmt.Sprintf(rule, "a"))
	// A projected Kubernetes volume with subdirectories
	write(t, d, "..v1/team/b.yaml", fmt.Sprintf(rule, "b"))
	symlink(t, "..v1", d, "..data")
	symlink(t, "..data/team", d, "team")
	// The same files again, and a cycle
	symlink(t, "team", d, "zz-again")
	symlink(t, "../a.yaml", d, "sub", "copy.yaml")
	symlink(t, "..", d, "sub", "up")
	symlink(t, "nowhere", d, "dangling")
	symlink(t, "releases/1", tmp, "current") // the path itself is a link

	for _, path := range []string{d, filepath.Join(tmp, "current")} {
		cfg, err := LoadDirectory(path)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, r := range cfg.Rules {
			got = append(got, r.ID)
		}
		if strings.Join(got, " ") != "a b" {
			t.Errorf("%s: rules %v", path, got)
		}
	}

	symlink(t, "nowhere", d, "dangling.yaml")
	if _, err := LoadDirectory(d); err == nil {
		t.Error("a missing file was ignored")
	}
}

func TestValidate_Sources(t *testing.T) {
	for match, want := range map[string]string{
		"path: old":                                    `must start with "/"`,
		"type: prefix, path: old/":                     `must start with "/"`,
		"path: 'https://old.example/x'":                `must start with "/"`,
		"host: 'https://old.example', path: /x":        "match.host",
		"host: 'old.example/x', path: /x":              "match.host",
		"host: '*.old.example', path: /x":              "match.host",
		"host: 'old example', path: /x":                "match.host",
		"host: ':80', path: /x":                        "match.host",
		"host: 'Old.example.:8080', path: /x":          "",
		"host: '[::1]:8080', path: /x":                 "",
		"host: old_name, type: glob, pattern: '*.php'": "",
	} {
		_, err := ParseBytes([]byte("rules: [{id: a, match: {" + match + "}, redirect: {to: https://example.com/}}]"))
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v", match, err)
		}
	}
	for rule, want := range map[string]string{
		"https://old.example/x -> https://example.com/": "without http",
		"old.example:8080/x -> https://example.com/":    `must start with "/"`,
		"old.example -> https://example.com/":           `must start with "/"`,
		"old.example:/x -> https://example.com/":        "",
		"old.example:^/x/(.*) -> https://example.com/":  "",
	} {
		_, err := ParseBytes([]byte("rules: ['" + rule + "']"))
		_, csvErr := parseCSV(strings.NewReader(strings.Replace(rule, " -> ", ",", 1)))
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v", rule, err)
		}
		if want == "without http" && csvErr == nil {
			t.Errorf("CSV accepts %s", rule)
		}
	}
}

func TestParseBytes_ExplainsVariables(t *testing.T) {
	for rule, ok := range map[string]bool{
		"match: {path: /a}, redirect: {to: '${BASE:-https://example.com}/x'}":                             false,
		"match: {path: /a}, redirect: {to: 'https://example.com/${NAME}'}":                                false,
		"match: {path: /a, host: '${HOST}'}, redirect: {to: https://example.com/}":                        false,
		"match: {path: '/${NAME}'}, redirect: {to: https://example.com/}":                                 false,
		"match: {type: regex, pattern: '^/(?P<name>.*)'}, redirect: {to: 'https://example.com/${name}'}":  true,
		"match: {type: regex, pattern: '^/(?P<name>.*)'}, redirect: {to: 'https://example.com/${other}'}": false,
		"match: {type: regex, pattern: '^/(.*)'}, redirect: {to: 'https://example.com/${1}'}":             true,
	} {
		_, err := ParseBytes([]byte("rules: [{id: a, " + rule + "}]"))
		if ok && err != nil || !ok && (err == nil || !strings.Contains(err.Error(), "not expanded in remote")) {
			t.Errorf("%s: %v", rule, err)
		}
	}
}
