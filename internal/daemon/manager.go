package daemon

import (
	"context"
	"log"
	"path/filepath"
	"sync"
	"time"

	"sync-drive/internal/client"
)

type Manager struct {
	configPath string
	logf       func(format string, args ...any)

	mu       sync.RWMutex
	config   Config
	watchers []*client.Watcher
	trigger  chan string
	reload   chan struct{}

	foldersMu sync.Mutex
	folders   map[string]*client.FolderSyncer
}

func NewManager(configPath string, logf func(format string, args ...any)) (*Manager, error) {
	cfg, err := LoadConfig(configPath)
	if err != nil {
		return nil, err
	}
	if logf == nil {
		logf = log.Printf
	}
	return &Manager{
		configPath: configPath,
		logf:       logf,
		config:     cfg,
		trigger:    make(chan string, 8),
		reload:     make(chan struct{}, 1),
		folders:    make(map[string]*client.FolderSyncer),
	}, nil
}

func (m *Manager) Config() Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.config
}

func (m *Manager) Save(cfg Config) error {
	if err := SaveConfig(m.configPath, cfg); err != nil {
		return err
	}
	m.mu.Lock()
	m.config = normalize(cfg)
	m.mu.Unlock()
	// Stop and replace all folder syncers so stale goroutines cannot run
	// scans against the old config or state.
	m.stopFolders()
	if err := m.ReloadWatchers(); err != nil {
		return err
	}
	select {
	case m.reload <- struct{}{}:
	default:
	}
	return nil
}

// PushAll resets the local sync state for every enabled folder and immediately
// uploads all local files to the server, bypassing the remote manifest check.
// Use this when pointing at a fresh server that has no files or manifest yet.
func (m *Manager) PushAll() error {
	cfg := m.Config()
	for _, folder := range cfg.Folders {
		if folder.LocalPath == "" {
			continue
		}
		abs, err := filepath.Abs(folder.LocalPath)
		if err != nil {
			return err
		}
		if err := client.SaveState(abs, client.NewState()); err != nil {
			return err
		}
	}
	m.stopFolders()

	for _, folder := range cfg.Folders {
		if !folder.Enabled || folder.LocalPath == "" || folder.RemotePath == "" {
			continue
		}
		name := folder.Name
		if name == "" {
			name = folder.RemotePath
		}
		fs, err := m.getFolderSyncer(cfg, folder, name)
		if err != nil {
			m.logf("push-all folder %s: %v", name, err)
			continue
		}
		fs.ForceUpload()
	}
	return nil
}

type FolderStatusEntry struct {
	Name   string              `json:"name"`
	Status client.FolderStatus `json:"status"`
}

func (m *Manager) Statuses() []FolderStatusEntry {
	cfg := m.Config()
	m.foldersMu.Lock()
	defer m.foldersMu.Unlock()
	result := make([]FolderStatusEntry, 0, len(cfg.Folders))
	for _, folder := range cfg.Folders {
		name := folder.Name
		if name == "" {
			name = folder.RemotePath
		}
		entry := FolderStatusEntry{Name: name}
		if fs, ok := m.folders[folder.LocalPath]; ok {
			entry.Status = fs.Status()
		}
		result = append(result, entry)
	}
	return result
}

// stopFolders stops all running FolderSyncers and resets the folders map.
// Must be called while NOT holding foldersMu.
func (m *Manager) stopFolders() {
	m.foldersMu.Lock()
	old := m.folders
	m.folders = make(map[string]*client.FolderSyncer)
	m.foldersMu.Unlock()
	for _, fs := range old {
		fs.Stop()
	}
}

func (m *Manager) Trigger(reason string) {
	select {
	case m.trigger <- reason:
	default:
	}
}

func (m *Manager) Run(ctx context.Context) error {
	if err := m.ReloadWatchers(); err != nil {
		m.logf("watch setup failed: %v", err)
	}
	m.SyncAll("startup")

	ticker := time.NewTicker(m.Config().IntervalDuration())
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			m.closeWatchers()
			return nil
		case <-m.reload:
			ticker.Stop()
			ticker = time.NewTicker(m.Config().IntervalDuration())
		case reason := <-m.trigger:
			m.syncAfterDebounce(reason)
		case <-ticker.C:
			m.SyncAll("interval")
		}
	}
}

func (m *Manager) syncAfterDebounce(reason string) {
	timer := time.NewTimer(m.Config().DebounceDuration())
	defer timer.Stop()

	for {
		select {
		case next := <-m.trigger:
			reason = next
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(m.Config().DebounceDuration())
		case <-timer.C:
			m.SyncAll(reason)
			m.drainTriggers()
			return
		}
	}
}

func (m *Manager) drainTriggers() {
	for {
		select {
		case <-m.trigger:
		default:
			return
		}
	}
}

// ManualSync is called when the user explicitly requests a sync from the UI.
// Unlike the automatic interval sync, it falls back to ForceUpload for folders
// whose remote has no manifest yet (fresh server), so users can bootstrap a new
// server with a single click instead of seeing "manifest missing; skipping".
func (m *Manager) ManualSync() {
	m.logf("sync triggered: manual")
	cfg := m.Config()
	for _, folder := range cfg.Folders {
		if !folder.Enabled || folder.LocalPath == "" || folder.RemotePath == "" {
			continue
		}
		name := folder.Name
		if name == "" {
			name = folder.RemotePath
		}
		fs, err := m.getFolderSyncer(cfg, folder, name)
		if err != nil {
			m.logf("folder %s: init error: %v", name, err)
			continue
		}
		fs.SyncOrForceUpload()
	}
}

// SyncAll triggers a scan on every enabled folder and returns immediately.
// Each folder's workers continue processing files independently; a large upload
// in one folder never delays any other file or folder.
func (m *Manager) SyncAll(reason string) {
	m.logf("sync triggered: %s", reason)
	cfg := m.Config()
	for _, folder := range cfg.Folders {
		if !folder.Enabled || folder.LocalPath == "" || folder.RemotePath == "" {
			continue
		}
		name := folder.Name
		if name == "" {
			name = folder.RemotePath
		}
		fs, err := m.getFolderSyncer(cfg, folder, name)
		if err != nil {
			m.logf("folder %s: init error: %v", name, err)
			continue
		}
		fs.Trigger()
	}
}

// getFolderSyncer returns the existing FolderSyncer for a folder, creating it if needed.
func (m *Manager) getFolderSyncer(cfg Config, folder FolderConfig, name string) (*client.FolderSyncer, error) {
	key := folder.LocalPath

	m.foldersMu.Lock()
	defer m.foldersMu.Unlock()

	if fs, ok := m.folders[key]; ok {
		return fs, nil
	}

	remote := client.NewRemote(cfg.ServerURL, cfg.Token).WithPrefix(folder.RemotePath)
	fs, err := client.NewFolderSyncer(
		folder.LocalPath,
		remote,
		folder.Mode,
		0,
		func(format string, args ...any) {
			m.logf("folder %s: "+format, append([]any{name}, args...)...)
		},
	)
	if err != nil {
		return nil, err
	}
	m.folders[key] = fs
	return fs, nil
}

func (m *Manager) ReloadWatchers() error {
	m.closeWatchers()
	cfg := m.Config()
	var watchers []*client.Watcher
	for _, folder := range cfg.Folders {
		if !folder.Enabled || folder.LocalPath == "" || folder.Mode == client.ModePull {
			continue
		}
		w, err := client.NewWatcher(folder.LocalPath, m.logf)
		if err != nil {
			m.logf("watch disabled for %s: %v", folder.LocalPath, err)
			continue
		}
		watchers = append(watchers, w)
		go func(name string, w *client.Watcher, folder FolderConfig) {
			for range w.Events() {
				paths := w.DrainDirty()
				if len(paths) == 0 {
					continue
				}
				fs, err := m.getFolderSyncer(m.Config(), folder, name)
				if err != nil {
					m.logf("folder %s: init error: %v", name, err)
					continue
				}
				fs.TriggerFile(paths)
			}
		}(folder.Name, w, folder)
	}
	m.mu.Lock()
	m.watchers = watchers
	m.mu.Unlock()
	return nil
}

func (m *Manager) closeWatchers() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, w := range m.watchers {
		_ = w.Close()
	}
	m.watchers = nil
}
