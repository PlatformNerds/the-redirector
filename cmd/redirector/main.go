// Command redirector serves redirects.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/PlatformNerds/the-redirector/internal/config"
	"github.com/PlatformNerds/the-redirector/internal/logging"
	"github.com/PlatformNerds/the-redirector/internal/server"
	"github.com/PlatformNerds/the-redirector/internal/watcher"
)

// Set by the build
var (
	version   = "dev"
	buildTime = "unknown"
)

func main() {
	args := os.Args[1:]
	command := ""
	if len(args) > 0 {
		command = args[0]
	}
	var err error
	switch command {
	case "sync":
		err = triggerReload(args[1:], os.Stdout)
	case "version":
		printVersion()
	case "help", "-h", "-help", "--help":
		fmt.Print(helpText)
	default:
		err = serve(args)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func printVersion() { fmt.Printf("The Redirector %s (built %s)\n", version, buildTime) }

const helpText = `The Redirector - High-performance URL redirect service

Usage:
  redirector [flags]           Start the redirect server
  redirector sync [flags]      Make a running server read its local config again
  redirector version           Show version information
  redirector help              Show this help

Server flags:
  -config string         Path to configuration file or directory (default "config.yaml")
  -log-level string      Log level: debug, info, warn, error (overrides logging.level)
  -watch                 Watch configuration for changes (default true)
  -watch-debounce dur    Debounce duration for reload (default 500ms)

Sync flags:
  -url string            Management API URL (default "http://localhost:8081")
  -api-key string        API key; prefer the REDIRECTOR_API_KEY environment variable
  -timeout duration      Request timeout (default 10s)

Signals:
  SIGHUP                 Read the local config again
  SIGTERM, SIGINT        Drain and stop; a second signal stops at once

Examples:
  redirector -config /etc/redirector/config.yaml
  redirector -config ./config/ -watch=true
  REDIRECTOR_API_KEY=... redirector sync -url http://redirector:8081
`

func triggerReload(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("sync", flag.ExitOnError)
	url := flags.String("url", "http://localhost:8081", "Management API URL")
	apiKey := flags.String("api-key", "", "API key (default: $REDIRECTOR_API_KEY)")
	timeout := flags.Duration("timeout", 10*time.Second, "Request timeout")
	_ = flags.Parse(args) // exits on error
	if *apiKey == "" {
		*apiKey = os.Getenv("REDIRECTOR_API_KEY")
	}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, strings.TrimSuffix(*url, "/")+"/api/v1/reload", nil)
	if err != nil {
		return err
	}
	if *apiKey != "" {
		req.Header.Set("X-API-Key", *apiKey)
	}
	client := &http.Client{
		Timeout: *timeout,
		// A redirect would take the API key somewhere else.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return fmt.Errorf("reading response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("reload failed (HTTP %d): %q", resp.StatusCode, body)
	}
	_, _ = fmt.Fprintf(out, "Reloaded: %s\n", strings.TrimSpace(string(body)))
	return nil
}

func serve(args []string) error {
	flags := flag.NewFlagSet("redirector", flag.ExitOnError)
	configPath := flags.String("config", "config.yaml", "Path to configuration file or directory")
	logLevel := flags.String("log-level", "", "Log level (debug, info, warn, error); overrides logging.level")
	watchConfig := flags.Bool("watch", true, "Watch configuration for changes and hot-reload")
	watchDebounce := flags.Duration("watch-debounce", 500*time.Millisecond, "Debounce duration for config reload")
	showVersion := flags.Bool("version", false, "Show version and exit")
	_ = flags.Parse(args) // exits on error
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q (see redirector help)", flags.Arg(0))
	}
	if *showVersion {
		printVersion()
		return nil
	}

	info, err := os.Stat(*configPath)
	if err != nil {
		return err
	}
	cfg, err := config.LoadDirectory(*configPath)
	if err != nil {
		return err
	}
	var logCfg config.LoggingConfig
	if cfg.Logging != nil {
		logCfg = *cfg.Logging
	}
	if *logLevel != "" {
		logCfg.Level = *logLevel
	}
	closeLog, err := logging.Setup(logCfg)
	if err != nil {
		return err
	}
	defer func() { _ = closeLog() }()
	log.Info().Str("version", version).Str("config", *configPath).Bool("watch", *watchConfig).
		Int("rules", len(cfg.Rules)).Msg("Starting The Redirector")

	srv, err := server.New(cfg, *configPath, server.WithBuildInfo(version, "", buildTime))
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, stop) // a second signal ends the process at once

	reload := func() error { return srv.ReloadConfig(*configPath) }
	hangup := make(chan os.Signal, 1)
	signal.Notify(hangup, syscall.SIGHUP)
	go func() {
		for range hangup {
			if err := reload(); err != nil {
				log.Error().Err(err).Msg("Reload failed, keeping the previous configuration")
			}
		}
	}()

	if *watchConfig {
		dirs := func() []string { return watcher.ConfigDirs(*configPath, info.IsDir(), srv.Config().RulesInclude) }
		w, err := watcher.New(dirs, *watchDebounce, reload)
		if err != nil {
			return fmt.Errorf("watching config (disable with -watch=false): %w", err)
		}
		go w.Run(ctx)
	}
	return srv.Start(ctx)
}
