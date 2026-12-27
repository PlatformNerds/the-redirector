package logging

import (
	"strings"
	"unicode"
)

// Clean replaces everything that is not a visible character, for output to a
// terminal. That covers escape sequences and characters that reorder text.
func Clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return '\uFFFD'
	}, s)
}

// CleanError is Clean for the message of an error. Further lines of the
// message stay, but indented, so that they do not look like other output.
func CleanError(err error) string {
	lines := strings.Split(err.Error(), "\n")
	for i := range lines {
		lines[i] = Clean(lines[i])
	}
	return strings.Join(lines, "\n  ")
}
