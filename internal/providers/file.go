package providers

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/PlatformNerds/the-redirector/internal/config"
)

func init() {
	// Register the file source at package initialization
	Registry.Register("file", NewFileSource)
}

// FileSource reads configuration from local files.
// The file is local and trusted, so ${VAR} is expanded in it.
type FileSource struct {
	path    string
	options SourceOptions

	mu       sync.Mutex
	lastMod  time.Time
	watcher  chan struct{}
	stopOnce sync.Once
}

// FileSourceConfig configures the file source.
type FileSourceConfig struct {
	Path         string        `yaml:"path"`
	PollInterval time.Duration `yaml:"poll_interval"`
}

// NewFileSource creates a new file-based configuration source.
func NewFileSource(cfg map[string]interface{}) (Source, error) {
	options := DefaultSourceOptions()
	c := FileSourceConfig{PollInterval: options.PollInterval}
	if err := decodeConfig("file", cfg, &c); err != nil {
		return nil, err
	}
	if err := required("file", "path", c.Path); err != nil {
		return nil, err
	}
	if c.PollInterval <= 0 {
		return nil, fmt.Errorf("file source: poll_interval must be positive")
	}
	absPath, err := filepath.Abs(c.Path)
	if err != nil {
		return nil, fmt.Errorf("resolving path: %w", err)
	}
	options.PollInterval = c.PollInterval
	return &FileSource{path: absPath, options: options}, nil
}

// Name returns the source type identifier.
func (f *FileSource) Name() string {
	return "file"
}

// Fetch reads the configuration from the file.
func (f *FileSource) Fetch(ctx context.Context) (*config.Config, error) {
	cfg, err := config.Load(f.path)
	if err != nil {
		return nil, fmt.Errorf("loading config from %s: %w", f.path, err)
	}

	// Update last modified time
	if info, err := os.Stat(f.path); err == nil {
		f.mu.Lock()
		f.lastMod = info.ModTime()
		f.mu.Unlock()
	}

	return cfg, nil
}

// Watch returns a channel that emits configs when the file changes.
func (f *FileSource) Watch(ctx context.Context) (<-chan *config.Config, error) {
	updates := make(chan *config.Config, 1)
	f.watcher = make(chan struct{})

	go func() {
		ticker := time.NewTicker(f.options.PollInterval)
		defer ticker.Stop()
		defer close(updates)

		for {
			select {
			case <-ctx.Done():
				return
			case <-f.watcher:
				return
			case <-ticker.C:
				info, err := os.Stat(f.path)
				if err != nil {
					continue
				}

				f.mu.Lock()
				changed := info.ModTime().After(f.lastMod)
				f.mu.Unlock()

				if changed {
					cfg, err := f.Fetch(ctx)
					if err == nil {
						select {
						case updates <- cfg:
						default:
							// Channel full, skip this update
						}
					}
				}
			}
		}
	}()

	return updates, nil
}

// SupportsWatch returns true - file source supports polling-based watching.
func (f *FileSource) SupportsWatch() bool {
	return true
}

// Validate checks if the file exists and is readable.
func (f *FileSource) Validate(ctx context.Context) error {
	info, err := os.Stat(f.path)
	if err != nil {
		return fmt.Errorf("cannot access file %s: %w", f.path, err)
	}

	if info.IsDir() {
		return fmt.Errorf("path %s is a directory, expected file", f.path)
	}

	// Try to read the file
	file, err := os.Open(f.path)
	if err != nil {
		return fmt.Errorf("cannot open file %s: %w", f.path, err)
	}
	file.Close()

	return nil
}

// Close stops the file watcher.
func (f *FileSource) Close() error {
	f.stopOnce.Do(func() {
		if f.watcher != nil {
			close(f.watcher)
		}
	})
	return nil
}
