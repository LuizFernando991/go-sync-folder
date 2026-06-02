package client

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"sync-drive/internal/syncmodel"
	"sync-drive/internal/syncpath"
)

type FolderStatus struct {
	Error    string    `json:"error,omitempty"`
	LastSync time.Time `json:"last_sync,omitempty"`
	Pending  int       `json:"pending"`
}

// FolderSyncer manages continuous, per-file parallel sync for a single folder.
//
// Unlike Syncer (one-shot batch), FolderSyncer keeps a persistent worker pool
// running at all times. When Trigger() is called, a fast scan runs independently
// of any ongoing transfers. Files not already in-flight are submitted immediately
// to idle workers — so a small .txt change syncs right away even if a large
// upload is occupying another worker.
type FolderSyncer struct {
	Remote  *Remote
	Mode    FolderMode
	Workers int
	Logf    func(format string, args ...any)

	root   string // absolute path
	jobsCh chan syncJob
	done   chan struct{} // closed by Stop to cancel scan goroutines

	// scan gate: one scan goroutine at a time, pending flag for re-scan
	scanMu      sync.Mutex
	scanRunning bool
	scanPending bool

	// inflight: files currently being transferred; prevents duplicate work
	inflightMu sync.Mutex
	inflight   map[string]struct{}
	jobsWg     sync.WaitGroup // tracks jobs submitted to jobsCh

	// state kept in memory; updated per-file as transfers complete
	stateMu sync.Mutex
	state   State

	// status: last scan error and last successful transfer time
	statusMu sync.RWMutex
	scanErr  string
	lastSync time.Time
}

// NewFolderSyncer creates a FolderSyncer and starts its worker pool.
func NewFolderSyncer(root string, remote *Remote, mode FolderMode, workers int, logf func(string, ...any)) (*FolderSyncer, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	state, err := LoadState(abs)
	if err != nil {
		return nil, err
	}
	cleanupStaleDownloads(abs)
	if workers <= 0 {
		workers = defaultWorkers
	}
	fs := &FolderSyncer{
		Remote:   remote,
		Mode:     mode,
		Workers:  workers,
		Logf:     logf,
		root:     abs,
		jobsCh:   make(chan syncJob, workers*4),
		done:     make(chan struct{}),
		inflight: make(map[string]struct{}),
		state:    state,
	}
	for range workers {
		go fs.worker()
	}
	return fs, nil
}

// Stop cancels any in-progress scan and shuts down the worker pool.
// Must be called when the FolderSyncer is no longer needed to prevent
// stale goroutines from running scans against an outdated state.
//
// It closes only done, never jobsCh: workers and pending submits select on done
// to exit, so a scan or TriggerFile still in flight cannot send on a closed
// channel. Closing jobsCh here would panic such a racing submit.
func (fs *FolderSyncer) Stop() {
	close(fs.done)
}

// Trigger starts an async scan. If a scan is already running, sets a pending flag
// so it re-scans immediately after finishing. Workers are never paused.
func (fs *FolderSyncer) Trigger() {
	fs.scanMu.Lock()
	if fs.scanRunning {
		fs.scanPending = true
		fs.scanMu.Unlock()
		return
	}
	fs.scanRunning = true
	fs.scanMu.Unlock()

	go func() {
		for {
			select {
			case <-fs.done:
				return
			default:
			}
			fs.scan()

			fs.scanMu.Lock()
			if !fs.scanPending {
				fs.scanRunning = false
				fs.scanMu.Unlock()
				return
			}
			fs.scanPending = false
			fs.scanMu.Unlock()
		}
	}()
}

// TriggerFile fast-paths the specified changed file paths so a small edit syncs
// immediately, then schedules a full scan that authoritatively reconciles
// directories and anything the per-path pass cannot see. Directory paths are
// left entirely to the full scan, which has the whole-tree view they require.
func (fs *FolderSyncer) TriggerFile(absPaths []string) {
	remote, err := fs.Remote.Manifest()
	if err != nil {
		if errors.Is(err, ErrManifestMissing) {
			fs.log("remote manifest missing; skipping sync")
			return
		}
		fs.log("remote manifest error: %v", err)
		return
	}

	fs.stateMu.Lock()
	state := fs.state.clone()
	fs.stateMu.Unlock()

	mode := fs.mode()
	for _, absPath := range absPaths {
		rel, err := filepath.Rel(fs.root, absPath)
		if err != nil {
			continue
		}
		path, err := syncpath.Clean(filepath.ToSlash(rel))
		if err != nil {
			continue
		}

		info, statErr := os.Stat(absPath)
		if statErr == nil && info.IsDir() {
			continue // directories are reconciled by the full scan below
		}

		var (
			l        syncmodel.FileMeta
			hasLocal bool
		)
		if statErr == nil && info.Mode().IsRegular() {
			hasLocal = true
			modTime := info.ModTime().UTC().Truncate(time.Second)
			size := info.Size()
			if old, ok := state.Files[path]; ok && old.Size == size && old.ModTime.Equal(modTime) {
				l = old
			} else {
				l = syncmodel.FileMeta{Path: path, Size: size, ModTime: modTime}
			}
		}

		r, hasRemote := remote.Files[path]
		old, hadOld := state.Files[path]
		act, meta := decideFile(mode, l, hasLocal, r, hasRemote, old, hadOld)
		switch act {
		case actUpload:
			fs.submit(syncJob{path: path, kind: jobUpload, meta: meta})
		case actDownload:
			fs.submit(syncJob{path: path, kind: jobDownload, meta: meta})
		case actDeleteLocal:
			fs.log("delete local %s", path)
			full := filepath.Join(fs.root, filepath.FromSlash(path))
			if err := os.Remove(full); err != nil && !errors.Is(err, os.ErrNotExist) {
				fs.log("delete local %s: %v", path, err)
				continue
			}
			fs.removeFromState(path)
		case actDeleteRemote:
			fs.log("delete remote %s", path)
			if err := fs.Remote.Delete(path); err != nil {
				fs.log("delete remote %s: %v", path, err)
				continue
			}
			fs.removeFromState(path)
		}
	}

	fs.Trigger()
}

func (fs *FolderSyncer) scan() {
	remote, err := fs.Remote.Manifest()
	if err != nil {
		if errors.Is(err, ErrManifestMissing) {
			fs.setScanErr("manifest missing")
			fs.log("remote manifest missing; skipping sync")
			return
		}
		fs.setScanErr(err.Error())
		fs.log("remote manifest error: %v", err)
		return
	}
	fs.setScanErr("")

	fs.stateMu.Lock()
	state := fs.state.clone()
	fs.stateMu.Unlock()

	local, err := scan(fs.root, state)
	if err != nil {
		fs.log("scan error: %v", err)
		return
	}

	plan := BuildPlan(fs.mode(),
		tree{Files: local.Files, Dirs: local.Dirs},
		tree{Files: remote.Files, Dirs: remote.Dirs},
		tree{Files: state.Files, Dirs: state.Dirs},
	)

	nextDirs := make(map[string]syncmodel.DirMeta, len(plan.NextDirs))
	maps.Copy(nextDirs, plan.NextDirs)

	// 1. Create directories shallow-first.
	for _, dir := range plan.MkdirLocal {
		if err := os.MkdirAll(filepath.Join(fs.root, filepath.FromSlash(dir)), 0o755); err != nil {
			fs.log("mkdir local %s: %v", dir, err)
			continue
		}
		nextDirs[dir] = syncmodel.DirMeta{Path: dir}
	}
	for _, dir := range plan.MkdirRemote {
		if err := fs.Remote.MkDir(dir, dirModTime(local.Dirs, dir)); err != nil {
			fs.log("mkdir remote %s: %v", dir, err)
			continue
		}
		nextDirs[dir] = syncmodel.DirMeta{Path: dir}
	}

	// 2. Delete files that vanished from one side, recording the removals.
	deletedFiles := make([]string, 0, len(plan.DeleteLocal)+len(plan.DeleteRemote))
	for _, path := range plan.DeleteLocal {
		fs.log("delete local %s", path)
		full := filepath.Join(fs.root, filepath.FromSlash(path))
		if err := os.Remove(full); err != nil && !errors.Is(err, os.ErrNotExist) {
			fs.log("delete local %s: %v", path, err)
			continue
		}
		deletedFiles = append(deletedFiles, path)
	}
	for _, path := range plan.DeleteRemote {
		fs.log("delete remote %s", path)
		if err := fs.Remote.Delete(path); err != nil {
			fs.log("delete remote %s: %v", path, err)
			continue
		}
		deletedFiles = append(deletedFiles, path)
	}

	// 3. Submit file transfers to the worker pool (asynchronous).
	for _, job := range jobsFromPlan(plan) {
		fs.submit(job)
	}

	// 4. Remove directories deep-first, once their contents are gone.
	for _, dir := range plan.RmdirRemote {
		if err := fs.Remote.RmDir(dir); err != nil {
			fs.log("rmdir remote %s: %v", dir, err)
		}
	}
	for _, dir := range plan.RmdirLocal {
		fs.removeLocalDir(dir)
	}

	fs.commitScanState(plan.NextFiles, deletedFiles, nextDirs)

	// If the scan completed with no pending transfers, the folder is in sync.
	// This covers the empty-folder case where no jobs are ever submitted.
	fs.inflightMu.Lock()
	pending := len(fs.inflight)
	fs.inflightMu.Unlock()
	if pending == 0 {
		fs.markSynced()
	}
}

// removeLocalDir removes an empty directory, tolerating the "not empty" race
// where a peer added files concurrently.
func (fs *FolderSyncer) removeLocalDir(dir string) {
	err := os.Remove(filepath.Join(fs.root, filepath.FromSlash(dir)))
	if err == nil {
		fs.log("delete empty dir %s", dir)
		return
	}
	if !errors.Is(err, os.ErrNotExist) && !isNotEmpty(err) {
		fs.log("rmdir %s: %v", dir, err)
	}
}

// commitScanState folds the non-transfer outcome of a scan into the persistent
// state in a single write: in-sync files are confirmed, deleted files are
// dropped and the directory set is replaced wholesale. Transfer results are
// written separately by workers as they complete; their paths never overlap
// with keeps or deletes, so the two updates cannot clobber each other.
func (fs *FolderSyncer) commitScanState(keeps map[string]syncmodel.FileMeta, deleted []string, dirs map[string]syncmodel.DirMeta) {
	fs.stateMu.Lock()
	for path, meta := range keeps {
		fs.state.Files[path] = meta
	}
	for _, path := range deleted {
		delete(fs.state.Files, path)
	}
	fs.state.Dirs = dirs
	snap := fs.state.clone()
	fs.stateMu.Unlock()
	if err := SaveState(fs.root, snap); err != nil {
		fs.log("save state: %v", err)
	}
}

// Wait blocks until all currently submitted transfer jobs have completed.
// Useful in tests and callers that need to confirm all work is done.
func (fs *FolderSyncer) Wait() { fs.jobsWg.Wait() }

// SyncOrForceUpload does a normal sync when the remote already has a manifest.
// If the remote has no manifest (fresh server), it uploads all local files instead
// of skipping, so the first manual sync bootstraps a new server correctly.
func (fs *FolderSyncer) SyncOrForceUpload() {
	_, err := fs.Remote.Manifest()
	if errors.Is(err, ErrManifestMissing) {
		fs.log("remote has no manifest; pushing local files to new server")
		fs.ForceUpload()
		return
	}
	fs.Trigger()
}

// ForceUpload replaces this remote root with the local folder: it clears stale
// server-only entries first, then uploads the local tree. If the local folder is
// empty, the remote root is left empty with an initialized manifest.
func (fs *FolderSyncer) ForceUpload() {
	local, err := scan(fs.root, NewState())
	if err != nil {
		fs.log("force upload scan error: %v", err)
		return
	}
	if err := fs.Remote.ClearRoot(); err != nil {
		fs.log("clear remote before force upload: %v", err)
		return
	}
	if len(local.Files) == 0 && len(local.Dirs) == 0 {
		if err := fs.Remote.InitManifest(); err != nil {
			fs.log("init manifest: %v", err)
		}
		fs.commitScanState(map[string]syncmodel.FileMeta{}, nil, map[string]syncmodel.DirMeta{})
		fs.markSynced()
		return
	}

	// Directories implied by a file are created on the server by the upload;
	// only genuinely empty directories need an explicit mkdir. Record the
	// implied ones immediately and the empty ones once created, so state never
	// claims a directory is synced before it actually is.
	implied := dirsOf(local.Files, nil)
	nextDirs := make(map[string]syncmodel.DirMeta)
	for dir := range implied {
		nextDirs[dir] = syncmodel.DirMeta{Path: dir}
	}

	empty := make([]string, 0)
	for dir := range local.Dirs {
		if _, ok := implied[dir]; !ok {
			empty = append(empty, dir)
		}
	}
	sort.Strings(empty) // shallow-first
	for _, dir := range empty {
		if err := fs.Remote.MkDir(dir, dirModTime(local.Dirs, dir)); err != nil {
			fs.log("mkdir remote %s: %v", dir, err)
			continue
		}
		nextDirs[dir] = syncmodel.DirMeta{Path: dir}
	}
	fs.commitScanState(nil, nil, nextDirs)

	for path, meta := range local.Files {
		fs.submit(syncJob{path: path, kind: jobUpload, meta: meta})
	}
	fs.Wait()
}

// submit enqueues a transfer job. Files already in-flight are skipped silently;
// they will be picked up on the next scan after the current transfer finishes.
func (fs *FolderSyncer) submit(job syncJob) {
	fs.inflightMu.Lock()
	_, already := fs.inflight[job.path]
	if !already {
		fs.inflight[job.path] = struct{}{}
	}
	fs.inflightMu.Unlock()

	if already {
		return
	}
	fs.jobsWg.Add(1)
	// Send in a separate goroutine so submit never blocks the scan. Abort on
	// done so a submit racing with Stop neither blocks forever nor leaks the
	// WaitGroup counter.
	go func() {
		select {
		case fs.jobsCh <- job:
		case <-fs.done:
			fs.inflightMu.Lock()
			delete(fs.inflight, job.path)
			fs.inflightMu.Unlock()
			fs.jobsWg.Done()
		}
	}()
}

func (fs *FolderSyncer) worker() {
	s := &Syncer{Remote: fs.Remote, Logf: fs.Logf}
	for {
		var job syncJob
		select {
		case <-fs.done:
			return
		case job = <-fs.jobsCh:
		}

		var (
			result syncmodel.FileMeta
			err    error
		)
		switch job.kind {
		case jobUpload:
			result, err = s.upload(fs.root, job.path, job.meta)
		case jobDownload:
			err = s.download(fs.root, job.path, job.meta)
			result = job.meta
		}

		fs.inflightMu.Lock()
		delete(fs.inflight, job.path)
		fs.inflightMu.Unlock()

		if err != nil {
			fs.log("%s failed: %v", job.path, err)
			// file stays out of state → next scan will retry
		} else {
			fs.updateState(job.path, result)
			fs.markSynced()
		}
		// Done last, so Wait() guarantees the result is fully applied to state
		// rather than just transferred — callers (and tests) rely on this.
		fs.jobsWg.Done()
	}
}

func (fs *FolderSyncer) updateState(path string, meta syncmodel.FileMeta) {
	fs.stateMu.Lock()
	fs.state.Files[path] = meta
	snap := fs.state.clone()
	fs.stateMu.Unlock()
	if err := SaveState(fs.root, snap); err != nil {
		fs.log("save state: %v", err)
	}
}

func (fs *FolderSyncer) removeFromState(path string) {
	fs.stateMu.Lock()
	delete(fs.state.Files, path)
	snap := fs.state.clone()
	fs.stateMu.Unlock()
	if err := SaveState(fs.root, snap); err != nil {
		fs.log("save state: %v", err)
	}
}

func (fs *FolderSyncer) mode() FolderMode {
	switch fs.Mode {
	case ModePush, ModePull:
		return fs.Mode
	default:
		return ModeTwoWay
	}
}

func (fs *FolderSyncer) Status() FolderStatus {
	fs.statusMu.RLock()
	scanErr := fs.scanErr
	lastSync := fs.lastSync
	fs.statusMu.RUnlock()

	fs.inflightMu.Lock()
	pending := len(fs.inflight)
	fs.inflightMu.Unlock()

	return FolderStatus{Error: scanErr, LastSync: lastSync, Pending: pending}
}

func (fs *FolderSyncer) setScanErr(err string) {
	fs.statusMu.Lock()
	fs.scanErr = err
	fs.statusMu.Unlock()
}

func (fs *FolderSyncer) markSynced() {
	fs.statusMu.Lock()
	fs.scanErr = ""
	fs.lastSync = time.Now()
	fs.statusMu.Unlock()
}

func (fs *FolderSyncer) log(format string, args ...any) {
	if fs.Logf != nil {
		fs.Logf(format, args...)
	}
}
