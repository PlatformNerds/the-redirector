// Package watcher reloads the configuration when its files change.
package watcher

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/rs/zerolog/log"

	"github.com/PlatformNerds/the-redirector/internal/config"
)

// Watcher watches directories rather than files: editors, and Kubernetes when
// it updates a ConfigMap, replace files instead of writing to them, and a
// watch on the old file would never fire again.
type Watcher struct {
	fs       *fsnotify.Watcher
	find     func() (*config.Files, error)
	dirs     map[string]bool // every relevant file in them counts
	links    map[string]bool // only these in their directories count
	debounce time.Duration
	reload   func() error
}

// New creates a watcher. find lists what to watch and is asked again after
// every reload. reload runs once no change was seen for the
// debounce period.
func New(find func() (*config.Files, error), debounce time.Duration, reload func() error) (*Watcher, error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	if debounce <= 0 {
		debounce = 500 * time.Millisecond
	}
	watcher := &Watcher{fs: w, find: find, dirs: map[string]bool{}, links: map[string]bool{}, debounce: debounce, reload: reload}
	watcher.addDirs()
	return watcher, nil
}

// addDirs is safe to repeat; a directory is only watched once.
func (w *Watcher) addDirs() {
	files, err := w.find()
	if err != nil {
		log.Warn().Err(err).Msg("Cannot find the config files to watch, keeping the known ones")
		return
	}
	watch := func(dir string) {
		if err := w.fs.Add(dir); err != nil {
			log.Warn().Err(err).Str("path", dir).Msg("Cannot watch directory for config changes")
		}
	}
	for _, dir := range files.Dirs {
		w.dirs[dir] = true
		watch(dir)
	}
	for _, link := range files.Links {
		w.links[link] = true
		watch(filepath.Dir(link))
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
			if w.relevant(event) {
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

func (w *Watcher) relevant(event fsnotify.Event) bool {
	if event.Op == fsnotify.Chmod {
		return false
	}
	event.Name = filepath.Clean(event.Name)
	if w.links[event.Name] {
		return true
	}
	if !w.dirs[filepath.Dir(event.Name)] {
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
	info, err := os.Stat(event.Name)
	return err == nil && info.IsDir()
}

// ConfigFiles returns a function that finds what to watch for the config at
// path. includes returns the rules_include entries of a single file.
func ConfigFiles(path string, includes func() []string) func() (*config.Files, error) {
	return func() (*config.Files, error) {
		files, err := config.FindFiles(path)
		if err != nil {
			return nil, err
		}
		if len(files.YAML) == 1 {
			for _, include := range includes() {
				files.Dirs = append(files.Dirs, filepath.Dir(filepath.Join(filepath.Dir(files.YAML[0]), include)))
			}
		}
		return files, nil
	}
}
