package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"sync-drive/internal/syncmodel"
)

var ErrManifestMissing = errors.New("remote manifest missing")

type Remote struct {
	base   string
	token  string
	prefix string
	client *http.Client
}

func NewRemote(base, token string) *Remote {
	return &Remote{
		base:   strings.TrimRight(base, "/"),
		token:  token,
		client: http.DefaultClient,
	}
}

func (r *Remote) WithPrefix(prefix string) *Remote {
	cp := *r
	cp.prefix = cleanPrefix(prefix)
	return &cp
}

func (r *Remote) Manifest() (syncmodel.Manifest, error) {
	m, _, _, err := r.ManifestConditional("")
	return m, err
}

// ManifestConditional fetches the manifest, sending etag as If-None-Match when non-empty.
// Returns (manifest, newETag, changed, err). If the server returns 304, changed is false
// and manifest is zero — the caller should keep using its cached copy.
func (r *Remote) ManifestConditional(etag string) (syncmodel.Manifest, string, bool, error) {
	req, err := r.request(http.MethodGet, "/v1/manifest", nil)
	if err != nil {
		return syncmodel.Manifest{}, "", false, err
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return syncmodel.Manifest{}, "", false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified {
		return syncmodel.Manifest{}, etag, false, nil
	}
	if resp.StatusCode == http.StatusNotFound {
		return syncmodel.Manifest{}, "", false, ErrManifestMissing
	}
	if resp.StatusCode != http.StatusOK {
		return syncmodel.Manifest{}, "", false, responseError(resp)
	}

	var m syncmodel.Manifest
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		return syncmodel.Manifest{}, "", false, err
	}
	if m.Files == nil {
		m.Files = make(map[string]syncmodel.FileMeta)
	}
	if m.Dirs == nil {
		m.Dirs = make(map[string]syncmodel.DirMeta)
	}
	if r.prefix != "" {
		filtered := syncmodel.NewManifest()
		prefix := r.prefix + "/"
		for path, meta := range m.Files {
			if path == r.prefix {
				continue
			}
			if strings.HasPrefix(path, prefix) {
				meta.Path = strings.TrimPrefix(path, prefix)
				filtered.Files[meta.Path] = meta
			}
		}
		for path, meta := range m.Dirs {
			if path == r.prefix {
				continue
			}
			if strings.HasPrefix(path, prefix) {
				meta.Path = strings.TrimPrefix(path, prefix)
				filtered.Dirs[meta.Path] = meta
			}
		}
		m = filtered
	}
	return m, resp.Header.Get("ETag"), true, nil
}

// InitManifest creates an empty manifest on the server if none exists yet.
// Used by PushAll when a folder is empty so that GET /v1/manifest stops returning 404.
func (r *Remote) InitManifest() error {
	req, err := r.request(http.MethodPost, "/v1/manifest/init", nil)
	if err != nil {
		return err
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return responseError(resp)
	}
	return nil
}

// ClearRoot deletes every remote file and directory under this Remote's prefix.
// PushAll calls this before uploading so the server becomes an exact mirror of
// the local folder instead of keeping stale server-only entries.
func (r *Remote) ClearRoot() error {
	q := url.Values{}
	if r.prefix != "" {
		q.Set("prefix", r.prefix)
	}
	endpoint := "/v1/manifest/clear"
	if encoded := q.Encode(); encoded != "" {
		endpoint += "?" + encoded
	}
	req, err := r.request(http.MethodPost, endpoint, nil)
	if err != nil {
		return err
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return responseError(resp)
	}
	return nil
}

func (r *Remote) Download(path string) (io.ReadCloser, error) {
	req, err := r.request(http.MethodGet, "/v1/files/"+escapePath(r.remotePath(path)), nil)
	if err != nil {
		return nil, err
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, responseError(resp)
	}
	return resp.Body, nil
}

func (r *Remote) Upload(path string, meta syncmodel.FileMeta, body io.Reader) (syncmodel.FileMeta, error) {
	q := url.Values{}
	q.Set("mtime", meta.ModTime.Format(time.RFC3339))
	endpoint := "/v1/files/" + escapePath(r.remotePath(path)) + "?" + q.Encode()
	req, err := r.request(http.MethodPut, endpoint, body)
	if err != nil {
		return syncmodel.FileMeta{}, err
	}
	req.ContentLength = meta.Size
	resp, err := r.client.Do(req)
	if err != nil {
		return syncmodel.FileMeta{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		return syncmodel.FileMeta{}, responseError(resp)
	}
	var uploaded syncmodel.FileMeta
	if err := json.NewDecoder(resp.Body).Decode(&uploaded); err != nil {
		return syncmodel.FileMeta{}, err
	}
	return uploaded, nil
}

func (r *Remote) Delete(path string) error {
	req, err := r.request(http.MethodDelete, "/v1/files/"+escapePath(r.remotePath(path)), nil)
	if err != nil {
		return err
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return responseError(resp)
	}
	return nil
}

func (r *Remote) MkDir(path string, modTime time.Time) error {
	q := url.Values{}
	q.Set("mtime", modTime.Format(time.RFC3339))
	endpoint := "/v1/dirs/" + escapePath(r.remotePath(path)) + "?" + q.Encode()
	req, err := r.request(http.MethodPut, endpoint, nil)
	if err != nil {
		return err
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		return responseError(resp)
	}
	return nil
}

func (r *Remote) RmDir(path string) error {
	req, err := r.request(http.MethodDelete, "/v1/dirs/"+escapePath(r.remotePath(path)), nil)
	if err != nil {
		return err
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return responseError(resp)
	}
	return nil
}

func (r *Remote) remotePath(path string) string {
	path = strings.Trim(path, "/")
	if r.prefix == "" {
		return path
	}
	if path == "" {
		return r.prefix
	}
	return r.prefix + "/" + path
}

func (r *Remote) request(method, endpoint string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequest(method, r.base+endpoint, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+r.token)
	return req, nil
}

func cleanPrefix(prefix string) string {
	prefix = strings.TrimSpace(strings.ReplaceAll(prefix, "\\", "/"))
	prefix = strings.Trim(prefix, "/")
	return prefix
}

func responseError(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return fmt.Errorf("remote %s: %s", resp.Status, strings.TrimSpace(string(b)))
}

func escapePath(path string) string {
	parts := strings.Split(path, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}
