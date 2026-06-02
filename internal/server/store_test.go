package server

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDeleteDirRemovesTreeFromDiskAndManifest(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 5, 30, 12, 0, 0, 0, time.UTC)

	if _, err := store.PutDir("keep", now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PutDir("gone", now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PutDir("gone/sub", now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put("gone/sub/file.txt", strings.NewReader("bye"), now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put("keep/file.txt", strings.NewReader("stay"), now); err != nil {
		t.Fatal(err)
	}

	if err := store.DeleteDir("gone"); err != nil {
		t.Fatal(err)
	}

	manifest, _, ok := store.Manifest()
	if !ok {
		t.Fatal("manifest should exist after deleting a dir")
	}
	if _, ok := manifest.Dirs["gone"]; ok {
		t.Fatal("gone dir still in manifest")
	}
	if _, ok := manifest.Dirs["gone/sub"]; ok {
		t.Fatal("gone/sub dir still in manifest")
	}
	if _, ok := manifest.Files["gone/sub/file.txt"]; ok {
		t.Fatal("gone file still in manifest")
	}
	if _, ok := manifest.Dirs["keep"]; !ok {
		t.Fatal("unrelated directory must stay tracked")
	}
	if _, ok := manifest.Files["keep/file.txt"]; !ok {
		t.Fatal("unrelated file was removed")
	}
}

func TestPutFileTracksAncestorDirs(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 5, 30, 12, 0, 0, 0, time.UTC)

	if _, err := store.Put("a/b/c.txt", strings.NewReader("hi"), now); err != nil {
		t.Fatal(err)
	}

	manifest, _, _ := store.Manifest()
	for _, dir := range []string{"a", "a/b"} {
		if _, ok := manifest.Dirs[dir]; !ok {
			t.Fatalf("ancestor dir %q must be tracked after uploading a file", dir)
		}
	}
}

func TestPutDirMirrorsEmptyDir(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 5, 30, 12, 0, 0, 0, time.UTC)

	if _, err := store.PutDir("empty/inner", now); err != nil {
		t.Fatal(err)
	}

	manifest, _, _ := store.Manifest()
	for _, dir := range []string{"empty", "empty/inner"} {
		if _, ok := manifest.Dirs[dir]; !ok {
			t.Fatalf("empty dir %q must be tracked and mirrored", dir)
		}
	}
}

func TestClearPrefixRemovesOnlyThatRemoteRoot(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 5, 30, 12, 0, 0, 0, time.UTC)

	if _, err := store.Put("sync/keep.txt", strings.NewReader("old"), now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put("sync/stale/nested.txt", strings.NewReader("old"), now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put("other/file.txt", strings.NewReader("keep"), now); err != nil {
		t.Fatal(err)
	}

	if err := store.Clear("sync"); err != nil {
		t.Fatal(err)
	}

	manifest, _, ok := store.Manifest()
	if !ok {
		t.Fatal("manifest should exist after clear")
	}
	for path := range manifest.Files {
		if strings.HasPrefix(path, "sync/") || path == "sync" {
			t.Fatalf("sync entry survived clear: %s", path)
		}
	}
	if _, ok := manifest.Files["other/file.txt"]; !ok {
		t.Fatal("clear removed another remote root")
	}
	if _, err := os.Stat(filepath.Join(store.filesRoot, "sync")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("sync directory should be gone, err=%v", err)
	}
}
