package config

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// ErrUnsafeDestination is returned when request input would move a redirect
// outside its configured destination.
var ErrUnsafeDestination = errors.New("request does not map to a safe destination")

// destination is a redirect target split into its URL components once, when
// the config is validated. Request input is only ever escaped into the path,
// query or fragment; the origin (scheme and host) is constant.
type destination struct {
	origin   string // "https://host", "//host", "mailto:x", or "" when relative
	path     []token
	query    []token
	fragment []token
	hasQuery bool
	hasFrag  bool
	dynamic  bool // contains regex captures
}

// token is literal text (group == 0) or a regex capture (group >= 1).
type token struct {
	lit   string
	group int
}

var (
	schemeRegex  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)
	percentRegex = regexp.MustCompile(`%([0-9A-Fa-f]{2})?`)
	captureRegex = regexp.MustCompile(`\$(?:\$|\{(\w+)\}|(\w+))`)
)

// parseDestination splits a configured destination. re is the rule's regex,
// or nil when the rule has no captures ("$" is then an ordinary character).
func parseDestination(to string, re *regexp.Regexp) (*destination, error) {
	if re != nil && re.NumSubexp() == 0 {
		re = nil
	}
	if strings.IndexFunc(to, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 || strings.TrimSpace(to) != to {
		return nil, fmt.Errorf("destination %q contains control characters or surrounding whitespace", to)
	}

	d := &destination{}
	rest, frag, hasFrag := strings.Cut(to, "#")
	rest, query, hasQuery := strings.Cut(rest, "?")
	d.hasQuery, d.hasFrag = hasQuery, hasFrag

	if strings.Contains(rest, `\`) {
		return nil, fmt.Errorf("destination %q contains a backslash", to)
	}

	scheme := schemeRegex.FindString(rest)
	path := rest[len(scheme):]
	switch strings.ToLower(scheme) {
	case "http:", "https:":
		if !strings.HasPrefix(path, "//") {
			return nil, fmt.Errorf("destination %q has no host", to)
		}
	case "javascript:", "data:", "vbscript:":
		return nil, fmt.Errorf("destination %q: scheme %s is not allowed", to, scheme)
	}
	switch {
	case strings.HasPrefix(path, "//"):
		authority, p, found := strings.Cut(path[2:], "/")
		path = ""
		if found {
			path = "/" + p
		}
		d.origin = scheme + "//" + authority
		if re != nil && strings.Contains(authority, "$") {
			return nil, fmt.Errorf("destination %q uses a capture in the scheme or host; captures are only allowed after the host", to)
		}
		if u, err := url.Parse(d.origin); err != nil || u.Host == "" {
			return nil, fmt.Errorf("destination %q has an invalid host", to)
		}
	case scheme != "": // opaque URL such as mailto:
		if re != nil && strings.Contains(path, "$") {
			return nil, fmt.Errorf("destination %q uses a capture in the scheme or host", to)
		}
		d.origin, path = rest, ""
	case !strings.HasPrefix(path, "/"):
		return nil, fmt.Errorf(`destination %q must be an absolute URL (https://...) or a path starting with "/"`, to)
	}

	var err error
	if d.path, err = tokenize(path, re); err != nil {
		return nil, err
	}
	if d.query, err = tokenize(query, re); err != nil {
		return nil, err
	}
	if d.fragment, err = tokenize(frag, re); err != nil {
		return nil, err
	}
	for _, part := range [][]token{d.path, d.query, d.fragment} {
		for _, t := range part {
			d.dynamic = d.dynamic || t.group > 0
		}
	}
	if err := checkPath(expand(d.path, nil, noEscape), d.origin == ""); err != nil {
		return nil, fmt.Errorf(`destination %q contains "." or ".." path segments`, to)
	}
	return d, nil
}

func tokenize(s string, re *regexp.Regexp) ([]token, error) {
	if s == "" {
		return nil, nil
	}
	if re == nil {
		return []token{{lit: escapeTemplate(s)}}, nil
	}
	var out []token
	pos := 0
	for _, m := range captureRegex.FindAllStringSubmatchIndex(s, -1) {
		if m[0] > pos {
			out = append(out, token{lit: escapeTemplate(s[pos:m[0]])})
		}
		pos = m[1]
		name := ""
		if m[2] >= 0 {
			name = s[m[2]:m[3]]
		} else if m[4] >= 0 {
			name = s[m[4]:m[5]]
		}
		if name == "" { // "$$" is a literal dollar
			out = append(out, token{lit: "$"})
			continue
		}
		group, err := strconv.Atoi(name)
		if err != nil {
			group = re.SubexpIndex(name)
		}
		if group < 1 || group > re.NumSubexp() {
			return nil, fmt.Errorf("destination refers to $%s, which is not a capture group of the pattern (write $$ for a literal dollar)", name)
		}
		out = append(out, token{group: group})
	}
	if pos < len(s) {
		out = append(out, token{lit: escapeTemplate(s[pos:])})
	}
	return out, nil
}

// escapeLiteral percent-encodes bytes that may not appear in a URL and leaves
// escapes the operator already wrote alone.
func escapeLiteral(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if c := s[i]; c <= ' ' || c >= 0x7f || strings.IndexByte("\"<>\\^`{|}", c) >= 0 {
			fmt.Fprintf(&b, "%%%02X", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// escapeTemplate is escapeLiteral for text of the configuration, in which a
// "%" that does not start an escape is meant literally.
func escapeTemplate(s string) string {
	return escapeLiteral(percentRegex.ReplaceAllStringFunc(s, func(m string) string {
		if m == "%" {
			return "%25"
		}
		return m
	}))
}

func escapePath(s string) string { return (&url.URL{Path: s}).EscapedPath() }
func noEscape(s string) string   { return s }

func expand(tokens []token, captures []string, escape func(string) string) string {
	if len(tokens) == 1 && tokens[0].group == 0 {
		return tokens[0].lit
	}
	var b strings.Builder
	for _, t := range tokens {
		if t.group == 0 {
			b.WriteString(t.lit)
		} else if t.group <= len(captures) {
			b.WriteString(escape(captures[t.group-1]))
		}
	}
	return b.String()
}

// Location builds the Location header value for a request that matched r.
// path is the decoded request path, captures are the regex groups (without
// the full match) and query is the encoded request query. It returns
// ErrUnsafeDestination if the result would leave the configured path.
func (r *Rule) Location(path string, captures []string, query string) (string, error) {
	d := r.dest
	if d == nil { // rule built in code without Validate
		var err error
		if d, err = r.parseDestination(); err != nil {
			return "", err
		}
	}

	out := expand(d.path, captures, escapePath)
	suffix := ""
	if r.Redirect.PreservePath {
		suffix = r.preservedPath(path)
	}
	if suffix != "" {
		out = strings.TrimSuffix(out, "/") + "/" + strings.TrimPrefix(escapePath(suffix), "/")
	}
	if suffix != "" || d.dynamic {
		if d.origin == "" { // "//host" would be read as a new host
			out = "/" + strings.TrimLeft(out, "/")
		}
		if err := checkPath(out, d.origin == ""); err != nil {
			return "", err
		}
	}

	var b strings.Builder
	b.WriteString(d.origin)
	b.WriteString(out)
	sep := byte('?')
	if d.hasQuery {
		b.WriteByte('?')
		q := expand(d.query, captures, url.QueryEscape)
		b.WriteString(q)
		if sep = '&'; q == "" {
			sep = 0
		}
	}
	if query != "" && r.Redirect.PreserveQuery != nil && *r.Redirect.PreserveQuery {
		if sep != 0 {
			b.WriteByte(sep)
		}
		b.WriteString(escapeLiteral(query))
	}
	if d.hasFrag {
		b.WriteByte('#')
		b.WriteString(expand(d.fragment, captures, url.QueryEscape))
	}
	return b.String(), nil
}

func (r *Rule) parseDestination() (*destination, error) {
	re := r.compiledRegex
	if r.Match.Type != MatchTypeRegex {
		re = nil
	}
	return parseDestination(r.Redirect.GetLocation(), re)
}

// preservedPath is the part of path that preserve_path carries over: what
// follows a prefix, or what follows the last "/" before a glob's first
// wildcard (/docs/*/guide keeps "v1/guide" of /docs/v1/guide).
func (r *Rule) preservedPath(path string) string {
	base := ""
	switch r.Match.Type {
	case MatchTypePrefix:
		base = r.Match.Path
	case MatchTypeGlob:
		if i := strings.IndexAny(r.Match.Pattern, "*?"); i >= 0 {
			base = r.Match.Pattern[:strings.LastIndexByte(r.Match.Pattern[:i], '/')+1]
		}
	}
	if base == "" || len(path) < len(base) {
		return ""
	}
	return path[len(base):]
}

// PrefixMatches reports whether prefix matches path at a segment boundary:
// "/old" matches "/old" and "/old/x", but not "/older".
func PrefixMatches(prefix, path string) bool {
	if !strings.HasPrefix(path, prefix) {
		return false
	}
	return len(path) == len(prefix) || strings.HasSuffix(prefix, "/") || path[len(prefix)] == '/'
}

// maxDecodes bounds how many layers of percent-encoding are inspected. Input
// nested deeper than this is rejected.
const maxDecodes = 10

// checkPath rejects an escaped path that contains "." or ".." segments,
// control characters or (for relative destinations) a leading "//", either
// directly or after any number of further decodes by a downstream server.
func checkPath(p string, relative bool) error {
	for i := 0; i < maxDecodes; i++ {
		slashed := strings.ReplaceAll(p, `\`, "/")
		if relative && strings.HasPrefix(slashed, "//") {
			return ErrUnsafeDestination
		}
		for _, seg := range strings.Split(slashed, "/") {
			seg, _, _ = strings.Cut(seg, ";") // "..;x" is ".." to some servers
			if seg == "." || seg == ".." {
				return ErrUnsafeDestination
			}
		}
		for j := 0; j < len(p); j++ {
			if p[j] < 0x20 || p[j] == 0x7f {
				return ErrUnsafeDestination
			}
		}
		next := unescapeLenient(p)
		if next == p {
			return nil
		}
		p = next
	}
	return ErrUnsafeDestination
}

// unescapeLenient decodes one layer of percent-encoding and, unlike
// url.PathUnescape, passes invalid escapes through instead of giving up.
func unescapeLenient(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				out = append(out, byte(v))
				i += 2
				continue
			}
		}
		out = append(out, s[i])
	}
	return string(out)
}
