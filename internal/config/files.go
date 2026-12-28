package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Files is what a configuration path consists of.
type Files struct {
	YAML  []string // in the order in which they are merged
	Dirs  []string // directories whose content matters, without links
	Links []string // links on the way, which can be replaced
}

// FindFiles lists the YAML files below path, which may be a file. Links are
// followed, also to directories, but each file and directory counts once,
// however it is reached. Hidden entries are skipped: Kubernetes mounts a
// ConfigMap as links into a hidden ..data directory.
func FindFiles(path string) (*Files, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("accessing path: %w", err)
	}
	f := &Files{}
	seen := map[string]bool{}
	if info.IsDir() {
		err = f.walk(filepath.Clean(path), seen)
	} else {
		err = f.add(filepath.Clean(path), seen)
	}
	if err != nil {
		return nil, err
	}
	slices.Sort(f.YAML)
	return f, nil
}

// resolve returns the real path and notes the links that lead to it.
func (f *Files) resolve(path string) (string, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	for range 255 { // the usual limit for a chain of links
		target, err := os.Readlink(path)
		if err != nil {
			break // not a link
		}
		f.Links = append(f.Links, path)
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		path = target
	}
	return real, nil
}

func (f *Files) add(path string, seen map[string]bool) error {
	real, err := f.resolve(path)
	if err != nil {
		return err
	}
	if !seen[real] {
		seen[real] = true
		f.YAML = append(f.YAML, path)
		for _, dir := range []string{filepath.Dir(path), filepath.Dir(real)} {
			if !slices.Contains(f.Dirs, dir) {
				f.Dirs = append(f.Dirs, dir)
			}
		}
	}
	return nil
}

func (f *Files) walk(dir string, seen map[string]bool) error {
	real, err := f.resolve(dir)
	if err != nil {
		return err
	}
	if seen[real] {
		return nil
	}
	seen[real] = true
	if !slices.Contains(f.Dirs, real) {
		f.Dirs = append(f.Dirs, real)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		ext := filepath.Ext(path)
		isYAML := ext == ".yaml" || ext == ".yml"
		info, err := os.Stat(path)
		switch {
		case err != nil && !isYAML: // a dangling link that is none of our business
		case err != nil:
			return err
		case info.IsDir():
			if err := f.walk(path, seen); err != nil {
				return err
			}
		case isYAML:
			if err := f.add(path, seen); err != nil {
				return err
			}
		}
	}
	return nil
}
