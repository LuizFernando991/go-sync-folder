package client

import (
	"slices"
	"testing"

	"sync-drive/internal/syncmodel"
)

func files(paths ...string) map[string]syncmodel.FileMeta {
	m := make(map[string]syncmodel.FileMeta, len(paths))
	for _, p := range paths {
		m[p] = syncmodel.FileMeta{Path: p, SHA256: "h-" + p}
	}
	return m
}

func dirs(paths ...string) map[string]syncmodel.DirMeta {
	m := make(map[string]syncmodel.DirMeta, len(paths))
	for _, p := range paths {
		m[p] = syncmodel.DirMeta{Path: p}
	}
	return m
}

func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func TestBuildPlanCreatesEmptyDirRemotely(t *testing.T) {
	plan := BuildPlan(ModeTwoWay,
		tree{Files: files(), Dirs: dirs("photos", "photos/2024")},
		tree{Files: files(), Dirs: dirs()},
		tree{Files: files(), Dirs: dirs()},
	)
	want := []string{"photos", "photos/2024"}
	if !slices.Equal(plan.MkdirRemote, want) {
		t.Fatalf("MkdirRemote = %v, want %v (shallow-first)", plan.MkdirRemote, want)
	}
	if len(plan.RmdirRemote)+len(plan.RmdirLocal)+len(plan.MkdirLocal) != 0 {
		t.Fatalf("unexpected dir ops: %+v", plan)
	}
}

func TestBuildPlanCreatesEmptyDirLocally(t *testing.T) {
	plan := BuildPlan(ModeTwoWay,
		tree{Files: files(), Dirs: dirs()},
		tree{Files: files(), Dirs: dirs("a", "a/b")},
		tree{Files: files(), Dirs: dirs()},
	)
	want := []string{"a", "a/b"}
	if !slices.Equal(plan.MkdirLocal, want) {
		t.Fatalf("MkdirLocal = %v, want %v", plan.MkdirLocal, want)
	}
}

func TestBuildPlanImpliedDirsAreNotCreatedExplicitly(t *testing.T) {
	// A new local file implies its parent directories; the file write creates
	// them, so they must not appear as explicit mkdir operations.
	plan := BuildPlan(ModeTwoWay,
		tree{Files: files("a/b/c.txt"), Dirs: dirs("a", "a/b")},
		tree{Files: files(), Dirs: dirs()},
		tree{Files: files(), Dirs: dirs()},
	)
	if len(plan.MkdirRemote) != 0 {
		t.Fatalf("implied dirs should not be created explicitly, got %v", plan.MkdirRemote)
	}
	if len(plan.Uploads) != 1 || plan.Uploads[0].Path != "a/b/c.txt" {
		t.Fatalf("expected upload of a/b/c.txt, got %v", plan.Uploads)
	}
	if !slices.Equal(keys(plan.NextDirs), []string{"a", "a/b"}) {
		t.Fatalf("NextDirs = %v, want [a a/b]", keys(plan.NextDirs))
	}
}

func TestBuildPlanDeletesRemoteDirTreeWhenFolderRemovedLocally(t *testing.T) {
	plan := BuildPlan(ModeTwoWay,
		tree{Files: files(), Dirs: dirs()},
		tree{Files: files("gone/sub/hello.txt"), Dirs: dirs("gone", "gone/sub")},
		tree{Files: files("gone/sub/hello.txt"), Dirs: dirs("gone", "gone/sub")},
	)
	if !slices.Equal(plan.DeleteRemote, []string{"gone/sub/hello.txt"}) {
		t.Fatalf("DeleteRemote = %v", plan.DeleteRemote)
	}
	// Deep-first so a child is removed before its parent.
	want := []string{"gone/sub", "gone"}
	if !slices.Equal(plan.RmdirRemote, want) {
		t.Fatalf("RmdirRemote = %v, want %v (deep-first)", plan.RmdirRemote, want)
	}
	if len(plan.NextDirs) != 0 || len(plan.NextFiles) != 0 {
		t.Fatalf("nothing should survive: dirs=%v files=%v", plan.NextDirs, plan.NextFiles)
	}
}

func TestBuildPlanDeletesLocalDirTreeWhenFolderRemovedRemotely(t *testing.T) {
	plan := BuildPlan(ModeTwoWay,
		tree{Files: files("gone/x.txt"), Dirs: dirs("gone")},
		tree{Files: files(), Dirs: dirs()},
		tree{Files: files("gone/x.txt"), Dirs: dirs("gone")},
	)
	if !slices.Equal(plan.DeleteLocal, []string{"gone/x.txt"}) {
		t.Fatalf("DeleteLocal = %v", plan.DeleteLocal)
	}
	if !slices.Equal(plan.RmdirLocal, []string{"gone"}) {
		t.Fatalf("RmdirLocal = %v", plan.RmdirLocal)
	}
}

func TestBuildPlanKeepsDirWithConcurrentlyAddedLocalFile(t *testing.T) {
	// The directory was deleted remotely, but a brand-new local file appeared
	// inside it. The new file must win (upload) and the directory must survive,
	// not be removed.
	plan := BuildPlan(ModeTwoWay,
		tree{Files: files("dir/new.txt"), Dirs: dirs("dir")},
		tree{Files: files(), Dirs: dirs()},
		tree{Files: files(), Dirs: dirs("dir")},
	)
	if len(plan.RmdirLocal) != 0 {
		t.Fatalf("dir with a new local file must not be removed, got %v", plan.RmdirLocal)
	}
	if len(plan.Uploads) != 1 || plan.Uploads[0].Path != "dir/new.txt" {
		t.Fatalf("expected upload of the new file, got %v", plan.Uploads)
	}
	if _, ok := plan.NextDirs["dir"]; !ok {
		t.Fatal("dir must survive in next state")
	}
}

func TestBuildPlanPullDoesNotDeleteLocalOnlyDir(t *testing.T) {
	plan := BuildPlan(ModePull,
		tree{Files: files(), Dirs: dirs("local-only")},
		tree{Files: files(), Dirs: dirs()},
		tree{Files: files(), Dirs: dirs("local-only")},
	)
	if len(plan.RmdirLocal) != 0 || len(plan.MkdirRemote) != 0 {
		t.Fatalf("pull mode must not touch a local-only dir: %+v", plan)
	}
	if _, ok := plan.NextDirs["local-only"]; !ok {
		t.Fatal("local-only dir should be kept in pull mode")
	}
}
