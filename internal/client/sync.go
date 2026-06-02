package client

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"sync-drive/internal/syncmodel"
	"sync-drive/internal/syncpath"
)

const defaultWorkers = 4

type Syncer struct {
	Root    string
	Remote  *Remote
	Mode    FolderMode
	Workers int // parallel file workers; 0 means defaultWorkers
	Logf    func(format string, args ...any)
}

// Sync performs a single, complete reconciliation: it builds a Plan from the
// local disk, the remote manifest and the last-synced state, then applies it.
// Directories are mirrored as first-class entities, so empty folders propagate
// and a deleted folder is removed on every peer, not just its files.
func (s *Syncer) Sync() error {
	root, err := filepath.Abs(s.Root)
	if err != nil {
		return err
	}

	cleanupStaleDownloads(root)

	state, err := LoadState(root)
	if err != nil {
		return err
	}
	local, err := scan(root, state)
	if err != nil {
		return err
	}
	remote, err := s.Remote.Manifest()
	if err != nil {
		if errors.Is(err, ErrManifestMissing) {
			s.log("remote manifest missing; skipping sync")
			return nil
		}
		return err
	}

	plan := BuildPlan(s.mode(),
		tree{Files: local.Files, Dirs: local.Dirs},
		tree{Files: remote.Files, Dirs: remote.Dirs},
		tree{Files: state.Files, Dirs: state.Dirs},
	)

	next := NewState()
	maps.Copy(next.Files, plan.NextFiles)
	maps.Copy(next.Dirs, plan.NextDirs)

	// 1. Create directories shallow-first so children always have a parent.
	for _, dir := range plan.MkdirLocal {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(dir)), 0o755); err != nil {
			return err
		}
		next.Dirs[dir] = syncmodel.DirMeta{Path: dir}
	}
	for _, dir := range plan.MkdirRemote {
		if err := s.Remote.MkDir(dir, dirModTime(local.Dirs, dir)); err != nil {
			return err
		}
		next.Dirs[dir] = syncmodel.DirMeta{Path: dir}
	}

	// 2. Transfer files, then delete files that vanished from one side.
	jobs := jobsFromPlan(plan)
	if err := s.runJobs(root, jobs, next); err != nil {
		return err
	}
	for _, path := range plan.DeleteLocal {
		if err := s.deleteLocal(root, path); err != nil {
			return err
		}
	}
	for _, path := range plan.DeleteRemote {
		if err := s.deleteRemote(path); err != nil {
			return err
		}
	}

	// 3. Remove directories deep-first, once their contents are gone.
	for _, dir := range plan.RmdirRemote {
		if err := s.Remote.RmDir(dir); err != nil {
			return err
		}
	}
	for _, dir := range plan.RmdirLocal {
		s.removeLocalDir(root, dir)
	}

	return SaveState(root, next)
}

func (s *Syncer) mode() FolderMode {
	switch s.Mode {
	case ModePush, ModePull:
		return s.Mode
	default:
		return ModeTwoWay
	}
}

func (s *Syncer) numWorkers() int {
	if s.Workers > 0 {
		return s.Workers
	}
	return defaultWorkers
}

// runJobs executes uploads and downloads concurrently through a shared worker pool.
// Downloads run before uploads; within each kind, smaller files go first so that
// large transfers don't starve the workers processing smaller files.
func (s *Syncer) runJobs(root string, jobs []syncJob, next State) error {
	if len(jobs) == 0 {
		return nil
	}

	sort.SliceStable(jobs, func(i, j int) bool {
		if jobs[i].kind != jobs[j].kind {
			return jobs[i].kind < jobs[j].kind
		}
		return jobs[i].meta.Size < jobs[j].meta.Size
	})

	workers := min(s.numWorkers(), len(jobs))
	ch := make(chan syncJob)
	errs := make(chan error, len(jobs))
	var mu sync.Mutex
	var wg sync.WaitGroup

	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range ch {
				var (
					result syncmodel.FileMeta
					err    error
				)
				switch job.kind {
				case jobUpload:
					result, err = s.upload(root, job.path, job.meta)
				case jobDownload:
					err = s.download(root, job.path, job.meta)
					result = job.meta
				}
				if err != nil {
					errs <- err
					continue
				}
				mu.Lock()
				next.Files[job.path] = result
				mu.Unlock()
			}
		}()
	}

	for _, job := range jobs {
		ch <- job
	}
	close(ch)
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Syncer) deleteLocal(root, path string) error {
	s.log("delete local %s", path)
	err := os.Remove(filepath.Join(root, filepath.FromSlash(path)))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (s *Syncer) deleteRemote(path string) error {
	s.log("delete remote %s", path)
	return s.Remote.Delete(path)
}

// removeLocalDir removes an empty directory. A non-empty directory (a peer added
// new files inside it) is left in place; the next sync reconciles those files.
func (s *Syncer) removeLocalDir(root, dir string) {
	err := os.Remove(filepath.Join(root, filepath.FromSlash(dir)))
	if err == nil {
		s.log("delete empty dir %s", dir)
		return
	}
	if !errors.Is(err, os.ErrNotExist) && !isNotEmpty(err) {
		s.log("rmdir %s: %v", dir, err)
	}
}

type FolderMode string

const (
	ModeTwoWay FolderMode = "two_way"
	ModePush   FolderMode = "push"
	ModePull   FolderMode = "pull"
)

type jobKind int

const (
	// jobDownload sorts before jobUpload so workers aren't blocked waiting on large uploads
	// while small downloads are pending.
	jobDownload jobKind = iota
	jobUpload
)

type syncJob struct {
	path string
	kind jobKind
	meta syncmodel.FileMeta
}

func jobsFromPlan(plan Plan) []syncJob {
	jobs := make([]syncJob, 0, len(plan.Uploads)+len(plan.Downloads))
	for _, meta := range plan.Downloads {
		jobs = append(jobs, syncJob{path: meta.Path, kind: jobDownload, meta: meta})
	}
	for _, meta := range plan.Uploads {
		jobs = append(jobs, syncJob{path: meta.Path, kind: jobUpload, meta: meta})
	}
	return jobs
}

func (s *Syncer) upload(root, path string, meta syncmodel.FileMeta) (syncmodel.FileMeta, error) {
	full := filepath.Join(root, filepath.FromSlash(path))
	body, err := os.Open(full)
	if err != nil {
		return syncmodel.FileMeta{}, err
	}
	defer body.Close()
	start := time.Now()
	s.log("upload %s (%s)", path, formatBytes(meta.Size))
	h := sha256.New()
	reader := newStableFileReader(io.TeeReader(body, h), full, meta, func(done, total int64, elapsed time.Duration) {
		s.log("uploading %s: %s/%s (%s/s)", path, formatBytes(done), formatBytes(total), formatBytes(bytesPerSecond(done, elapsed)))
	})
	uploaded, err := s.Remote.Upload(path, meta, reader)
	if err != nil {
		return syncmodel.FileMeta{}, err
	}
	if localHash := hex.EncodeToString(h.Sum(nil)); localHash != uploaded.SHA256 {
		return syncmodel.FileMeta{}, fmt.Errorf("upload hash mismatch for %s: local=%s server=%s", path, localHash, uploaded.SHA256)
	}
	s.log("uploaded %s in %s", path, time.Since(start).Round(time.Millisecond))
	return uploaded, nil
}

func (s *Syncer) download(root, path string, meta syncmodel.FileMeta) error {
	body, err := s.Remote.Download(path)
	if err != nil {
		return err
	}
	defer body.Close()

	start := time.Now()
	s.log("download %s (%s)", path, formatBytes(meta.Size))

	full := filepath.Join(root, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}

	placeholder := full + ".downloading"
	if f, err := os.OpenFile(placeholder, os.O_CREATE|os.O_TRUNC, 0o644); err == nil {
		f.Close()
	}
	defer os.Remove(placeholder)

	tmp, err := os.CreateTemp(filepath.Dir(full), ".download-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	progressBody := newProgressReader(body, meta.Size, func(done, total int64, elapsed time.Duration) {
		s.log("downloading %s: %s/%s (%s/s)", path, formatBytes(done), formatBytes(total), formatBytes(bytesPerSecond(done, elapsed)))
	})
	got, _, err := copyAndHash(tmp, progressBody)
	if err != nil {
		_ = tmp.Close()
		return err
	}
	if got != meta.SHA256 {
		_ = tmp.Close()
		return fmt.Errorf("download hash mismatch for %s", path)
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, full); err != nil {
		return err
	}
	if err := os.Chtimes(full, meta.ModTime, meta.ModTime); err != nil {
		return err
	}
	s.log("downloaded %s in %s", path, time.Since(start).Round(time.Millisecond))
	return nil
}

func (s *Syncer) log(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

func cleanupStaleDownloads(root string) {
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && d.Name() == ".syncdrive" {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasSuffix(d.Name(), ".downloading") {
			_ = os.Remove(path)
		}
		return nil
	})
}

// scan walks the folder and builds a manifest of both files and directories.
// Tracking directories explicitly is what lets empty folders be mirrored and
// folder deletions propagate as deletions rather than being inferred from files.
func scan(root string, state State) (syncmodel.Manifest, error) {
	m := syncmodel.NewManifest()
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".syncdrive" {
				return filepath.SkipDir
			}
			if p == root {
				return nil
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			clean, err := syncpath.Clean(filepath.ToSlash(rel))
			if err != nil {
				return err
			}
			m.Dirs[clean] = syncmodel.DirMeta{Path: clean}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if strings.HasSuffix(d.Name(), ".downloading") {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		clean, err := syncpath.Clean(filepath.ToSlash(rel))
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		modTime := info.ModTime().UTC().Truncate(time.Second)
		size := info.Size()
		if old, ok := state.Files[clean]; ok && old.Size == size && old.ModTime.Equal(modTime) {
			m.Files[clean] = old
		} else {
			m.Files[clean] = syncmodel.FileMeta{
				Path:    clean,
				Size:    size,
				ModTime: modTime,
			}
		}
		return nil
	})
	return m, err
}

func dirModTime(dirs map[string]syncmodel.DirMeta, path string) time.Time {
	if d, ok := dirs[path]; ok && !d.ModTime.IsZero() {
		return d.ModTime
	}
	return time.Now()
}

// isNotEmpty reports whether err is the "directory not empty" error, which is
// expected and benign when a peer concurrently added files to a directory we
// were about to remove.
func isNotEmpty(err error) bool {
	return errors.Is(err, syscall.ENOTEMPTY)
}

func copyAndHash(w io.Writer, r io.Reader) (string, int64, error) {
	h := sha256.New()
	buf := make([]byte, 4<<20) // 4 MB
	n, err := io.CopyBuffer(io.MultiWriter(w, h), r, buf)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func formatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for n/div >= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func bytesPerSecond(done int64, elapsed time.Duration) int64 {
	if elapsed <= 0 {
		return 0
	}
	return int64(float64(done) / elapsed.Seconds())
}

type progressReader struct {
	r        io.Reader
	total    int64
	done     int64
	lastLog  time.Time
	start    time.Time
	progress func(done, total int64, elapsed time.Duration)
}

func newProgressReader(r io.Reader, total int64, progress func(done, total int64, elapsed time.Duration)) io.Reader {
	now := time.Now()
	return &progressReader{
		r:        r,
		total:    total,
		start:    now,
		lastLog:  now,
		progress: progress,
	}
}

func (r *progressReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if n > 0 {
		r.done += int64(n)
		now := time.Now()
		if now.Sub(r.lastLog) >= 5*time.Second {
			r.lastLog = now
			r.progress(r.done, r.total, now.Sub(r.start))
		}
	}
	return n, err
}

type stableFileReader struct {
	r         io.Reader
	path      string
	expected  syncmodel.FileMeta
	progress  io.Reader
	lastCheck time.Time
}

func newStableFileReader(r io.Reader, path string, expected syncmodel.FileMeta, progress func(done, total int64, elapsed time.Duration)) io.Reader {
	return &stableFileReader{
		r:         r,
		path:      path,
		expected:  expected,
		progress:  newProgressReader(r, expected.Size, progress),
		lastCheck: time.Now(),
	}
}

func (r *stableFileReader) Read(p []byte) (int, error) {
	if time.Since(r.lastCheck) >= time.Second {
		if err := r.check(); err != nil {
			return 0, err
		}
		r.lastCheck = time.Now()
	}
	return r.progress.Read(p)
}

func (r *stableFileReader) check() error {
	info, err := os.Stat(r.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("upload canceled because file was deleted: %s", r.path)
		}
		return err
	}
	modTime := info.ModTime().UTC().Truncate(time.Second)
	if info.Size() != r.expected.Size || !modTime.Equal(r.expected.ModTime) {
		return fmt.Errorf("upload canceled because file changed: %s", r.path)
	}
	return nil
}
