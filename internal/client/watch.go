package client

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/fsnotify/fsnotify"
)

type Watcher struct {
	watcher *fsnotify.Watcher
	events  chan struct{}
	done    chan struct{}
	logf    func(format string, args ...any)

	dirtyMu sync.Mutex
	dirty   map[string]struct{}
}

func NewWatcher(root string, logf func(format string, args ...any)) (*Watcher, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}

	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}

	w := &Watcher{
		watcher: fsw,
		events:  make(chan struct{}, 1),
		done:    make(chan struct{}),
		logf:    logf,
		dirty:   make(map[string]struct{}),
	}
	if err := w.addExistingDirs(abs); err != nil {
		_ = fsw.Close()
		return nil, err
	}

	go w.run()
	return w, nil
}

func (w *Watcher) Events() <-chan struct{} {
	return w.events
}

func (w *Watcher) Close() error {
	close(w.done)
	return w.watcher.Close()
}

func (w *Watcher) run() {
	for {
		select {
		case <-w.done:
			return
		case err, ok := <-w.watcher.Errors:
			if !ok {
				return
			}
			w.log("watch error: %v", err)
		case event, ok := <-w.watcher.Events:
			if !ok {
				return
			}
			if w.ignore(event.Name) {
				continue
			}
			if event.Has(fsnotify.Create) {
				w.addDirIfNeeded(event.Name)
			}
			if event.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Remove|fsnotify.Rename|fsnotify.Chmod) != 0 {
				w.signal(event.Name)
			}
		}
	}
}

func (w *Watcher) addExistingDirs(root string) error {
	return filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		if d.Name() == ".syncdrive" {
			return filepath.SkipDir
		}
		return w.watcher.Add(path)
	})
}

func (w *Watcher) addDirIfNeeded(path string) {
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() || filepath.Base(path) == ".syncdrive" {
		return
	}
	if err := w.addExistingDirs(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		w.log("watch add failed for %s: %v", path, err)
	}
}

func (w *Watcher) signal(path string) {
	w.dirtyMu.Lock()
	w.dirty[path] = struct{}{}
	w.dirtyMu.Unlock()
	select {
	case w.events <- struct{}{}:
	default:
	}
}

// DrainDirty returns all accumulated changed paths and clears the set.
func (w *Watcher) DrainDirty() []string {
	w.dirtyMu.Lock()
	defer w.dirtyMu.Unlock()
	paths := make([]string, 0, len(w.dirty))
	for p := range w.dirty {
		paths = append(paths, p)
	}
	clear(w.dirty)
	return paths
}

func (w *Watcher) ignore(path string) bool {
	clean := filepath.Clean(path)
	base := filepath.Base(clean)
	if strings.HasPrefix(base, ".download-") || strings.HasPrefix(base, ".upload-") || strings.HasSuffix(base, ".downloading") {
		return true
	}
	parts := strings.Split(clean, string(os.PathSeparator))
	return slices.Contains(parts, ".syncdrive")
}

func (w *Watcher) log(format string, args ...any) {
	if w.logf != nil {
		w.logf(format, args...)
	}
}
