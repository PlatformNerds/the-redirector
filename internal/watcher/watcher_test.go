package watcher

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func write(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(time.Now().String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

func start(t *testing.T, path string, includes ...string) <-chan struct{} {
	t.Helper()
	reloads := make(chan struct{}, 10)
	w, err := New(ConfigFiles(path, func() []string { return includes }), 50*time.Millisecond,
		func() error { reloads <- struct{}{}; return nil })
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return reloads
}

// expect waits for exactly want reloads.
func expect(t *testing.T, what string, reloads <-chan struct{}, want int) {
	t.Helper()
	timeout := 400 * time.Millisecond
	if want > 0 {
		timeout = 5 * time.Second
	}
	for got := 0; ; got++ {
		select {
		case <-reloads:
			timeout = 400 * time.Millisecond
		case <-time.After(timeout):
			if got != want {
				t.Errorf("%s: %d reloads, want %d", what, got, want)
			}
			return
		}
	}
}

func TestFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	include := filepath.Join(dir, "rules", "a.csv")
	write(t, path)
	write(t, include)
	reloads := start(t, path, "rules/a.csv")

	for range 5 {
		write(t, path)
		time.Sleep(5 * time.Millisecond)
	}
	expect(t, "burst of writes", reloads, 1)

	// Editors write a new file and rename it. This must work repeatedly.
	for range 2 {
		tmp := filepath.Join(dir, "config.yaml.tmp")
		write(t, tmp)
		if err := os.Rename(tmp, path); err != nil {
			t.Fatal(err)
		}
		expect(t, "replaced file", reloads, 1)
	}

	write(t, include)
	expect(t, "included file", reloads, 1)

	write(t, filepath.Join(dir, "notes.txt"))
	write(t, filepath.Join(dir, ".config.yaml.swp"))
	expect(t, "unrelated files", reloads, 0)
}

func TestKubernetesConfigMap(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("replaced symlinks are only reported by inotify")
	}
	for _, isDir := range []bool{false, true} {
		dir := t.TempDir()
		link := func(target, name string) {
			tmp := filepath.Join(dir, "..tmp")
			if err := os.Symlink(target, tmp); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		}
		write(t, filepath.Join(dir, "..v1", "config.yaml"))
		link("..v1", "..data")
		link("..data/config.yaml", "config.yaml")

		path := filepath.Join(dir, "config.yaml")
		if isDir {
			path = dir
		}
		reloads := start(t, path)
		for _, v := range []string{"..v2", "..v3"} {
			write(t, filepath.Join(dir, v, "config.yaml"))
			link(v, "..data")
			expect(t, "ConfigMap update", reloads, 1)
		}
	}
}

func TestDirectory_NewSubdirectory(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a.yaml"))
	reloads := start(t, dir)

	sub := filepath.Join(dir, "team", "b.yaml")
	write(t, sub)
	expect(t, "new subdirectory", reloads, 1)
	write(t, sub)
	expect(t, "file in new subdirectory", reloads, 1)
	if err := os.Remove(sub); err != nil {
		t.Fatal(err)
	}
	expect(t, "removed file", reloads, 1)
}

// The directory of the config can be a link that a deployment moves to the
// next release.
func TestDirectory_IsLink(t *testing.T) {
	tmp := t.TempDir()
	write(t, filepath.Join(tmp, "v1.0", "team", "a.yaml"))
	write(t, filepath.Join(tmp, "v2.0", "team", "a.yaml"))
	point := func(target string) {
		next := filepath.Join(tmp, "next")
		if err := os.Symlink(target, next); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(next, filepath.Join(tmp, "live.d")); err != nil {
			t.Fatal(err)
		}
	}
	point("v1.0")
	reloads := start(t, filepath.Join(tmp, "live.d"))
	write(t, filepath.Join(tmp, "v1.0", "team", "a.yaml"))
	expect(t, "file below the link", reloads, 1)

	point("v2.0")
	if runtime.GOOS == "linux" { // other systems do not report a replaced link
		expect(t, "moved link", reloads, 1)
		write(t, filepath.Join(tmp, "v2.0", "team", "a.yaml"))
		expect(t, "file below the new target", reloads, 1)
	}

	write(t, filepath.Join(tmp, "other.yaml"))
	expect(t, "unrelated file next to the link", reloads, 0)
}
