package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"sync-drive/internal/atomicfile"
	"sync-drive/internal/syncmodel"
	"sync-drive/internal/syncpath"
)

type Store struct {
	root         string
	filesRoot    string
	manifestPath string
	mu           sync.Mutex
	manifest     syncmodel.Manifest
	manifestOK   bool
	version      int64
}

func NewStore(root string) (*Store, error) {
	s := &Store{
		root:         root,
		filesRoot:    filepath.Join(root, "files"),
		manifestPath: filepath.Join(root, "manifest.json"),
		manifest:     syncmodel.NewManifest(),
	}
	if err := os.MkdirAll(s.filesRoot, 0o755); err != nil {
		return nil, err
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) Manifest() (syncmodel.Manifest, int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := syncmodel.NewManifest()
	maps.Copy(out.Files, s.manifest.Files)
	maps.Copy(out.Dirs, s.manifest.Dirs)
	return out, s.version, s.manifestOK
}

func (s *Store) Open(rel string) (*os.File, syncmodel.FileMeta, error) {
	clean, err := syncpath.Clean(rel)
	if err != nil {
		return nil, syncmodel.FileMeta{}, err
	}

	s.mu.Lock()
	meta, ok := s.manifest.Files[clean]
	s.mu.Unlock()
	if !ok {
		return nil, syncmodel.FileMeta{}, os.ErrNotExist
	}

	f, err := os.Open(s.filePath(clean))
	return f, meta, err
}

func (s *Store) Put(rel string, body io.Reader, modTime time.Time) (syncmodel.FileMeta, error) {
	clean, err := syncpath.Clean(rel)
	if err != nil {
		return syncmodel.FileMeta{}, err
	}

	finalPath := s.filePath(clean)
	if err := os.MkdirAll(filepath.Dir(finalPath), 0o755); err != nil {
		return syncmodel.FileMeta{}, err
	}

	tmp, err := os.CreateTemp(filepath.Dir(finalPath), ".upload-*")
	if err != nil {
		return syncmodel.FileMeta{}, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	h := sha256.New()
	buf := make([]byte, 4<<20) // 4 MB
	n, err := io.CopyBuffer(io.MultiWriter(tmp, h), body, buf)
	if err != nil {
		_ = tmp.Close()
		return syncmodel.FileMeta{}, err
	}
	gotHash := hex.EncodeToString(h.Sum(nil))
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return syncmodel.FileMeta{}, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return syncmodel.FileMeta{}, err
	}
	if err := tmp.Close(); err != nil {
		return syncmodel.FileMeta{}, err
	}
	if err := os.Rename(tmpName, finalPath); err != nil {
		return syncmodel.FileMeta{}, err
	}
	meta := syncmodel.FileMeta{
		Path:    clean,
		Size:    n,
		SHA256:  gotHash,
		ModTime: NormalizeTime(modTime),
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.manifestOK = true
	s.version++
	s.manifest.Files[clean] = meta
	s.addAncestorDirsLocked(clean)
	return meta, s.saveLocked()
}

func (s *Store) Delete(rel string) error {
	clean, err := syncpath.Clean(rel)
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.manifestOK = true
	s.version++
	delete(s.manifest.Files, clean)
	if err := os.Remove(s.filePath(clean)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// Parent directories stay tracked; they are removed only by an explicit
	// DeleteDir, so empty folders left behind by a deletion still mirror.
	return s.saveLocked()
}

// PutDir records a directory (and its ancestors) in the manifest and creates it
// on disk, so empty directories are mirrored to every peer.
func (s *Store) PutDir(rel string, modTime time.Time) (syncmodel.DirMeta, error) {
	clean, err := syncpath.Clean(rel)
	if err != nil {
		return syncmodel.DirMeta{}, err
	}
	meta := syncmodel.DirMeta{Path: clean, ModTime: NormalizeTime(modTime)}

	if err := os.MkdirAll(s.filePath(clean), 0o755); err != nil {
		return syncmodel.DirMeta{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.manifestOK = true
	s.version++
	s.manifest.Dirs[clean] = meta
	s.addAncestorDirsLocked(clean)
	return meta, s.saveLocked()
}

// DeleteDir removes a directory subtree (its descendant directories and files)
// from the manifest and from disk. It is recursive by design: the client only
// issues it for a directory it has already emptied, so any surviving entry
// belongs to a concurrent peer change and the caller is expected to have
// reconciled those first.
func (s *Store) DeleteDir(rel string) error {
	clean, err := syncpath.Clean(rel)
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.manifestOK = true
	s.version++

	prefix := clean + "/"
	for p := range s.manifest.Files {
		if p == clean || strings.HasPrefix(p, prefix) {
			delete(s.manifest.Files, p)
		}
	}
	for p := range s.manifest.Dirs {
		if p == clean || strings.HasPrefix(p, prefix) {
			delete(s.manifest.Dirs, p)
		}
	}
	if err := os.RemoveAll(s.filePath(clean)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return s.saveLocked()
}

// addAncestorDirsLocked records every ancestor directory of rel in the manifest,
// keeping the tracked directory set consistent with the files it contains.
func (s *Store) addAncestorDirsLocked(rel string) {
	dir := filepath.ToSlash(filepath.Dir(rel))
	for dir != "." && dir != "/" && dir != "" {
		if _, ok := s.manifest.Dirs[dir]; !ok {
			s.manifest.Dirs[dir] = syncmodel.DirMeta{Path: dir}
		}
		dir = filepath.ToSlash(filepath.Dir(dir))
	}
}

func (s *Store) load() error {
	f, err := os.Open(s.manifestPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()

	var m syncmodel.Manifest
	if err := json.NewDecoder(f).Decode(&m); err != nil {
		return err
	}
	if m.Files == nil {
		m.Files = make(map[string]syncmodel.FileMeta)
	}
	if m.Dirs == nil {
		m.Dirs = make(map[string]syncmodel.DirMeta)
	}
	s.manifest = m
	s.manifestOK = true
	return nil
}

// Touch initializes the manifest if it does not exist yet, so that GET /v1/manifest
// returns an empty manifest instead of 404. Safe to call when files already exist.
func (s *Store) Touch() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.manifestOK {
		return nil
	}
	s.manifestOK = true
	return s.saveLocked()
}

// Clear removes every server-side entry under prefix and marks the manifest as
// authoritative. An empty prefix clears the whole store; PushAll uses this so
// the server becomes an exact mirror of the pushing client instead of a merge.
func (s *Store) Clear(prefix string) error {
	prefix = strings.Trim(strings.ReplaceAll(prefix, "\\", "/"), "/")
	var clean string
	var err error
	if prefix != "" {
		clean, err = syncpath.Clean(prefix)
		if err != nil {
			return err
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.manifestOK = true
	s.version++
	if clean == "" {
		s.manifest = syncmodel.NewManifest()
		if err := os.RemoveAll(s.filesRoot); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := os.MkdirAll(s.filesRoot, 0o755); err != nil {
			return err
		}
		return s.saveLocked()
	}

	prefixSlash := clean + "/"
	for p := range s.manifest.Files {
		if p == clean || strings.HasPrefix(p, prefixSlash) {
			delete(s.manifest.Files, p)
		}
	}
	for p := range s.manifest.Dirs {
		if p == clean || strings.HasPrefix(p, prefixSlash) {
			delete(s.manifest.Dirs, p)
		}
	}
	if err := os.RemoveAll(s.filePath(clean)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return s.saveLocked()
}

func (s *Store) saveLocked() error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	if err := enc.Encode(s.manifest); err != nil {
		return err
	}
	return atomicfile.Write(s.manifestPath, &buf, 0o644)
}

func (s *Store) filePath(rel string) string {
	return filepath.Join(s.filesRoot, filepath.FromSlash(rel))
}

func NormalizeTime(t time.Time) time.Time {
	return t.UTC().Truncate(time.Second)
}
