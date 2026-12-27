package logging

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/PlatformNerds/the-redirector/internal/config"
)

func TestSetup(t *testing.T) {
	oldLogger, oldLevel := log.Logger, zerolog.GlobalLevel()
	defer func() { log.Logger = oldLogger; zerolog.SetGlobalLevel(oldLevel) }()

	path := filepath.Join(t.TempDir(), "app.log")
	closeFile, err := Setup(config.LoggingConfig{Level: "warn", File: &config.LogFileConfig{Path: path}})
	if err != nil {
		t.Fatal(err)
	}
	log.Info().Msg("hidden")
	log.Warn().Msg("shown")
	if err := closeFile(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(data); strings.Contains(got, "hidden") || !strings.Contains(got, `"message":"shown"`) {
		t.Errorf("log file: %s", got)
	}

	for _, bad := range []config.LoggingConfig{
		{Level: "loud"},
		{Format: "xml"},
		{File: &config.LogFileConfig{Path: filepath.Join(path, "below-a-file", "app.log")}},
	} {
		if _, err := Setup(bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

// Names and paths in messages come from other people's repositories and from
// requests. They must not control the terminal of whoever reads the log.
func TestConsole_ShowsControlCharacters(t *testing.T) {
	var out strings.Builder
	logger := zerolog.New(console(&out))
	logger.Warn().Str("rule", "a\x1b[31m\u009b").Err(errors.New("b\x1b]0;x\a\nfake")).Msg("c\x1b[2J\u202e\r")
	got := out.String()
	for _, bad := range []string{"\x1b[31m\u009b", "\x1b]", "\x1b[2J", "\u202e", "\a", "\r", "\u009b"} {
		if strings.Contains(got, bad) {
			t.Errorf("%q passed through: %q", bad, got)
		}
	}
	if strings.Count(got, "\n") != 1 || !strings.Contains(got, "fake") {
		t.Errorf("got %q", got)
	}
}
