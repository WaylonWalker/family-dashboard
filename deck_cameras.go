package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

var deckCameraName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)

func (a *app) deckCameraRecording(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !a.frame(r) {
		http.Error(w, "Pair Family HQ to view recordings", http.StatusForbidden)
		return
	}
	camera := r.PathValue("camera")
	start, err := strconv.ParseInt(r.URL.Query().Get("at"), 10, 64)
	now := a.now().Unix()
	if err != nil || !deckCameraName.MatchString(camera) || start > now-10 || start < now-int64((30*24*time.Hour)/time.Second) {
		http.Error(w, "Invalid camera or recording time", http.StatusBadRequest)
		return
	}
	limit := min(start+30, now-2)
	segments, err := a.frigateRequest(r, fmt.Sprintf("/api/%s/recordings?after=%d&before=%d", camera, start-60, limit))
	if err != nil {
		http.Error(w, "Recording index unavailable", http.StatusBadGateway)
		return
	}
	var spans []struct {
		Start float64 `json:"start_time"`
		End   float64 `json:"end_time"`
	}
	decodeErr := json.NewDecoder(io.LimitReader(segments.Body, 1<<20)).Decode(&spans)
	segments.Body.Close()
	if segments.StatusCode != http.StatusOK || decodeErr != nil {
		http.Error(w, "Recording index unavailable", http.StatusBadGateway)
		return
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].Start < spans[j].Start })
	edge := float64(start)
	for _, span := range spans {
		if span.Start > edge+0.15 {
			break
		}
		if span.End > edge {
			edge = span.End
		}
	}
	end := min(int64(edge), limit)
	if end <= start {
		http.Error(w, "No recording available for this time", http.StatusNotFound)
		return
	}
	endpoint := fmt.Sprintf("/api/%s/start/%d/end/%d/clip.mp4", url.PathEscape(camera), start, end)
	response, err := a.frigateRequest(r, endpoint)
	if err != nil {
		http.Error(w, "Recording unavailable", http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		http.Error(w, "No recording available for this time", http.StatusNotFound)
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("X-Recording-End", strconv.FormatInt(end, 10))
	_, _ = io.Copy(w, response.Body)
}

func (a *app) deckCameraPage(w http.ResponseWriter, r *http.Request) {
	if !a.frame(r) {
		a.pairPage(w, r)
		return
	}
	serveDeckCameraAsset(w, "deck-cameras.html", "text/html; charset=utf-8")
}

func serveDeckCameraAsset(w http.ResponseWriter, name, mediaType string) {
	securityHeaders(w)
	w.Header().Set("Cache-Control", "private, no-store")
	data, err := webFS.ReadFile("web/" + name)
	if err != nil {
		http.Error(w, "Camera monitor unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", mediaType)
	_, _ = w.Write(data)
}

func (a *app) deckCameraTelemetry(w http.ResponseWriter, r *http.Request) {
	if !a.frame(r) || !websocketOriginAllowed(r) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	var input struct {
		Event string `json:"event"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 512)).Decode(&input); err != nil {
		http.Error(w, "Invalid camera event", http.StatusBadRequest)
		return
	}
	switch input.Event {
	case "history_gap", "history_failed", "history_started", "video_decode_failed", "live_disconnected", "live_started":
		log.Printf("deck_camera status=%s", input.Event)
	default:
		http.Error(w, "Invalid camera event", http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *app) deckCameraPreview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !a.frame(r) {
		http.Error(w, "Pair Family HQ to view recordings", http.StatusForbidden)
		return
	}
	camera := r.PathValue("camera")
	at, err := strconv.ParseInt(r.URL.Query().Get("at"), 10, 64)
	now := a.now().Unix()
	if err != nil || !deckCameraName.MatchString(camera) || at > now-10 || at < now-86400 {
		http.Error(w, "Invalid camera or preview time", http.StatusBadRequest)
		return
	}
	response, err := a.frigateRequest(r, fmt.Sprintf("/api/%s/recordings/%d/snapshot.jpg?height=240", camera, at))
	if err != nil {
		http.Error(w, "Preview unavailable", http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || !strings.HasPrefix(response.Header.Get("Content-Type"), "image/jpeg") {
		http.Error(w, "No preview available", http.StatusNotFound)
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", "image/jpeg")
	_, _ = io.Copy(w, io.LimitReader(response.Body, 1<<20))
}
