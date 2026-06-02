package client

import (
	"path"
	"sort"
	"strings"

	"sync-drive/internal/syncmodel"
)

// tree is a point-in-time view of a folder: its files and its directories.
// The three trees fed to BuildPlan are the local disk, the remote manifest and
// the last-synced state, which together drive a three-way merge.
type tree struct {
	Files map[string]syncmodel.FileMeta
	Dirs  map[string]syncmodel.DirMeta
}

// Plan is the full set of actions required to make the local and remote trees
// converge. It is produced by BuildPlan as a pure function of the three input
// trees, so it can be unit-tested in isolation and executed by either the
// one-shot Syncer or the continuous FolderSyncer.
//
// Ordering guarantees:
//   - MkdirLocal/MkdirRemote are shallow-first (parents before children).
//   - RmdirLocal/RmdirRemote are deep-first (children before parents).
//
// NextFiles/NextDirs hold only entries that are *already* consistent on both
// sides and therefore belong in the next saved state regardless of any I/O.
// Transferred files and successfully created directories are added to the saved
// state by the executor, never speculatively — recording an entry as synced
// before it actually is would make a later run mistake a failed write for a
// remote deletion.
type Plan struct {
	Uploads      []syncmodel.FileMeta
	Downloads    []syncmodel.FileMeta
	DeleteLocal  []string
	DeleteRemote []string
	NextFiles    map[string]syncmodel.FileMeta

	MkdirLocal  []string
	MkdirRemote []string
	RmdirLocal  []string
	RmdirRemote []string
	NextDirs    map[string]syncmodel.DirMeta
}

type fileAction int

const (
	actNone fileAction = iota
	actKeep
	actUpload
	actDownload
	actDeleteLocal
	actDeleteRemote
)

// decideFile resolves a single path against the three-way merge. It is the one
// authoritative place for file reconciliation; both executors call it so their
// behavior can never drift. The returned meta is what to store in the next
// state (actKeep) or the metadata to transfer (actUpload/actDownload).
func decideFile(mode FolderMode, l syncmodel.FileMeta, hasLocal bool, r syncmodel.FileMeta, hasRemote bool, old syncmodel.FileMeta, hadOld bool) (fileAction, syncmodel.FileMeta) {
	switch {
	case hasLocal && !hasRemote:
		if mode == ModePull {
			return actKeep, l
		}
		if hadOld && old.SHA256 == l.SHA256 {
			return actDeleteLocal, l
		}
		return actUpload, l

	case !hasLocal && hasRemote:
		if mode == ModePush {
			return actKeep, r
		}
		if hadOld && old.SHA256 == r.SHA256 {
			return actDeleteRemote, r
		}
		return actDownload, r

	case hasLocal && hasRemote:
		if mode == ModePush {
			if l.SHA256 == "" || l.SHA256 != r.SHA256 {
				return actUpload, l
			}
			return actKeep, l
		}
		if mode == ModePull {
			if l.SHA256 != r.SHA256 {
				return actDownload, r
			}
			return actKeep, r
		}
		// two-way
		if l.SHA256 != "" && l.SHA256 == r.SHA256 {
			return actKeep, l
		}
		localChanged := !hadOld || old.SHA256 != l.SHA256
		remoteChanged := !hadOld || old.SHA256 != r.SHA256
		switch {
		case localChanged && remoteChanged:
			if l.ModTime.After(r.ModTime) {
				return actUpload, l
			}
			return actDownload, r
		case localChanged:
			return actUpload, l
		case remoteChanged:
			return actDownload, r
		default:
			// Unreachable when hashes are populated (l==old==r implies l==r,
			// handled above). Keep the local copy rather than dropping it.
			return actKeep, l
		}
	}
	return actNone, syncmodel.FileMeta{}
}

// BuildPlan computes the actions needed to reconcile local, remote and the
// last-synced state under the given mode. It mutates nothing.
func BuildPlan(mode FolderMode, local, remote, state tree) Plan {
	p := Plan{
		NextFiles: make(map[string]syncmodel.FileMeta),
		NextDirs:  make(map[string]syncmodel.DirMeta),
	}

	for _, key := range unionKeys(local.Files, remote.Files, state.Files) {
		l, hasL := local.Files[key]
		r, hasR := remote.Files[key]
		old, hadOld := state.Files[key]
		act, meta := decideFile(mode, l, hasL, r, hasR, old, hadOld)
		switch act {
		case actUpload:
			p.Uploads = append(p.Uploads, meta)
		case actDownload:
			p.Downloads = append(p.Downloads, meta)
		case actDeleteLocal:
			p.DeleteLocal = append(p.DeleteLocal, key)
		case actDeleteRemote:
			p.DeleteRemote = append(p.DeleteRemote, key)
		case actKeep:
			p.NextFiles[key] = meta
		}
	}

	// Directories that will still hold files after the file actions run. A
	// directory implied by a surviving file always exists, so it must never be
	// created explicitly (the file write makes it) nor removed (it is not empty).
	localContentDirs := dirsOf(local.Files, toSet(p.DeleteLocal))
	addDirsOf(localContentDirs, p.Downloads)
	remoteContentDirs := dirsOf(remote.Files, toSet(p.DeleteRemote))
	addDirsOf(remoteContentDirs, p.Uploads)

	for _, key := range unionKeys(local.Dirs, remote.Dirs, state.Dirs) {
		ld, hasL := local.Dirs[key]
		rd, hasR := remote.Dirs[key]
		_, hadOld := state.Dirs[key]
		_, hasLocalContent := localContentDirs[key]
		_, hasRemoteContent := remoteContentDirs[key]

		switch {
		case hasL && hasR:
			p.NextDirs[key] = preferDir(ld, rd)

		case hasL && !hasR:
			if mode == ModePull {
				p.NextDirs[key] = ld
				continue
			}
			if hadOld {
				// Existed at last sync, now gone remotely: mirror the deletion,
				// unless new local files appeared inside it meanwhile.
				if hasLocalContent {
					p.NextDirs[key] = ld
				} else {
					p.RmdirLocal = append(p.RmdirLocal, key)
				}
				continue
			}
			// New local directory: a file write already creates implied parents,
			// so only empty directories need an explicit remote mkdir.
			if hasLocalContent {
				p.NextDirs[key] = ld
			} else {
				p.MkdirRemote = append(p.MkdirRemote, key)
			}

		case !hasL && hasR:
			if mode == ModePush {
				p.NextDirs[key] = rd
				continue
			}
			if hadOld {
				if hasRemoteContent {
					p.NextDirs[key] = rd
				} else {
					p.RmdirRemote = append(p.RmdirRemote, key)
				}
				continue
			}
			if hasRemoteContent {
				p.NextDirs[key] = rd
			} else {
				p.MkdirLocal = append(p.MkdirLocal, key)
			}
		}
	}

	// A surviving file's ancestor directories must be recorded as synced, even
	// if they never appeared as explicit Dir entries.
	ensureAncestors(p.NextDirs, p.NextFiles)
	for _, m := range p.Uploads {
		ensureAncestorsOf(p.NextDirs, m.Path)
	}
	for _, m := range p.Downloads {
		ensureAncestorsOf(p.NextDirs, m.Path)
	}

	sort.Strings(p.MkdirLocal)
	sort.Strings(p.MkdirRemote)
	sort.Sort(sort.Reverse(sort.StringSlice(p.RmdirLocal)))
	sort.Sort(sort.Reverse(sort.StringSlice(p.RmdirRemote)))
	return p
}

// preferDir keeps the directory entry carrying a modification time when only one
// side has it, so metadata is not needlessly lost.
func preferDir(a, b syncmodel.DirMeta) syncmodel.DirMeta {
	if a.ModTime.IsZero() && !b.ModTime.IsZero() {
		return b
	}
	return a
}

func toSet(keys []string) map[string]struct{} {
	set := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		set[k] = struct{}{}
	}
	return set
}

// dirsOf returns the set of ancestor directories of every file not in exclude.
func dirsOf(files map[string]syncmodel.FileMeta, exclude map[string]struct{}) map[string]struct{} {
	out := make(map[string]struct{})
	for p := range files {
		if _, skip := exclude[p]; skip {
			continue
		}
		for _, d := range ancestorDirs(p) {
			out[d] = struct{}{}
		}
	}
	return out
}

func addDirsOf(set map[string]struct{}, metas []syncmodel.FileMeta) {
	for _, m := range metas {
		for _, d := range ancestorDirs(m.Path) {
			set[d] = struct{}{}
		}
	}
}

func ensureAncestors(dirs map[string]syncmodel.DirMeta, files map[string]syncmodel.FileMeta) {
	for p := range files {
		ensureAncestorsOf(dirs, p)
	}
}

func ensureAncestorsOf(dirs map[string]syncmodel.DirMeta, file string) {
	for _, d := range ancestorDirs(file) {
		if _, ok := dirs[d]; !ok {
			dirs[d] = syncmodel.DirMeta{Path: d}
		}
	}
}

// unionKeys returns the sorted union of keys across any number of maps.
func unionKeys[V any](sets ...map[string]V) []string {
	seen := make(map[string]struct{})
	for _, set := range sets {
		for k := range set {
			seen[k] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ancestorDirs returns all ancestor directory paths of a slash-separated file
// path, shallowest first. "a/b/c.txt" -> ["a", "a/b"]. A top-level file -> nil.
func ancestorDirs(p string) []string {
	dir := path.Dir(p)
	if dir == "." || dir == "/" || dir == "" {
		return nil
	}
	parts := strings.Split(dir, "/")
	out := make([]string, 0, len(parts))
	for i := range parts {
		out = append(out, strings.Join(parts[:i+1], "/"))
	}
	return out
}
