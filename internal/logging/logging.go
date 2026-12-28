// Package logging sets up the global logger.
package logging

import (
	"fmt"
	"io"
	"os"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"gopkg.in/natefinch/lumberjack.v2"

	"github.com/PlatformNerds/the-redirector/internal/config"
)

// Setup configures the global logger to write to stderr and, if configured, to
// a rotated file, which always gets JSON. The returned function closes the
// file.
func Setup(cfg config.LoggingConfig) (closeFile func() error, err error) {
	level := zerolog.InfoLevel
	if cfg.Level != "" {
		if level, err = zerolog.ParseLevel(cfg.Level); err != nil {
			return nil, fmt.Errorf("log level: %w", err)
		}
	}
	var out io.Writer = os.Stderr
	switch cfg.Format {
	case "", "json":
	case "console":
		out = console(os.Stderr)
	default:
		return nil, fmt.Errorf("log format must be json or console, got %q", cfg.Format)
	}

	closeFile = func() error { return nil }
	if f := cfg.File; f != nil && f.Path != "" {
		file := &lumberjack.Logger{
			Filename:   f.Path,
			MaxSize:    orDefault(f.MaxSizeMB, 100),
			MaxBackups: orDefault(f.MaxBackups, 5),
			MaxAge:     orDefault(f.MaxAgeDays, 30),
			Compress:   f.Compress == nil || *f.Compress,
		}
		// Find out now if the file cannot be written.
		if _, err := file.Write(nil); err != nil {
			return nil, fmt.Errorf("log file: %w", err)
		}
		out = zerolog.MultiLevelWriter(out, file)
		closeFile = file.Close
	}

	zerolog.SetGlobalLevel(level)
	zerolog.TimeFieldFormat = time.RFC3339Nano
	log.Logger = zerolog.New(out).With().Timestamp().Logger()
	return closeFile, nil
}

// console formats for people. Fields are quoted by the writer if they contain
// special characters, but messages are not.
func console(out io.Writer) io.Writer {
	return zerolog.ConsoleWriter{Out: out, TimeFormat: "15:04:05", FormatMessage: func(msg any) string {
		if msg == nil {
			return ""
		}
		return Clean(fmt.Sprint(msg))
	}}
}

func orDefault(value, def int) int {
	if value == 0 {
		return def
	}
	return value
}
