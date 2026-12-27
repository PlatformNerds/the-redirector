package logging

import (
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
