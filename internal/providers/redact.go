package providers

import (
	"regexp"
	"strings"
)

// SDK errors usually quote the request URL, which can hold credentials in the
// user info (https://user:password@host) or the query (a signature).
var (
	urlRegex  = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://(?:[^\s"'<>\\` + "`" + `]|\\.)*`)
	quotedURL = regexp.MustCompile(`"([A-Za-z][A-Za-z0-9+.-]*://(?:[^"\\]|\\.)*)"`)
	// The same in backquotes, as the AWS SDK writes it.
	backquotedURL = regexp.MustCompile("`([A-Za-z][A-Za-z0-9+.-]*://[^`]*)`")
	// user:password@host without a scheme, as in DNS errors
	userInfo    = regexp.MustCompile(`[^\s/:@"]+:[^\s/@"]+@`)
	secretParam = regexp.MustCompile(`(?i)\b(sig|signature|x-amz-[a-z-]+|sharedaccesssignature|accountkey|password|secret|token|access_token|api_?key)=[^&;\s"']+`)
)

// redactedError hides credentials in the message of an error. The original
// stays available to errors.Is and errors.As, but must not be printed.
type redactedError struct{ err error }

func (e redactedError) Error() string { return redact(e.err.Error()) }
func (e redactedError) Unwrap() error { return e.err }

// clean has to wrap every error that comes from an SDK or an HTTP client
// before it is logged or returned.
func clean(err error) error {
	if err == nil {
		return nil
	}
	return redactedError{err}
}

func redact(s string) string {
	s = quotedURL.ReplaceAllStringFunc(s, func(m string) string { return `"` + redactURL(m[1:len(m)-1]) + `"` })
	s = backquotedURL.ReplaceAllStringFunc(s, func(m string) string { return "`" + redactURL(m[1:len(m)-1]) + "`" })
	s = urlRegex.ReplaceAllStringFunc(s, redactURL)
	s = userInfo.ReplaceAllString(s, "")
	return secretParam.ReplaceAllString(s, "$1=REDACTED")
}

// redactURL works on text, because the URL may be the very thing that could
// not be parsed. An unescaped "/", "?" or "#" in a password must not reveal
// the rest of it, so everything before the last "@" goes.
func redactURL(u string) string {
	scheme, rest, _ := strings.Cut(u, "://")
	if i := strings.LastIndexByte(rest, '@'); i >= 0 {
		if j := strings.IndexAny(rest, "/?#"); j < 0 || i < j || strings.Contains(rest[:j], ":") {
			rest = rest[i+1:]
		}
	}
	if i := strings.IndexAny(rest, "?#"); i >= 0 {
		rest = rest[:i]
	}
	return scheme + "://" + rest
}
