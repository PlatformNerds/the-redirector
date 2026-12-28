package config

import (
	"net/url"
	"path"
	"strings"
	"testing"
)

func ruleOf(t testing.TB, m Match, r Response) *Rule {
	t.Helper()
	if r.Status == 0 {
		r.Status = 301
	}
	c := &Config{Rules: []Rule{{ID: "r", Match: m, Redirect: r}}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return &c.Rules[0]
}

func capturesOf(r *Rule, p string) []string {
	if re := r.CompiledRegex(); re != nil {
		if m := re.FindStringSubmatch(p); len(m) > 1 {
			return m[1:]
		}
	}
	return nil
}

func TestLocation(t *testing.T) {
	yes := true
	prefix := func(p string) Match { return Match{Type: MatchTypePrefix, Path: p} }
	regex := func(p string) Match { return Match{Type: MatchTypeRegex, Pattern: p} }
	glob := func(p string) Match { return Match{Type: MatchTypeGlob, Pattern: p} }
	keep := func(to string) Response { return Response{To: to, PreservePath: true} }
	for _, tc := range []struct {
		name  string
		match Match
		resp  Response
		path  string // already decoded once, as fasthttp delivers it
		query string
		want  string // empty: must be rejected
	}{
		{"prefix no slash", prefix("/old"), keep("https://example.com"), "/old/a", "", "https://example.com/a"},
		{"prefix no suffix", prefix("/old"), keep("https://example.com"), "/old", "", "https://example.com"},
		{"prefix into path", prefix("/gh/"), keep("https://github.com/myorg/"), "/gh/repo", "", "https://github.com/myorg/repo"},
		{"join adds slash", prefix("/gh/"), keep("https://github.com/myorg"), "/gh/repo", "", "https://github.com/myorg/repo"},
		{"userinfo", prefix("/old/"), keep("https://example.com"), "/old/@evil.com/x", "", "https://example.com/@evil.com/x"},
		{"encoded dots", prefix("/gh/"), keep("https://github.com/myorg/"), "/gh/%2e%2e/evilorg/repo", "", ""},
		{"double encoded dots", prefix("/gh/"), keep("https://github.com/myorg/"), "/gh/%252e%252e/evilorg", "", ""},
		{"encoded slash", prefix("/gh/"), keep("https://github.com/myorg/"), "/gh/..%2fevilorg", "", ""},
		{"encoded backslash", prefix("/gh/"), keep("https://github.com/myorg/"), `/gh/..%5cevilorg`, "", ""},
		{"raw backslash", prefix("/gh/"), keep("https://github.com/myorg/"), `/gh/..\evilorg`, "", ""},
		{"path parameter dots", prefix("/gh/"), keep("https://github.com/myorg/"), `/gh/..;x/evilorg`, "", ""},
		{"invalid escape hides dots", prefix("/gh/"), keep("https://github.com/myorg/"), "/gh/%zz/%2e%2e/evil", "", ""},
		{"query and fragment injection", prefix("/gh/"), keep("https://github.com/myorg/"), "/gh/a?x=1#f", "", "https://github.com/myorg/a%3Fx=1%23f"},
		{"crlf", prefix("/gh/"), keep("https://github.com/myorg/"), "/gh/a\r\nSet-Cookie:x", "", ""},
		{"percent literal", prefix("/gh/"), keep("https://github.com/myorg/"), "/gh/100%", "", "https://github.com/myorg/100%25"},
		{"space", prefix("/gh/"), keep("https://github.com/myorg/"), "/gh/a b", "", "https://github.com/myorg/a%20b"},
		{"dots in a name", prefix("/gh/"), keep("https://github.com/myorg/"), "/gh/a..b/...", "", "https://github.com/myorg/a..b/..."},
		{"relative stays relative", prefix("/rel/"), keep("/"), "/rel/x", "", "/x"},
		{"relative protocol-relative", prefix("/rel/"), keep("/"), "/rel//evil.com", "", "/evil.com"},
		{"relative encoded protocol-relative", prefix("/rel/"), keep("/"), "/rel/%2fevil.com", "", ""},
		{"relative backslash", prefix("/rel/"), keep("/"), `/rel/\evil.com`, "", ""},
		{"exact ignores request", Match{Type: MatchTypeExact, Path: "/a"}, Response{To: "/login"}, "/a", "", "/login"},
		{"query merge", Match{Type: MatchTypeExact, Path: "/q"}, Response{To: "https://e.com/?a=1", PreserveQuery: &yes}, "/q", "b=2", "https://e.com/?a=1&b=2"},
		{"query before fragment", Match{Type: MatchTypeExact, Path: "/q"}, Response{To: "https://e.com/#sec", PreserveQuery: &yes}, "/q", "b=2", "https://e.com/?b=2#sec"},
		{"query not preserved", Match{Type: MatchTypeExact, Path: "/q"}, Response{To: "https://e.com/"}, "/q", "b=2", "https://e.com/"},
		{"capture", regex(`^/product/(\d+)$`), Response{To: "https://shop.example.com/item/$1"}, "/product/7", "", "https://shop.example.com/item/7"},
		{"unanchored", regex(`product/(\d+)`), Response{To: "https://shop.example.com/item/$1"}, "/x/product/7/tail", "", "https://shop.example.com/item/7"},
		{"braced and named", regex(`^/(?P<a>\w+)/(\w+)$`), Response{To: "https://e.com/${a}_$2"}, "/x/y", "", "https://e.com/x_y"},
		{"literal dollar", regex(`^/(\w+)$`), Response{To: "https://e.com/$1?$$top=1"}, "/x", "", "https://e.com/x?$top=1"},
		{"capture dots", regex(`^/t/(.+)$`), Response{To: "https://e.com/base/$1"}, "/t/%2e%2e/x", "", ""},
		{"captures joined into dots", regex(`^/(.)/(.)/(.*)$`), Response{To: "https://e.com/base/$1$2/$3"}, "/./././x", "", ""},
		{"capture query injection", regex(`^/s/(.+)$`), Response{To: "https://e.com/?q=$1"}, "/s/a&admin=1#x", "", "https://e.com/?q=a%26admin%3D1%23x"},
		{"capture protocol-relative", regex(`^/r(.*)$`), Response{To: "/$1"}, "/r//evil.com", "", "/evil.com"},
		{"glob deep", glob("/legacy/**"), keep("https://new.example.com/"), "/legacy/a/b", "", "https://new.example.com/a/b"},
		{"glob middle", glob("/docs/*/guide"), keep("https://docs.example.com/"), "/docs/v1/guide", "", "https://docs.example.com/v1/guide"},
		{"glob escape", glob("/legacy/**"), keep("https://new.example.com/base/"), "/legacy/%2e%2e/b", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := ruleOf(t, tc.match, tc.resp)
			got, err := r.Location(tc.path, capturesOf(r, tc.path), tc.query)
			if tc.want == "" {
				if err == nil {
					t.Fatalf("want rejection, got %q", got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func FuzzLocation(f *testing.F) {
	for _, s := range []string{"@evil.com", "/%2e%2e/x", "//evil.com", `\evil`, "%25252e%25252e/", ".evil.com", ":80@e", "..;/"} {
		f.Add(s)
	}
	abs := ruleOf(f, Match{Type: MatchTypePrefix, Path: "/p/"}, Response{To: "https://good.example/base/", PreservePath: true})
	capt := ruleOf(f, Match{Type: MatchTypeRegex, Pattern: `(?s)^/p/(.*)$`}, Response{To: "https://good.example/base/$1"})
	rel := ruleOf(f, Match{Type: MatchTypePrefix, Path: "/p/"}, Response{To: "/base/", PreservePath: true})
	root := ruleOf(f, Match{Type: MatchTypePrefix, Path: "/p/"}, Response{To: "/", PreservePath: true})
	f.Fuzz(func(t *testing.T, s string) {
		p := "/p/" + s
		for _, r := range []*Rule{abs, capt, rel, root} {
			caps := capturesOf(r, p)
			if r == capt && caps == nil {
				continue
			}
			loc, err := r.Location(p, caps, "")
			if err != nil {
				continue
			}
			u, err := url.Parse(loc)
			if err != nil {
				t.Fatalf("unparsable %q: %v", loc, err)
			}
			wantHost, base := "good.example", "/base/"
			if r == rel || r == root {
				wantHost = ""
			}
			if r == root {
				base = "/"
			}
			if u.Host != wantHost || u.User != nil || (wantHost == "" && (u.Scheme != "" || strings.HasPrefix(loc, "//"))) {
				t.Fatalf("host changed: %q -> %q", p, loc)
			}
			dec := u.EscapedPath()
			for i := 0; i < 12; i++ {
				clean := path.Clean(strings.ReplaceAll(dec, `\`, "/")) + "/"
				if !strings.HasPrefix(clean, base) {
					t.Fatalf("escaped %s after %d decodes: %q -> %q", base, i, p, loc)
				}
				dec = unescapeLenient(dec)
			}
		}
	})
}

func TestDestination_SchemesAndPercent(t *testing.T) {
	for to, want := range map[string]string{
		"https:example.com":            "",
		"http:/example.com":            "",
		"javascript:alert(1)":          "",
		"JavaScript://x/%0aalert(1)":   "",
		"data:text/html,x":             "",
		"vbscript:x":                   "",
		"mailto:a@example.com":         "mailto:a@example.com",
		"myapp://open/x":               "myapp://open/x",
		"https://example.com/100%":     "https://example.com/100%25",
		"https://example.com/%%20%%zz": "https://example.com/%25%20%25%25zz",
		"https://example.com/50%-off":  "https://example.com/50%25-off",
		"https://example.com/a%20b?%4": "https://example.com/a%20b?%254",
	} {
		r := Rule{Match: Match{Type: MatchTypeExact, Path: "/a"}, Redirect: Redirect{Status: 301, To: to}}
		got, err := r.Location("/a", nil, "")
		if (err != nil) != (want == "") || got != want {
			t.Errorf("%s: got %q, error %v", to, got, err)
		}
	}
}
