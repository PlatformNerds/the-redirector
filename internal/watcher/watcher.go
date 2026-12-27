// Package watcher reloads the configuration when its files change.
package watcher

import (
	"context"
	"io/fs"
	"path/filepath"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/rs/zerolog/log"
)

// Watcher watches directories rather than files: editors, and Kubernetes when
// it updates a ConfigMap, replace files instead of writing to them, and a
// watch on the old file would never fire again.
type Watcher struct {
	fs       *fsnotify.Watcher
	dirs     func() []string
	debounce time.Duration
	reload   func() error
}

// New creates a watcher. dirs lists the directories to watch and is asked
// again after every reload. reload runs once no change was seen for the
// debounce period.
func New(dirs func() []string, debounce time.Duration, reload func() error) (*Watcher, error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	if debounce <= 0 {
		debounce = 500 * time.Millisecond
	}
	watcher := &Watcher{fs: w, dirs: dirs, debounce: debounce, reload: reload}
	watcher.addDirs()
	return watcher, nil
}

// addDirs is safe to repeat; a directory is only watched once.
func (w *Watcher) addDirs() {
	for _, dir := range w.dirs() {
		if err := w.fs.Add(dir); err != nil {
			log.Warn().Err(err).Str("path", dir).Msg("Cannot watch directory for config changes")
		}
	}
}

// Run handles changes until ctx ends.
func (w *Watcher) Run(ctx context.Context) {
	defer w.fs.Close()
	timer := time.NewTimer(0)
	timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case event := <-w.fs.Events:
			if relevant(event) {
				log.Debug().Str("path", event.Name).Stringer("op", event.Op).Msg("Config file changed")
				timer.Reset(w.debounce)
			}
		case err := <-w.fs.Errors:
			// Events may have been lost, so look again.
			log.Warn().Err(err).Msg("Watching config files")
			timer.Reset(w.debounce)
		case <-timer.C:
			if err := w.reload(); err != nil {
				log.Error().Err(err).Msg("Reload failed, keeping the previous configuration")
			}
			w.addDirs()
		}
	}
}

func relevant(event fsnotify.Event) bool {
	if event.Op == fsnotify.Chmod {
		return false
	}
	name := filepath.Base(event.Name)
	if name == "..data" { // Kubernetes swaps this link to publish a new version
		return true
	}
	if strings.HasPrefix(name, ".") {
		return false
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".yaml", ".yml", ".csv", "": // no extension: probably a directory
		return true
	}
	return false
}

// ConfigDirs returns the directories that hold the config at path: its
// visible subdirectories if it is a directory, otherwise the parent directory
// and those of the given included files.
func ConfigDirs(path string, isDir bool, includes []string) []string {
	if !isDir {
		base := filepath.Dir(path)
		dirs := []string{base}
		for _, include := range includes {
			dirs = append(dirs, filepath.Dir(filepath.Join(base, include)))
		}
		return dirs
	}
	var dirs []string
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		if p != path && strings.HasPrefix(d.Name(), ".") {
			return filepath.SkipDir
		}
		dirs = append(dirs, p)
		return nil
	})
	return dirs
}
