package client

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sync-drive/internal/server"
)

func TestTwoWayDeleteFolderRemovesFolderOnPeer(t *testing.T) {
	store, err := server.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(server.NewHandler(store, "token"))
	t.Cleanup(srv.Close)

	rootA := t.TempDir()
	rootB := t.TempDir()
	if err := os.MkdirAll(filepath.Join(rootA, "gone", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootA, "gone", "sub", "hello.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	remoteA := NewRemote(srv.URL, "token")
	if err := remoteA.InitManifest(); err != nil {
		t.Fatal(err)
	}
	if err := (&Syncer{Root: rootA, Remote: remoteA, Mode: ModeTwoWay}).Sync(); err != nil {
		t.Fatal(err)
	}

	remoteB := NewRemote(srv.URL, "token")
	if err := (&Syncer{Root: rootB, Remote: remoteB, Mode: ModeTwoWay}).Sync(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(rootB, "gone", "sub", "hello.txt")); err != nil {
		t.Fatalf("expected peer file after initial sync: %v", err)
	}

	if err := os.RemoveAll(filepath.Join(rootA, "gone")); err != nil {
		t.Fatal(err)
	}
	if err := (&Syncer{Root: rootA, Remote: remoteA, Mode: ModeTwoWay}).Sync(); err != nil {
		t.Fatal(err)
	}

	manifest, err := remoteA.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Files) != 0 || len(manifest.Dirs) != 0 {
		t.Fatalf("server manifest should be empty after deleting folder, got files=%v dirs=%v", manifest.Files, manifest.Dirs)
	}

	if err := (&Syncer{Root: rootB, Remote: remoteB, Mode: ModeTwoWay}).Sync(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(rootB, "gone")); !os.IsNotExist(err) {
		t.Fatalf("peer folder should be removed, stat err=%v", err)
	}
}

func TestForceUploadReplacesServerWithLocalFolder(t *testing.T) {
	store, err := server.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(server.NewHandler(store, "token"))
	t.Cleanup(srv.Close)

	staleRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(staleRoot, "stale"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staleRoot, "stale", "old.txt"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	remote := NewRemote(srv.URL, "token")
	if err := remote.InitManifest(); err != nil {
		t.Fatal(err)
	}
	if err := (&Syncer{Root: staleRoot, Remote: remote, Mode: ModeTwoWay}).Sync(); err != nil {
		t.Fatal(err)
	}

	pushRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(pushRoot, "fresh", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pushRoot, "fresh", "new.txt"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	fs, err := NewFolderSyncer(pushRoot, remote, ModeTwoWay, 1, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fs.Stop)
	fs.ForceUpload()

	manifest, err := remote.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := manifest.Files["stale/old.txt"]; ok {
		t.Fatal("stale server-only file survived push all")
	}
	if _, ok := manifest.Files["fresh/new.txt"]; !ok {
		t.Fatal("local file was not uploaded")
	}
	if _, ok := manifest.Dirs["fresh/empty"]; !ok {
		t.Fatal("local empty directory was not mirrored")
	}
}

func TestFolderSyncerDeleteFolderRemovesFolderOnPeer(t *testing.T) {
	store, err := server.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(server.NewHandler(store, "token"))
	t.Cleanup(srv.Close)

	rootA := t.TempDir()
	rootB := t.TempDir()
	if err := os.MkdirAll(filepath.Join(rootA, "gone", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(rootA, "gone", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootA, "gone", "sub", "hello.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	remoteA := NewRemote(srv.URL, "token")
	if err := remoteA.InitManifest(); err != nil {
		t.Fatal(err)
	}
	fsA, err := NewFolderSyncer(rootA, remoteA, ModeTwoWay, 1, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fsA.Stop)
	fsA.Trigger()
	// gone, gone/sub (implied by the file) and gone/empty (an explicit empty
	// directory) must all be mirrored to the server.
	waitFor(t, func() bool {
		manifest, err := remoteA.Manifest()
		return err == nil && len(manifest.Files) == 1 && len(manifest.Dirs) == 3
	})

	remoteB := NewRemote(srv.URL, "token")
	if err := (&Syncer{Root: rootB, Remote: remoteB, Mode: ModeTwoWay}).Sync(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(rootB, "gone", "sub", "hello.txt")); err != nil {
		t.Fatalf("expected peer file after initial sync: %v", err)
	}
	if info, err := os.Stat(filepath.Join(rootB, "gone", "empty")); err != nil || !info.IsDir() {
		t.Fatalf("expected empty dir to be mirrored to peer: err=%v", err)
	}
	if err := os.RemoveAll(filepath.Join(rootA, "gone")); err != nil {
		t.Fatal(err)
	}
	fsA.TriggerFile([]string{filepath.Join(rootA, "gone", "sub", "hello.txt")})
	fsA.Wait()
	waitFor(t, func() bool {
		manifest, err := remoteA.Manifest()
		return err == nil && len(manifest.Files) == 0 && len(manifest.Dirs) == 0
	})

	manifest, err := remoteA.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Files) != 0 || len(manifest.Dirs) != 0 {
		t.Fatalf("server manifest should be empty after deleting folder, got files=%v dirs=%v", manifest.Files, manifest.Dirs)
	}

	if err := (&Syncer{Root: rootB, Remote: remoteB, Mode: ModeTwoWay}).Sync(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(rootB, "gone")); !os.IsNotExist(err) {
		t.Fatalf("peer folder should be removed, stat err=%v", err)
	}
}

// When a folder is deleted, the watcher may deliver only a single remove event
// for the directory itself (not one per file). The deletion must still
// propagate the whole subtree to the server.
func TestFolderSyncerDeleteFolderViaDirectoryEventRemovesFolderOnPeer(t *testing.T) {
	store, err := server.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(server.NewHandler(store, "token"))
	t.Cleanup(srv.Close)

	rootA := t.TempDir()
	rootB := t.TempDir()
	if err := os.MkdirAll(filepath.Join(rootA, "gone", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootA, "gone", "sub", "hello.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	remoteA := NewRemote(srv.URL, "token")
	if err := remoteA.InitManifest(); err != nil {
		t.Fatal(err)
	}
	fsA, err := NewFolderSyncer(rootA, remoteA, ModeTwoWay, 1, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fsA.Stop)
	fsA.Trigger()
	waitFor(t, func() bool {
		manifest, err := remoteA.Manifest()
		return err == nil && len(manifest.Files) == 1 && len(manifest.Dirs) == 2
	})

	remoteB := NewRemote(srv.URL, "token")
	if err := (&Syncer{Root: rootB, Remote: remoteB, Mode: ModeTwoWay}).Sync(); err != nil {
		t.Fatal(err)
	}

	if err := os.RemoveAll(filepath.Join(rootA, "gone")); err != nil {
		t.Fatal(err)
	}
	// Only the directory path is reported, not the files inside it.
	fsA.TriggerFile([]string{filepath.Join(rootA, "gone")})
	waitFor(t, func() bool {
		manifest, err := remoteA.Manifest()
		return err == nil && len(manifest.Files) == 0 && len(manifest.Dirs) == 0
	})

	if err := (&Syncer{Root: rootB, Remote: remoteB, Mode: ModeTwoWay}).Sync(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(rootB, "gone")); !os.IsNotExist(err) {
		t.Fatalf("peer folder should be removed, stat err=%v", err)
	}
}

func TestFolderSyncerUploadDeleteTwiceRemovesFolderOnPeer(t *testing.T) {
	store, err := server.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(server.NewHandler(store, "token"))
	t.Cleanup(srv.Close)

	rootA := t.TempDir()
	rootB := t.TempDir()
	remoteA := NewRemote(srv.URL, "token")
	if err := remoteA.InitManifest(); err != nil {
		t.Fatal(err)
	}
	fsA, err := NewFolderSyncer(rootA, remoteA, ModeTwoWay, 1, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fsA.Stop)
	remoteB := NewRemote(srv.URL, "token")

	for cycle := 1; cycle <= 2; cycle++ {
		fileA := filepath.Join(rootA, "gone", "sub", "hello.txt")
		if err := os.MkdirAll(filepath.Dir(fileA), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fileA, []byte("hello"), 0o644); err != nil {
			t.Fatal(err)
		}
		fsA.TriggerFile([]string{fileA})
		fsA.Wait()
		waitFor(t, func() bool {
			manifest, err := remoteA.Manifest()
			return err == nil && len(manifest.Files) == 1 && len(manifest.Dirs) == 2
		})

		if err := (&Syncer{Root: rootB, Remote: remoteB, Mode: ModeTwoWay}).Sync(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(rootB, "gone", "sub", "hello.txt")); err != nil {
			t.Fatalf("cycle %d: expected peer file after upload: %v", cycle, err)
		}

		if err := os.RemoveAll(filepath.Join(rootA, "gone")); err != nil {
			t.Fatal(err)
		}
		fsA.TriggerFile([]string{fileA})
		fsA.Wait()
		waitFor(t, func() bool {
			manifest, err := remoteA.Manifest()
			return err == nil && len(manifest.Files) == 0 && len(manifest.Dirs) == 0
		})

		if err := (&Syncer{Root: rootB, Remote: remoteB, Mode: ModeTwoWay}).Sync(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(rootB, "gone")); !os.IsNotExist(err) {
			t.Fatalf("cycle %d: peer folder should be removed, stat err=%v", cycle, err)
		}
	}
}

func TestTwoWayEmptyDirIsMirroredAndRemoved(t *testing.T) {
	store, err := server.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(server.NewHandler(store, "token"))
	t.Cleanup(srv.Close)

	rootA := t.TempDir()
	rootB := t.TempDir()
	if err := os.MkdirAll(filepath.Join(rootA, "photos", "2024"), 0o755); err != nil {
		t.Fatal(err)
	}

	remoteA := NewRemote(srv.URL, "token")
	if err := remoteA.InitManifest(); err != nil {
		t.Fatal(err)
	}
	if err := (&Syncer{Root: rootA, Remote: remoteA, Mode: ModeTwoWay}).Sync(); err != nil {
		t.Fatal(err)
	}

	// The empty directory tree must reach the peer, not just files.
	remoteB := NewRemote(srv.URL, "token")
	if err := (&Syncer{Root: rootB, Remote: remoteB, Mode: ModeTwoWay}).Sync(); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(rootB, "photos", "2024")); err != nil || !info.IsDir() {
		t.Fatalf("empty dir was not mirrored to peer: err=%v", err)
	}

	// Removing the empty dir on B must propagate the removal back to A.
	if err := os.Remove(filepath.Join(rootB, "photos", "2024")); err != nil {
		t.Fatal(err)
	}
	if err := (&Syncer{Root: rootB, Remote: remoteB, Mode: ModeTwoWay}).Sync(); err != nil {
		t.Fatal(err)
	}
	manifest, err := remoteB.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := manifest.Dirs["photos/2024"]; ok {
		t.Fatal("photos/2024 should be removed from the server")
	}
	if _, ok := manifest.Dirs["photos"]; !ok {
		t.Fatal("photos should still exist on the server")
	}

	if err := (&Syncer{Root: rootA, Remote: remoteA, Mode: ModeTwoWay}).Sync(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(rootA, "photos", "2024")); !os.IsNotExist(err) {
		t.Fatalf("empty dir should be removed on A, stat err=%v", err)
	}
	if info, err := os.Stat(filepath.Join(rootA, "photos")); err != nil || !info.IsDir() {
		t.Fatalf("parent dir should survive on A: err=%v", err)
	}
}

func TestForceUploadPushesEmptyDirsToFreshServer(t *testing.T) {
	store, err := server.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(server.NewHandler(store, "token"))
	t.Cleanup(srv.Close)

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "albums", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "albums", "note.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}

	remote := NewRemote(srv.URL, "token")
	fs, err := NewFolderSyncer(root, remote, ModeTwoWay, 1, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fs.Stop)

	fs.SyncOrForceUpload() // server has no manifest yet → ForceUpload
	fs.Wait()

	waitFor(t, func() bool {
		manifest, err := remote.Manifest()
		if err != nil {
			return false
		}
		_, hasEmpty := manifest.Dirs["albums/empty"]
		_, hasFile := manifest.Files["albums/note.txt"]
		return hasEmpty && hasFile
	})
}

func TestScanTracksDirectories(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "tree", "branch", "leaf"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "tree", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tree", "branch", "file.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	manifest, err := scan(root, NewState())
	if err != nil {
		t.Fatal(err)
	}
	// Every directory, including empty ones, must be tracked so the full tree
	// can be mirrored to peers.
	for _, path := range []string{"tree", "tree/branch", "tree/branch/leaf", "tree/empty"} {
		if _, ok := manifest.Dirs[path]; !ok {
			t.Fatalf("%s must be tracked", path)
		}
	}
	if _, ok := manifest.Files["tree/branch/file.txt"]; !ok {
		t.Fatal("file must be tracked")
	}
	if _, ok := manifest.Dirs[".syncdrive"]; ok {
		t.Fatal(".syncdrive must be skipped")
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition was not met before timeout")
}
