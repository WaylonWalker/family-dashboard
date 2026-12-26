package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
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
	hls := r.URL.Query().Get("format") == "hls"
	duration := int64(30)
	if hls {
		duration = 5400
	}
	windowStart := start
	if hls {
		windowStart = start/300*300 - 3900
	}
	limit := min(windowStart+duration, now-2)
	if hls && limit/60*60 > start {
		limit = limit / 60 * 60
	}
	segments, err := a.frigateRequest(r, fmt.Sprintf("/api/%s/recordings?after=%d&before=%d", camera, windowStart-60, limit))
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
	// Frigate compresses gaps. Keep a contiguous window so offsets track wall time.
	contiguousEnd := func(from int64) int64 {
		edge := float64(from)
		for _, span := range spans {
			if span.Start > edge+0.15 {
				break
			}
			if span.End > edge {
				edge = span.End
			}
		}
		return min(int64(edge), limit)
	}
	end := contiguousEnd(windowStart)
	if end <= start {
		windowStart = start
		end = contiguousEnd(start)
	}
	if end <= start {
		http.Error(w, "No recording available for this time", http.StatusNotFound)
		return
	}
	if hls {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"start": windowStart, "end": end,
			"url": fmt.Sprintf("/kiosk/api/camera-vod/%s/%d/%d/master.m3u8", camera, windowStart, end),
		})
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
	if name == "deck-cameras.html" {
		csp := w.Header().Get("Content-Security-Policy")
		w.Header().Set("Content-Security-Policy", strings.Replace(csp, "img-src 'self' data:", "img-src 'self' data: blob:", 1))
	}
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
	case "input_menu", "input_select", "input_trigger_light", "input_trigger_medium", "input_trigger_full", "input_pointer_locked", "input_pointer_motion":
		log.Printf("deck_camera status=%s", input.Event)
	case "history_gap", "history_failed", "history_buffering", "history_hls_fallback", "history_started", "video_decode_failed", "live_disconnected", "live_started":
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
	if err != nil || !deckCameraName.MatchString(camera) || at > now-10 || at < now-30*86400 {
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

var deckHLSAsset = regexp.MustCompile(`^(master\.m3u8|(index|iframe)-[a-z0-9-]+\.m3u8|init-[a-z0-9-]+\.mp4|seg-[0-9]+-[a-z0-9-]+\.(m4s|ts|mp4))$`)
var deckPreviewAsset = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?-[0-9]+(\.[0-9]+)?\.mp4$`)

func (a *app) deckCameraVOD(w http.ResponseWriter, r *http.Request) {
	camera, asset := r.PathValue("camera"), r.PathValue("asset")
	start, e1 := strconv.ParseInt(r.PathValue("start"), 10, 64)
	end, e2 := strconv.ParseInt(r.PathValue("end"), 10, 64)
	now := a.now().Unix()
	if !a.frame(r) {
		http.Error(w, "Pair Family HQ to view recordings", http.StatusForbidden)
		return
	}
	if e1 != nil || e2 != nil || start < now-30*86400-5400 || end > now || end <= start || end-start > 5400 ||
		!deckCameraName.MatchString(camera) || !deckHLSAsset.MatchString(asset) {
		http.Error(w, "Invalid recording path", http.StatusBadRequest)
		return
	}
	a.deckCameraMedia(w, r, fmt.Sprintf("/vod/%s/start/%d/end/%d/%s", camera, start, end, asset), strings.HasSuffix(asset, ".m3u8"), start < now-3600)
}

func (a *app) deckPreparedPreview(w http.ResponseWriter, r *http.Request) {
	camera, asset := r.PathValue("camera"), r.PathValue("asset")
	if !a.frame(r) {
		http.Error(w, "Pair Family HQ to view previews", http.StatusForbidden)
		return
	}
	if !deckCameraName.MatchString(camera) || !deckPreviewAsset.MatchString(asset) {
		http.Error(w, "Invalid preview path", http.StatusBadRequest)
		return
	}
	a.deckCameraMedia(w, r, "/clips/previews/"+camera+"/"+asset, false, true)
}

func (a *app) deckPreparedPreviewIndex(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !a.frame(r) {
		http.Error(w, "Pair Family HQ to view previews", http.StatusForbidden)
		return
	}
	camera := r.PathValue("camera")
	at, err := strconv.ParseInt(r.URL.Query().Get("at"), 10, 64)
	now := a.now().Unix()
	if err != nil || !deckCameraName.MatchString(camera) || at < now-30*86400 || at > now {
		http.Error(w, "Invalid preview time", http.StatusBadRequest)
		return
	}
	hour := at / 3600 * 3600
	response, err := a.frigateRequest(r, fmt.Sprintf("/api/preview/%s/start/%d/end/%d", camera, hour-30, hour+3630))
	if err != nil {
		http.Error(w, "Preview index unavailable", http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	var previews []struct {
		Camera string  `json:"camera"`
		Source string  `json:"src"`
		Start  float64 `json:"start"`
		End    float64 `json:"end"`
	}
	if response.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&previews) != nil {
		http.Error(w, "Preview index unavailable", http.StatusBadGateway)
		return
	}
	type preview struct {
		URL   string  `json:"url"`
		Start float64 `json:"start"`
		End   float64 `json:"end"`
	}
	result := make([]preview, 0, len(previews))
	for _, item := range previews {
		asset, ok := strings.CutPrefix(item.Source, "/clips/previews/"+camera+"/")
		if item.Camera == camera && ok && deckPreviewAsset.MatchString(asset) && item.End > item.Start {
			result = append(result, preview{"/kiosk/api/camera-prepared-preview/" + camera + "/" + asset, item.Start, item.End})
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(result)
}

func (a *app) deckCameraMedia(w http.ResponseWriter, r *http.Request, path string, playlist, cacheable bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	base := strings.TrimRight(strings.TrimSpace(os.Getenv("FRIGATE_BASE_URL")), "/")
	if base == "" {
		http.Error(w, "Frigate not configured", http.StatusServiceUnavailable)
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, base+path, nil)
	if err != nil {
		http.Error(w, "Media unavailable", http.StatusBadGateway)
		return
	}
	if value := r.Header.Get("Range"); value != "" && !playlist {
		req.Header.Set("Range", value)
	}
	client := &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(req)
	if err != nil {
		http.Error(w, "Media unavailable", http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusPartialContent {
		code := http.StatusBadGateway
		if response.StatusCode == 404 || response.StatusCode == 400 {
			code = http.StatusNotFound
		}
		if response.StatusCode == 416 {
			code = http.StatusRequestedRangeNotSatisfiable
		}
		http.Error(w, "Media unavailable", code)
		return
	}
	for _, name := range []string{"Content-Range", "Accept-Ranges", "Content-Length"} {
		if value := response.Header.Get(name); value != "" {
			w.Header().Set(name, value)
		}
	}
	if cacheable && !playlist {
		w.Header().Set("Cache-Control", "private, max-age=300")
	}
	mediaType := "video/mp4"
	if playlist {
		mediaType = "application/vnd.apple.mpegurl"
	}
	if strings.HasSuffix(path, ".ts") {
		mediaType = "video/mp2t"
	}
	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(response.StatusCode)
	_, _ = io.Copy(w, response.Body)
}

func (a *app) deckCameraActivity(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !a.frame(r) {
		http.Error(w, "Pair Family HQ to view camera activity", http.StatusForbidden)
		return
	}
	camera := r.PathValue("camera")
	at, err := strconv.ParseInt(r.URL.Query().Get("at"), 10, 64)
	now := a.now().Unix()
	if err != nil || !deckCameraName.MatchString(camera) || at < now-30*86400 || at > now+5 {
		http.Error(w, "Invalid camera or time", http.StatusBadRequest)
		return
	}
	end := min(at+900, now)
	response, err := a.frigateRequest(r, fmt.Sprintf("/api/%s/recordings?after=%d&before=%d", camera, end-1800, end))
	if err != nil {
		http.Error(w, "Camera activity unavailable", http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	var spans []struct {
		Start   float64 `json:"start_time"`
		Motion  int     `json:"motion"`
		Objects int     `json:"objects"`
	}
	if response.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(response.Body, 2<<20)).Decode(&spans) != nil {
		http.Error(w, "Camera activity unavailable", http.StatusBadGateway)
		return
	}
	type activity struct {
		At        int64 `json:"at"`
		Detection bool  `json:"detection"`
		Motion    int   `json:"motion"`
	}
	minutes := make(map[int64]activity)
	for _, span := range spans {
		if span.Motion <= 0 && span.Objects <= 0 {
			continue
		}
		stamp := int64(span.Start)
		bucket := stamp / 60
		current, ok := minutes[bucket]
		if !ok || (span.Objects > 0 && !current.Detection) || ((span.Objects > 0) == current.Detection && stamp < current.At) {
			current.At = stamp
		}
		current.Detection = current.Detection || span.Objects > 0
		current.Motion += span.Motion
		minutes[bucket] = current
	}
	output := make([]activity, 0, len(minutes))
	for _, mark := range minutes {
		output = append(output, mark)
	}
	sort.Slice(output, func(i, j int) bool { return output[i].At < output[j].At })
	if end < now-120 {
		w.Header().Set("Cache-Control", "private, max-age=300")
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(output)
}

var deckFrameTimestamp = regexp.MustCompile(`^[0-9]{10}(\.[0-9]{1,9})?$`)

func (a *app) deckPreviewFrameIndex(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !a.frame(r) {
		http.Error(w, "Pair Family HQ to view previews", http.StatusForbidden)
		return
	}
	camera := r.PathValue("camera")
	at, err := strconv.ParseInt(r.URL.Query().Get("at"), 10, 64)
	now := a.now().Unix()
	if err != nil || !deckCameraName.MatchString(camera) || at < now-7200 || at > now {
		http.Error(w, "Invalid camera or preview time", http.StatusBadRequest)
		return
	}
	hour := at / 3600 * 3600
	response, err := a.frigateRequest(r, fmt.Sprintf("/api/preview/%s/start/%d/end/%d/frames", camera, hour-30, hour+3630))
	if err != nil {
		http.Error(w, "Preview frames unavailable", http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	var files []string
	if response.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&files) != nil {
		http.Error(w, "Preview frames unavailable", http.StatusBadGateway)
		return
	}
	frames := make([]string, 0, len(files))
	for _, file := range files {
		name, hasPrefix := strings.CutPrefix(file, "preview_"+camera+"-")
		frame, hasSuffix := strings.CutSuffix(name, ".webp")
		if hasPrefix && hasSuffix && deckFrameTimestamp.MatchString(frame) {
			frames = append(frames, frame)
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(frames)
}

func (a *app) deckPreviewFrame(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !a.frame(r) {
		http.Error(w, "Pair Family HQ to view previews", http.StatusForbidden)
		return
	}
	camera, frame := r.PathValue("camera"), r.PathValue("frame")
	if !deckCameraName.MatchString(camera) || !deckFrameTimestamp.MatchString(frame) {
		http.Error(w, "Invalid preview path", http.StatusBadRequest)
		return
	}
	response, err := a.frigateRequest(r, "/api/preview/preview_"+camera+"-"+frame+".webp/thumbnail.webp")
	if err != nil {
		http.Error(w, "Preview unavailable", http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "image/webp" {
		http.Error(w, "No preview available", http.StatusNotFound)
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=300")
	w.Header().Set("Content-Type", "image/webp")
	_, _ = io.Copy(w, io.LimitReader(response.Body, 1<<20))
}
