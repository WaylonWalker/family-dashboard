package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestInstrumentHTTPPreservesPathValues(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /camera/{camera}/{asset}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("camera") != "driveway" || r.PathValue("asset") != "master.m3u8" {
			t.Errorf("route values lost: %q %q", r.PathValue("camera"), r.PathValue("asset"))
		}
		w.WriteHeader(http.StatusNoContent)
	})
	result := httptest.NewRecorder()
	instrumentHTTP(mux).ServeHTTP(result, httptest.NewRequest(http.MethodGet, "/camera/driveway/master.m3u8", nil))
	if result.Code != http.StatusNoContent {
		t.Fatalf("status = %d", result.Code)
	}
}
