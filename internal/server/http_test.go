package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestManifestMissingReturnsNotFound(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(store, "token")

	req := httptest.NewRequest(http.MethodGet, "/v1/manifest", nil)
	req.Header.Set("Authorization", "Bearer token")
	resp := httptest.NewRecorder()

	handler.ServeHTTP(resp, req)

	if resp.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", resp.Code, http.StatusNotFound)
	}
}
