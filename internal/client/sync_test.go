package client

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sync-drive/internal/syncmodel"
)

// When the remote has no manifest (fresh server), pull mode should skip
// but push/two_way mode should upload local files instead of deleting them.

func TestSyncDeletesRemoteDirsWhenLocalFolderWasRemoved(t *testing.T) {
	now := time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC)
	checksum := fmt.Sprintf("%x", sha256.Sum256([]byte("hello")))
	manifest := syncmodel.Manifest{
		Files: map[string]syncmodel.FileMeta{
			"gone/sub/hello.txt": {
				Path:    "gone/sub/hello.txt",
				Size:    5,
				SHA256:  checksum,
				ModTime: now,
			},
		},
		Dirs: map[string]syncmodel.DirMeta{
			"gone":     {Path: "gone", ModTime: now},
			"gone/sub": {Path: "gone/sub", ModTime: now},
		},
	}
	var deleted []string
	remote := NewRemote("http://syncdrive.test", "token")
	remote.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/manifest":
			var b strings.Builder
			if err := json.NewEncoder(&b).Encode(manifest); err != nil {
				t.Fatal(err)
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Body:       io.NopCloser(strings.NewReader(b.String())),
				Header:     make(http.Header),
				Request:    r,
			}, nil
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/files/"):
			deleted = append(deleted, "file:"+strings.TrimPrefix(r.URL.Path, "/v1/files/"))
			return noContent(r), nil
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/dirs/"):
			deleted = append(deleted, "dir:"+strings.TrimPrefix(r.URL.Path, "/v1/dirs/"))
			return noContent(r), nil
		}
		t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		return nil, nil
	})}

	root := t.TempDir()
	state := NewState()
	state.Files["gone/sub/hello.txt"] = manifest.Files["gone/sub/hello.txt"]
	state.Dirs["gone"] = manifest.Dirs["gone"]
	state.Dirs["gone/sub"] = manifest.Dirs["gone/sub"]
	if err := SaveState(root, state); err != nil {
		t.Fatal(err)
	}

	s := &Syncer{Root: root, Remote: remote, Mode: ModeTwoWay}
	if err := s.Sync(); err != nil {
		t.Fatal(err)
	}

	// Both the file and the now-orphaned directory tree must be deleted remotely.
	want := map[string]bool{
		"file:gone/sub/hello.txt": true,
		"dir:gone/sub":            true,
		"dir:gone":                true,
	}
	for _, got := range deleted {
		delete(want, got)
	}
	if len(want) > 0 {
		t.Fatalf("missing remote deletes: %v; got %v", want, deleted)
	}
}

func TestSyncPullSkipsWhenRemoteManifestMissing(t *testing.T) {
	remote := NewRemote("http://syncdrive.test", "token")
	remote.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/manifest" {
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Status:     "404 Not Found",
				Body:       io.NopCloser(strings.NewReader("manifest not found\n")),
				Header:     make(http.Header),
				Request:    r,
			}, nil
		}
		t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		return nil, nil
	})}

	root := t.TempDir()
	path := filepath.Join(root, "note.txt")
	if err := os.WriteFile(path, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	s := &Syncer{Root: root, Remote: remote, Mode: ModePull}
	if err := s.Sync(); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(path); err != nil {
		t.Fatalf("pull mode must not delete local files when manifest is missing: %v", err)
	}
}

// SyncOrForceUpload (the manual UI sync path) should upload local files to a
// fresh server that has no manifest yet, without deleting anything locally.
func TestSyncOrForceUploadPushesLocalFilesWhenRemoteManifestMissing(t *testing.T) {
	uploaded := map[string]bool{}
	cleared := false
	remote := NewRemote("http://syncdrive.test", "token")
	remote.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/manifest" {
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Status:     "404 Not Found",
				Body:       io.NopCloser(strings.NewReader("manifest not found\n")),
				Header:     make(http.Header),
				Request:    r,
			}, nil
		}
		if r.Method == http.MethodPost && r.URL.Path == "/v1/manifest/clear" {
			cleared = true
			return noContent(r), nil
		}
		if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v1/files/") {
			name := strings.TrimPrefix(r.URL.Path, "/v1/files/")
			uploaded[name] = true
			content, _ := io.ReadAll(r.Body)
			h := sha256.New()
			h.Write(content)
			checksum := fmt.Sprintf("%x", h.Sum(nil))
			respBody := `{"path":"` + name + `","size":` + fmt.Sprint(len(content)) + `,"sha256":"` + checksum + `","mod_time":"2026-05-29T12:00:00Z"}`
			return &http.Response{
				StatusCode: http.StatusCreated,
				Status:     "201 Created",
				Body:       io.NopCloser(strings.NewReader(respBody)),
				Header:     make(http.Header),
				Request:    r,
			}, nil
		}
		t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		return nil, nil
	})}

	root := t.TempDir()
	path := filepath.Join(root, "hello.txt")
	if err := os.WriteFile(path, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	modTime := time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, modTime, modTime); err != nil {
		t.Fatal(err)
	}

	fs, err := NewFolderSyncer(root, remote, ModeTwoWay, 1, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fs.Stop)

	fs.SyncOrForceUpload()
	fs.Wait()

	if _, err := os.Stat(path); err != nil {
		t.Fatalf("local file must not be deleted when remote has no manifest: %v", err)
	}
	if !uploaded["hello.txt"] {
		t.Fatal("expected hello.txt to be uploaded to the new server")
	}
	if !cleared {
		t.Fatal("expected force upload to clear the remote root first")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func noContent(r *http.Request) *http.Response {
	return &http.Response{
		StatusCode: http.StatusNoContent,
		Status:     "204 No Content",
		Body:       io.NopCloser(strings.NewReader("")),
		Header:     make(http.Header),
		Request:    r,
	}
}
