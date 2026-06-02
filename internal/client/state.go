package client

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"

	"sync-drive/internal/atomicfile"
	"sync-drive/internal/syncmodel"
)

type State struct {
	Files map[string]syncmodel.FileMeta `json:"files"`
	Dirs  map[string]syncmodel.DirMeta  `json:"dirs,omitempty"`
}

func NewState() State {
	return State{
		Files: make(map[string]syncmodel.FileMeta),
		Dirs:  make(map[string]syncmodel.DirMeta),
	}
}

func LoadState(root string) (State, error) {
	path := statePath(root)
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return NewState(), nil
	}
	if err != nil {
		return State{}, err
	}
	defer f.Close()

	var s State
	if err := json.NewDecoder(f).Decode(&s); err != nil {
		return State{}, err
	}
	if s.Files == nil {
		s.Files = make(map[string]syncmodel.FileMeta)
	}
	if s.Dirs == nil {
		s.Dirs = make(map[string]syncmodel.DirMeta)
	}
	return s, nil
}

func SaveState(root string, s State) error {
	if err := os.MkdirAll(filepath.Join(root, ".syncdrive"), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(statePath(root), bytes.NewReader(b), 0o600)
}

func statePath(root string) string {
	return filepath.Join(root, ".syncdrive", "state.json")
}

func (s State) clone() State {
	c := State{
		Files: make(map[string]syncmodel.FileMeta, len(s.Files)),
		Dirs:  make(map[string]syncmodel.DirMeta, len(s.Dirs)),
	}
	maps.Copy(c.Files, s.Files)
	maps.Copy(c.Dirs, s.Dirs)
	return c
}
