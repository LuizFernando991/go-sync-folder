package syncmodel

import "time"

type FileMeta struct {
	Path    string    `json:"path"`
	Size    int64     `json:"size"`
	SHA256  string    `json:"sha256"`
	ModTime time.Time `json:"mod_time"`
}

// DirMeta describes a directory tracked in the manifest. Directories are tracked
// explicitly (not just inferred from file paths) so that intentionally empty
// directories survive sync and genuinely removed directories are deleted on peers.
type DirMeta struct {
	Path    string    `json:"path"`
	ModTime time.Time `json:"mod_time,omitempty"`
}

type Manifest struct {
	Files map[string]FileMeta `json:"files"`
	Dirs  map[string]DirMeta  `json:"dirs,omitempty"`
}

func NewManifest() Manifest {
	return Manifest{
		Files: make(map[string]FileMeta),
		Dirs:  make(map[string]DirMeta),
	}
}
