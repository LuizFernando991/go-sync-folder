package server

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"sync-drive/internal/syncpath"
)

type Handler struct {
	store *Store
	token string
}

func NewHandler(store *Store, token string) http.Handler {
	h := &Handler{store: store, token: token}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", h.health)
	mux.HandleFunc("GET /v1/manifest", h.auth(h.manifest))
	mux.HandleFunc("POST /v1/manifest/init", h.auth(h.manifestInit))
	mux.HandleFunc("POST /v1/manifest/clear", h.auth(h.manifestClear))
	mux.HandleFunc("GET /v1/files/", h.auth(h.download))
	mux.HandleFunc("PUT /v1/files/", h.auth(h.upload))
	mux.HandleFunc("DELETE /v1/files/", h.auth(h.delete))
	mux.HandleFunc("PUT /v1/dirs/", h.auth(h.mkdir))
	mux.HandleFunc("DELETE /v1/dirs/", h.auth(h.rmdir))
	return mux
}

func (h *Handler) health(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok\n"))
}

func (h *Handler) manifestInit(w http.ResponseWriter, _ *http.Request) {
	if err := h.store.Touch(); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) manifestClear(w http.ResponseWriter, r *http.Request) {
	if err := h.store.Clear(r.URL.Query().Get("prefix")); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) manifest(w http.ResponseWriter, r *http.Request) {
	manifest, version, ok := h.store.Manifest()
	if !ok {
		http.Error(w, "manifest not found", http.StatusNotFound)
		return
	}
	etag := fmt.Sprintf(`"%d"`, version)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("ETag", etag)
	writeJSON(w, manifest)
}

func (h *Handler) download(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(r.URL.Path, "/v1/files/")
	f, meta, err := h.store.Open(rel)
	if errors.Is(err, syncpath.ErrInvalidPath) {
		http.Error(w, "invalid path", http.StatusBadRequest)
		return
	}
	if errors.Is(err, os.ErrNotExist) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer f.Close()

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Sync-Path", meta.Path)
	w.Header().Set("X-Sync-SHA256", meta.SHA256)
	w.Header().Set("X-Sync-Mod-Time", meta.ModTime.Format(time.RFC3339))
	http.ServeContent(w, r, meta.Path, meta.ModTime, f)
}

func (h *Handler) upload(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(r.URL.Path, "/v1/files/")
	mtime, err := time.Parse(time.RFC3339, r.URL.Query().Get("mtime"))
	if err != nil {
		http.Error(w, "invalid mtime", http.StatusBadRequest)
		return
	}
	meta, err := h.store.Put(rel, r.Body, mtime)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(meta)
}

func (h *Handler) delete(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(r.URL.Path, "/v1/files/")
	if err := h.store.Delete(rel); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) mkdir(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(r.URL.Path, "/v1/dirs/")
	mtime, err := time.Parse(time.RFC3339, r.URL.Query().Get("mtime"))
	if err != nil {
		mtime = time.Now()
	}
	meta, err := h.store.PutDir(rel, mtime)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(meta)
}

func (h *Handler) rmdir(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(r.URL.Path, "/v1/dirs/")
	if err := h.store.DeleteDir(rel); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.token == "" {
			http.Error(w, "server token is not configured", http.StatusInternalServerError)
			return
		}
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(got), []byte(h.token)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}
