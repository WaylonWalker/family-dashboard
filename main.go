package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata"
	"unicode"
	"unicode/utf8"

	"github.com/gorilla/websocket"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

//go:embed web/*
var webFS embed.FS

const personAlertLifetime = 30 * time.Second

type Task struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Done  bool   `json:"done"`
}

type taskStore struct {
	mu    sync.Mutex
	path  string
	tasks []Task
}

func openStore(path string) (*taskStore, error) {
	s := &taskStore{path: path}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		s.tasks = []Task{{ID: newID(), Title: "Set the table"}, {ID: newID(), Title: "Take out recycling"}, {ID: newID(), Title: "Plan the weekend"}}
		return s, s.save()
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &s.tasks); err != nil {
		return nil, fmt.Errorf("decode tasks: %w", err)
	}
	if s.tasks == nil {
		s.tasks = []Task{}
	}
	return s, nil
}

func (s *taskStore) list() []Task {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Task(nil), s.tasks...)
}

func (s *taskStore) save() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s.tasks, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".tasks-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path)
}

func (s *taskStore) add(title string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.tasks) >= 100 {
		return errors.New("task limit reached")
	}
	s.tasks = append(s.tasks, Task{ID: newID(), Title: title})
	return s.save()
}

func (s *taskStore) change(id, action string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, task := range s.tasks {
		if task.ID != id {
			continue
		}
		switch action {
		case "toggle":
			s.tasks[i].Done = !task.Done
		case "delete":
			s.tasks = append(s.tasks[:i], s.tasks[i+1:]...)
		default:
			return errors.New("invalid action")
		}
		return s.save()
	}
	return errors.New("task not found")
}

func newID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(buf[:])
}

type Event struct {
	Date             string
	Weekday          string
	Time             string
	Start            string
	End              string
	Relative         string
	AllDay           bool
	SpanDays         int
	Status           string
	Countdown        string
	LeaveLabel       string
	LeaveAt          string
	LeaveCountdown   string
	LeaveForPickup   bool
	TravelLabel      string
	TravelMinutes    int
	TravelDecision   string
	ReviewKey        string
	WeatherAt        string
	WeatherIcon      string
	WeatherTemp      string
	WeatherCondition string
	WeatherWear      string
	Title            string
	Category         string
}

type SchoolCard struct {
	Name, LeaveAt, LateAt, HomeAt, LeaveClock, HomeClock     string
	LeaveCountdown, LateCountdown, HomeCountdown             string
	Wear, RainNote, PickupAlertAt, PickupAt, PickupCountdown string
	PickupAlert                                              bool
}

type travelRule struct {
	Aliases       []string `json:"aliases"`
	Location      string   `json:"location,omitempty"`
	Minutes       int      `json:"minutes,omitempty"`
	Cutover       string   `json:"cutover,omitempty"`
	BeforeMinutes int      `json:"before_minutes,omitempty"`
	AfterMinutes  int      `json:"after_minutes,omitempty"`
}

func parseTravelRules(raw string) ([]travelRule, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var rules []travelRule
	if err := json.Unmarshal([]byte(raw), &rules); err != nil {
		return nil, err
	}
	for _, rule := range rules {
		if len(rule.Aliases) == 0 {
			return nil, errors.New("travel rule has no aliases")
		}
		if rule.Cutover == "" {
			if rule.Minutes < 1 || rule.BeforeMinutes != 0 || rule.AfterMinutes != 0 {
				return nil, errors.New("invalid fixed travel duration")
			}
		} else if _, err := time.Parse("15:04", rule.Cutover); err != nil || rule.BeforeMinutes < 1 || rule.AfterMinutes < 1 || rule.Minutes != 0 {
			return nil, errors.New("invalid cutover travel duration")
		}
		for _, alias := range rule.Aliases {
			if normalizeEventTitle(alias) == "" {
				return nil, errors.New("travel rule has an empty alias")
			}
		}
	}
	return rules, nil
}

func estimateTravel(title string, start time.Time, rules []travelRule) (int, string, bool) {
	title = " " + normalizeEventTitle(title) + " "
	bestAliasLength := 0
	bestMinutes, bestLocation := 0, ""
	for _, rule := range rules {
		for _, alias := range rule.Aliases {
			normalizedAlias := normalizeEventTitle(alias)
			phrase := " " + normalizedAlias + " "
			if !strings.Contains(title, phrase) {
				continue
			}
			if len(normalizedAlias) <= bestAliasLength {
				continue
			}
			minutes := rule.Minutes
			if rule.Cutover != "" {
				cutover, _ := time.Parse("15:04", rule.Cutover)
				clock := start.Hour()*60 + start.Minute()
				if clock < cutover.Hour()*60+cutover.Minute() {
					minutes = rule.BeforeMinutes
				} else {
					minutes = rule.AfterMinutes
				}
			}
			bestAliasLength = len(normalizedAlias)
			bestMinutes, bestLocation = minutes, rule.Location
		}
	}
	return bestMinutes, bestLocation, bestAliasLength > 0
}

func normalizeEventTitle(s string) string {
	words := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})
	return strings.Join(words, " ")
}

func addTravelEstimate(event *Event, rules []travelRule, now time.Time, loc *time.Location) {
	if event == nil {
		return
	}
	start, err := time.Parse(time.RFC3339, event.Start)
	if err != nil {
		return
	}
	minutes, destination, ok := estimateTravel(event.Title, start, rules)
	if !ok {
		return
	}
	setTravelDuration(event, minutes, destination, now, loc)
}

func setTravelDuration(event *Event, minutes int, destination string, now time.Time, loc *time.Location) {
	if event == nil || minutes < 1 || minutes > 360 {
		return
	}
	travel := time.Duration(minutes) * time.Minute
	event.TravelMinutes = minutes
	event.TravelDecision = travelDecisionNeeded
	event.TravelLabel = fmt.Sprintf("%d min each way", minutes)
	if destination != "" {
		event.TravelLabel += " to " + destination
	}
	if event.AllDay {
		return
	}
	start, err := time.Parse(time.RFC3339, event.Start)
	if err != nil {
		return
	}
	leaveAt := start.Add(-travel)
	if !now.Before(start) {
		if end, err := time.Parse(time.RFC3339, event.End); err == nil && end.After(start) {
			leaveAt = end.Add(-travel)
			event.LeaveForPickup = true
		}
	}
	event.LeaveAt = leaveAt.Format(time.RFC3339)
	event.LeaveCountdown = formatLeaveCountdown(leaveAt.Sub(now))
	if !leaveAt.After(now) {
		if event.LeaveForPickup {
			event.LeaveLabel = "Leave for pickup now"
		} else {
			event.LeaveLabel = "Leave now"
		}
	} else if event.LeaveForPickup {
		event.LeaveLabel = "Leave for pickup by " + leaveAt.In(loc).Format("3:04 PM")
	} else {
		event.LeaveLabel = "Leave by " + leaveAt.In(loc).Format("3:04 PM")
	}
}

func formatLeaveCountdown(remaining time.Duration) string {
	if remaining <= 0 {
		return "NOW"
	}
	seconds := int((remaining + time.Second - 1) / time.Second)
	if seconds < 60 {
		return fmt.Sprintf("%ds", seconds)
	}
	minutes := seconds / 60
	if minutes < 60 {
		return fmt.Sprintf("%dm", minutes)
	}
	hours := minutes / 60
	if hours < 24 {
		if minutes%60 == 0 {
			return fmt.Sprintf("%dh", hours)
		}
		return fmt.Sprintf("%dh %dm", hours, minutes%60)
	}
	days := hours / 24
	if hours%24 == 0 {
		return fmt.Sprintf("%dd", days)
	}
	return fmt.Sprintf("%dd %dh", days, hours%24)
}

type Day struct {
	Label  string
	Number string
	Today  bool
}
type HolidayBanner struct {
	Key           string
	Title         string
	Kicker        string
	Tagline       string
	Icon          string
	SecondaryIcon string
	Date          time.Time
	DateLabel     string
}
type TomorrowEvent struct {
	Title  string
	Time   string
	AllDay bool
}
type Page struct {
	WeatherKind                string
	BirthdayMessage            string
	Holiday                    *HolidayBanner
	HolidayOptions             []HolidayBanner
	HolidayPreview             string
	HolidayPreviewSettingsOpen bool
	HolidayPreviewFocus        string
	Hour24                     int
	CalendarBadge              string
	CalendarNote               string
	CalendarMessage            string
	Weather                    weatherView
	Today                      string
	Tomorrow                   string
	TomorrowEvents             []TomorrowEvent
	TomorrowEventsMore         int
	TomorrowWeather            tomorrowWeather
	Clock                      string
	Period                     string
	Days                       []Day
	Events                     []Event
	TravelReview               []Event
	CanManageTravel            bool
	CanManage                  bool
	Announcement               string
	LowPowerMode               string
	LowPowerModeUntil          string
	LowPowerUntilLabel         string
	ViewPanel                  string
	LiveCamera                 bool
	CameraIndex                int
	NextUp                     *Event
	SchoolCards                []SchoolCard
	SchoolAfternoon            bool
	Tasks                      []Task
	Count                      int
	CSRF                       string
	KioskMode                  bool
	DevMode                    bool
	TaskAction                 string
}

type app struct {
	calendar          *calendarFeed
	schoolCalendar    []byte
	weather           *weatherFeed
	store             *taskStore
	tmpl              *template.Template
	csrf              string
	tz                *time.Location
	now               func() time.Time
	auth              authConfig
	travelRules       []travelRule
	travelReviews     *travelDecisionStore
	devices           *deviceStore
	pairings          *pairingPool
	devMode           bool
	devVersion        string
	metricsHandler    http.Handler
	pairTpl           *template.Template
	approveTpl        *template.Template
	approveDoneTpl    *template.Template
	devicesTpl        *template.Template
	frigateMu         sync.Mutex
	frigateCameraMu   sync.Mutex
	frigateCameras    map[string]frigateCamera
	frigateCameraAt   time.Time
	sensorStatusMu    sync.Mutex
	sensorStatusAt    time.Time
	sensorStatus      []string
	frigateClients    map[chan frigateEvent]struct{}
	frigateToken      string
	controlToken      string
	frigateActive     map[string]frigateEvent
	lastPersonEvent   frigateEvent
	lastPersonAt      time.Time
	announcement      string
	announcementFile  string
	lowPowerMode      string
	lowPowerModeUntil time.Time
	viewPanel         string
	liveCamera        bool
	cameraIndex       int
}

type frigateEvent struct {
	ID                 string  `json:"id"`
	CommandID          string  `json:"command_id,omitempty"`
	BridgeReceivedAtMS int64   `json:"bridge_received_at_ms,omitempty"`
	ServerReceivedAtMS int64   `json:"server_received_at_ms,omitempty"`
	Action             string  `json:"action,omitempty"`
	Camera             string  `json:"camera"`
	Label              string  `json:"label"`
	Timestamp          string  `json:"timestamp"`
	ExpiresAt          string  `json:"expires_at,omitempty"`
	Snapshot           string  `json:"snapshot"`
	SnapshotURL        string  `json:"snapshot_url,omitempty"`
	ClipURL            string  `json:"clip_url"`
	Kind               string  `json:"kind,omitempty"`
	Sensor             string  `json:"sensor,omitempty"`
	TemperatureF       float64 `json:"temperature_f,omitempty"`
	Severity           string  `json:"severity,omitempty"`
	Active             bool    `json:"active,omitempty"`
	Message            string  `json:"message,omitempty"`
	Panel              string  `json:"panel,omitempty"`
	CameraIndex        int     `json:"camera_index,omitempty"`
	PowerMode          string  `json:"power_mode,omitempty"`
	PowerModeExpiresAt string  `json:"power_mode_expires_at,omitempty"`
}

type frigateCamera struct {
	Enabled *bool `json:"enabled"`
	Live    struct {
		Streams map[string]string `json:"streams"`
	} `json:"live"`
}

func newApp(path string) (*app, error) {
	store, err := openStore(path)
	if err != nil {
		return nil, err
	}
	tpl, err := template.ParseFS(webFS, "web/index.html")
	if err != nil {
		return nil, err
	}
	tz, err := time.LoadLocation("America/Chicago")
	if err != nil {
		return nil, err
	}
	secretURL := strings.TrimSpace(os.Getenv("GOOGLE_CALENDAR_ICAL_URL"))
	feed, err := newCalendarFeed(secretURL, tz)
	if err != nil {
		if os.Getenv("FAMILY_DASHBOARD_DEV_MODE") != "1" {
			return nil, err
		}
		// A bad local .env shouldn't stop the UI developer. The bundled school
		// calendar remains available while the Google feed is disconnected.
		log.Printf("Calendar configuration warning:\n%v\n\nContinuing with the bundled school calendar because 'just serve' is for development. Fix .env and restart to use the Google feed.", err)
		feed = nil
	} else if secretURL == "" && os.Getenv("FAMILY_DASHBOARD_DEV_MODE") == "1" {
		log.Printf("Calendar: showing bundled school events; add GOOGLE_CALENDAR_ICAL_URL to .env to include family events.")
	}
	schoolCalendar, err := webFS.ReadFile("web/calendars/dunlap-school-2026-27.ics")
	if err != nil {
		return nil, fmt.Errorf("read embedded school calendar: %w", err)
	}
	weather, err := newWeatherFeed(tz)
	if err != nil {
		if os.Getenv("FAMILY_DASHBOARD_DEV_MODE") != "1" {
			return nil, err
		}
		log.Printf("Weather configuration warning: %v\nContinuing without weather in local development; fix .env and restart just serve.", err)
	}
	travelRules, err := parseTravelRules(os.Getenv("FAMILY_TRAVEL_RULES_JSON"))
	if err != nil {
		return nil, errors.New("invalid FAMILY_TRAVEL_RULES_JSON configuration")
	}
	if os.Getenv("FAMILY_DASHBOARD_DEV_MODE") == "1" {
		travelRules = append(travelRules, travelRule{Aliases: []string{"Demo outing"}, Location: "Demo destination", Minutes: 20})
	}
	travelRules = append(travelRules,
		travelRule{
			Aliases:  []string{"Ayla Vv"},
			Location: "Lakeview",
			Minutes:  20,
		},
		travelRule{
			Aliases:  []string{"7th grade conferences", "Wyatt conference"},
			Location: "Dunlap School",
			Minutes:  15,
		},
	)
	travelReviews, err := openTravelDecisionStore(filepath.Join(filepath.Dir(path), "travel-decisions.json"))
	if err != nil {
		return nil, fmt.Errorf("open travel decisions: %w", err)
	}
	announcementFile := strings.TrimSpace(os.Getenv("ANNOUNCEMENT_FILE"))
	if announcementFile == "" {
		announcementFile = filepath.Join(filepath.Dir(path), "announcement.json")
	}
	a := &app{store: store, tmpl: tpl, csrf: newID(), tz: tz, now: time.Now, calendar: feed, schoolCalendar: schoolCalendar, weather: weather, travelRules: travelRules, travelReviews: travelReviews, devMode: os.Getenv("FAMILY_DASHBOARD_DEV_MODE") == "1", devVersion: newID(), frigateClients: make(map[chan frigateEvent]struct{}), frigateToken: strings.TrimSpace(os.Getenv("FRIGATE_EVENT_TOKEN")), frigateActive: make(map[string]frigateEvent), announcementFile: announcementFile, lowPowerMode: "auto", viewPanel: "weather"}
	if err := a.loadAnnouncement(); err != nil {
		return nil, err
	}
	a.controlToken = strings.TrimSpace(os.Getenv("DASHBOARD_CONTROL_TOKEN"))
	if a.controlToken == "" {
		a.controlToken = a.frigateToken
	}
	if err := a.initializeAuth(path); err != nil {
		return nil, err
	}
	return a, nil
}

func (a *app) loadAnnouncement() error {
	data, err := os.ReadFile(a.announcementFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read announcement: %w", err)
	}
	var state struct {
		Message           string    `json:"message"`
		Panel             string    `json:"panel"`
		LiveCamera        bool      `json:"live_camera"`
		CameraIndex       int       `json:"camera_index"`
		LowPowerMode      string    `json:"low_power_mode"`
		LowPowerModeUntil time.Time `json:"low_power_mode_until"`
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return fmt.Errorf("decode announcement: %w", err)
	}
	a.announcement = state.Message
	if state.Panel == "weather" || state.Panel == "tasks" || state.Panel == "cameras" {
		a.viewPanel = state.Panel
	}
	a.liveCamera = state.LiveCamera
	if state.CameraIndex >= 0 && state.CameraIndex < 10000 {
		a.cameraIndex = state.CameraIndex
	}
	needsSave := false
	switch state.LowPowerMode {
	case "low-power", "awake":
		if !state.LowPowerModeUntil.IsZero() && a.now().Before(state.LowPowerModeUntil) {
			a.lowPowerMode = state.LowPowerMode
			a.lowPowerModeUntil = state.LowPowerModeUntil
		} else {
			a.lowPowerMode = "auto"
			needsSave = true
		}
	case "auto":
		a.lowPowerMode = "auto"
	}
	if needsSave {
		return a.saveAnnouncementLocked(a.announcement)
	}
	return nil
}

func (a *app) nextPowerBoundary(mode string, now time.Time) time.Time {
	local := now.In(a.tz)
	hour, minute := 6, 30
	if mode == "awake" {
		hour, minute = 22, 0
	}
	boundary := time.Date(local.Year(), local.Month(), local.Day(), hour, minute, 0, 0, a.tz)
	if !boundary.After(local) {
		boundary = boundary.AddDate(0, 0, 1)
	}
	return boundary
}

func (a *app) normalizeLowPowerModeLocked() bool {
	if a.lowPowerMode != "auto" && (a.lowPowerModeUntil.IsZero() || !a.now().Before(a.lowPowerModeUntil)) {
		a.lowPowerMode = "auto"
		a.lowPowerModeUntil = time.Time{}
		return true
	}
	return false
}

func (a *app) lowPowerExpiresAt() string {
	if a.lowPowerModeUntil.IsZero() {
		return ""
	}
	return a.lowPowerModeUntil.Format(time.RFC3339)
}

func (a *app) lowPowerUntilLabel() string {
	if a.lowPowerModeUntil.IsZero() {
		return ""
	}
	return a.lowPowerModeUntil.In(a.tz).Format("3:04 PM")
}

func (a *app) saveAnnouncementLocked(message string) error {
	if err := os.MkdirAll(filepath.Dir(a.announcementFile), 0700); err != nil {
		return err
	}
	data, err := json.Marshal(struct {
		Message           string    `json:"message"`
		Panel             string    `json:"panel"`
		LiveCamera        bool      `json:"live_camera"`
		CameraIndex       int       `json:"camera_index"`
		LowPowerMode      string    `json:"low_power_mode"`
		LowPowerModeUntil time.Time `json:"low_power_mode_until,omitempty"`
	}{Message: message, Panel: a.viewPanel, LiveCamera: a.liveCamera, CameraIndex: a.cameraIndex, LowPowerMode: a.lowPowerMode, LowPowerModeUntil: a.lowPowerModeUntil})
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(a.announcementFile), ".announcement-*")
	if err != nil {
		return err
	}
	tmp := file.Name()
	defer os.Remove(tmp)
	if err = file.Chmod(0600); err == nil {
		_, err = file.Write(append(data, '\n'))
	}
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, a.announcementFile)
}

func (a *app) updateAnnouncement(message string) error {
	a.frigateMu.Lock()
	defer a.frigateMu.Unlock()
	if err := a.saveAnnouncementLocked(message); err != nil {
		return err
	}
	a.announcement = message
	event := frigateEvent{ID: "announcement-" + newID(), Kind: "announcement", Message: message, Active: message != ""}
	for client := range a.frigateClients {
		select {
		case client <- event:
		default:
			// The latest shared state wins over stale queued events so connected
			// displays converge even when a client briefly falls behind.
			select {
			case <-client:
			default:
			}
			select {
			case client <- event:
			default:
			}
		}
	}
	return nil
}

func (a *app) updateKioskDisplay(action string) (string, int, error) {
	a.frigateMu.Lock()
	defer a.frigateMu.Unlock()
	a.normalizeLowPowerModeLocked()
	previousPanel, previousLive, previousCamera, previousPower, previousPowerUntil := a.viewPanel, a.liveCamera, a.cameraIndex, a.lowPowerMode, a.lowPowerModeUntil
	event := frigateEvent{ID: "display-" + newID(), Kind: "remote-control"}
	switch action {
	case "panel-weather", "panel-tasks", "panel-cameras":
		a.viewPanel = strings.TrimPrefix(action, "panel-")
		a.liveCamera = false
		event.Action = "panel-set"
		event.Panel = a.viewPanel
	case "panel-next", "panel-previous":
		panels := []string{"weather", "tasks", "cameras"}
		index := 0
		for i, panel := range panels {
			if panel == a.viewPanel {
				index = i
				break
			}
		}
		if action == "panel-next" {
			index = (index + 1) % len(panels)
		} else {
			index = (index + len(panels) - 1) % len(panels)
		}
		a.viewPanel = panels[index]
		a.liveCamera = false
		event.Action = "panel-set"
		event.Panel = a.viewPanel
	case "live-open":
		a.liveCamera = true
		event.Action = "live-open"
		event.CameraIndex = a.cameraIndex
		event.Panel = a.viewPanel
	case "live-next":
		a.liveCamera = true
		a.cameraIndex = (a.cameraIndex + 1) % 10000
		event.Action = "live-open"
		event.CameraIndex = a.cameraIndex
		event.Panel = a.viewPanel
	case "live-close":
		a.liveCamera = false
		event.Action = "live-close"
		event.Panel = a.viewPanel
	case "low-power-on":
		a.lowPowerMode = "low-power"
		a.lowPowerModeUntil = a.nextPowerBoundary(a.lowPowerMode, a.now())
		a.liveCamera = false
		if a.viewPanel == "cameras" {
			a.viewPanel = "weather"
		}
		event.Action = "low-power-set"
		event.PowerMode = a.lowPowerMode
		event.Panel = a.viewPanel
	case "low-power-off":
		a.lowPowerMode = "awake"
		a.lowPowerModeUntil = a.nextPowerBoundary(a.lowPowerMode, a.now())
		event.Action = "low-power-set"
		event.PowerMode = a.lowPowerMode
	case "low-power-auto":
		a.lowPowerMode = "auto"
		a.lowPowerModeUntil = time.Time{}
		event.Action = "low-power-set"
		event.PowerMode = a.lowPowerMode
	default:
		return "", 0, errors.New("unsupported kiosk display action")
	}
	event.PowerMode = a.lowPowerMode
	event.PowerModeExpiresAt = a.lowPowerExpiresAt()
	if err := a.saveAnnouncementLocked(a.announcement); err != nil {
		a.viewPanel, a.liveCamera, a.cameraIndex = previousPanel, previousLive, previousCamera
		a.lowPowerMode = previousPower
		a.lowPowerModeUntil = previousPowerUntil
		return "", 0, err
	}
	queued := 0
	for client := range a.frigateClients {
		select {
		case client <- event:
		default:
			select {
			case <-client:
			default:
			}
			select {
			case client <- event:
			default:
			}
		}
		queued++
	}
	return event.ID, queued, nil
}

func (a *app) page(now time.Time) Page {
	return a.pageContext(context.Background(), now)
}

func weekStrip(now time.Time, loc *time.Location) []Day {
	today := now.In(loc)
	sunday := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, -int(today.Weekday()))
	days := make([]Day, 0, 7)
	for i := 0; i < 7; i++ {
		day := sunday.AddDate(0, 0, i)
		days = append(days, Day{Label: day.Format("Mon"), Number: day.Format("2"), Today: day.Year() == today.Year() && day.YearDay() == today.YearDay()})
	}
	return days
}

func birthdayMessage(now time.Time, loc *time.Location) string {
	today := now.In(loc)
	birthdays := []struct {
		name  string
		month time.Month
		day   int
	}{
		{name: "Wyatt", month: time.November, day: 9},
		{name: "Ayla", month: time.October, day: 18},
		{name: "Rhiannon", month: time.March, day: 4},
		{name: "Waylon", month: time.March, day: 26},
	}
	names := make([]string, 0, len(birthdays))
	for _, birthday := range birthdays {
		if today.Month() == birthday.month && today.Day() == birthday.day {
			names = append(names, birthday.name)
		}
	}
	switch len(names) {
	case 0:
		return ""
	case 1:
		return "Happy birthday, " + names[0] + "!"
	default:
		return "Happy birthday, " + strings.Join(names[:len(names)-1], ", ") + " & " + names[len(names)-1] + "!"
	}
}

func observedFederalHoliday(date time.Time) time.Time {
	switch date.Weekday() {
	case time.Saturday:
		date = date.AddDate(0, 0, -1)
	case time.Sunday:
		date = date.AddDate(0, 0, 1)
	}
	return time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, date.Location())
}

func nthWeekdayOfMonth(year int, month time.Month, weekday time.Weekday, occurrence int, loc *time.Location) time.Time {
	first := time.Date(year, month, 1, 0, 0, 0, 0, loc)
	offset := (int(weekday) - int(first.Weekday()) + 7) % 7
	return first.AddDate(0, 0, offset+7*(occurrence-1))
}

func lastWeekdayOfMonth(year int, month time.Month, weekday time.Weekday, loc *time.Location) time.Time {
	firstNextMonth := time.Date(year, month+1, 1, 0, 0, 0, 0, loc)
	last := firstNextMonth.AddDate(0, 0, -1)
	offset := (int(last.Weekday()) - int(weekday) + 7) % 7
	return last.AddDate(0, 0, -offset)
}

func federalHolidaySchedule(year int, loc *time.Location) []HolidayBanner {
	fixed := func(month time.Month, day int) time.Time {
		return time.Date(year, month, day, 0, 0, 0, 0, loc)
	}
	holiday := func(key, title, kicker, tagline, icon, secondaryIcon string, date time.Time) HolidayBanner {
		return HolidayBanner{Key: key, Title: title, Kicker: kicker, Tagline: tagline, Icon: icon, SecondaryIcon: secondaryIcon, Date: date, DateLabel: date.Format("Mon, Jan 2")}
	}
	holidayDate := func(date time.Time) time.Time { return observedFederalHoliday(date) }
	holidays := []HolidayBanner{
		holiday("new-years-day", "New Year's Day", "FRESH START", "Raise a glass to the next chapter.", "spark", "clock", holidayDate(fixed(time.January, 1))),
		holiday("mlk-day", "Martin Luther King Jr. Day", "DAY OF SERVICE", "A day to serve, remember, and build together.", "heart", "spark", nthWeekdayOfMonth(year, time.January, time.Monday, 3, loc)),
		holiday("washingtons-birthday", "Presidents' Day", "WASHINGTON'S BIRTHDAY", "A little history, a lot of character.", "spark", "compass", nthWeekdayOfMonth(year, time.February, time.Monday, 3, loc)),
		holiday("memorial-day", "Memorial Day", "IN MEMORY", "Remembering those who gave their lives in service.", "poppy", "spark", lastWeekdayOfMonth(year, time.May, time.Monday, loc)),
		holiday("juneteenth", "Juneteenth", "JUNETEENTH NATIONAL INDEPENDENCE DAY", "Freedom, history, and joy.", "spark", "sun", holidayDate(fixed(time.June, 19))),
		holiday("independence-day", "Independence Day", "FOURTH OF JULY", "Stars, stripes, and backyard night skies.", "firework", "spark", holidayDate(fixed(time.July, 4))),
		holiday("labor-day", "Labor Day", "LABOR DAY", "Here's to the hands that make it happen.", "settings", "sun", nthWeekdayOfMonth(year, time.September, time.Monday, 1, loc)),
		holiday("columbus-day", "Columbus Day", "AUTUMN DISCOVERY", "A fall day to learn about the places we call home.", "compass", "leaf", nthWeekdayOfMonth(year, time.October, time.Monday, 2, loc)),
		holiday("veterans-day", "Veterans Day", "VETERANS DAY", "Honoring all who served.", "medal", "spark", holidayDate(fixed(time.November, 11))),
		holiday("thanksgiving-day", "Thanksgiving Day", "GATHER ROUND", "Second helpings are encouraged.", "leaf", "leaf", nthWeekdayOfMonth(year, time.November, time.Thursday, 4, loc)),
		holiday("christmas-day", "Christmas Day", "CHRISTMAS", "Let the lights stay on a little longer.", "tree", "spark", holidayDate(fixed(time.December, 25))),
	}
	sort.SliceStable(holidays, func(i, j int) bool { return holidays[i].Date.Before(holidays[j].Date) })
	return holidays
}

func sameLocalDay(left, right time.Time, loc *time.Location) bool {
	left = left.In(loc)
	right = right.In(loc)
	return left.Year() == right.Year() && left.Month() == right.Month() && left.Day() == right.Day()
}

func federalHolidayForDate(now time.Time, loc *time.Location) *HolidayBanner {
	today := now.In(loc)
	for year := today.Year() - 1; year <= today.Year()+1; year++ {
		for _, holiday := range federalHolidaySchedule(year, loc) {
			if sameLocalDay(today, holiday.Date, loc) {
				return &holiday
			}
		}
	}
	return nil
}

func loopbackRequest(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = strings.Trim(r.RemoteAddr, "[]")
	}
	address := net.ParseIP(host)
	return address != nil && address.IsLoopback()
}

func (a *app) holidayPreview(r *http.Request, page *Page, kiosk bool, now time.Time) {
	page.HolidayPreview = "auto"
	if !a.devMode || kiosk || !loopbackRequest(r) {
		return
	}
	page.HolidayOptions = federalHolidaySchedule(now.In(a.tz).Year(), a.tz)
	preview := r.URL.Query().Get("holiday-preview")
	if step := r.URL.Query().Get("holiday-step"); step == "previous" || step == "next" {
		page.HolidayPreviewSettingsOpen = true
		page.HolidayPreviewFocus = step
		currentKey := preview
		if currentKey == "" || currentKey == "auto" || currentKey == "none" {
			if page.Holiday != nil {
				currentKey = page.Holiday.Key
			}
		}
		currentIndex := -1
		for i, holiday := range page.HolidayOptions {
			if holiday.Key == currentKey {
				currentIndex = i
				break
			}
		}
		nextIndex := 0
		if step == "previous" {
			if currentIndex < 0 {
				nextIndex = len(page.HolidayOptions) - 1
			} else {
				nextIndex = (currentIndex - 1 + len(page.HolidayOptions)) % len(page.HolidayOptions)
			}
		} else if currentIndex >= 0 {
			nextIndex = (currentIndex + 1) % len(page.HolidayOptions)
		}
		if len(page.HolidayOptions) > 0 {
			holiday := page.HolidayOptions[nextIndex]
			page.Holiday = &holiday
			page.BirthdayMessage = ""
			page.HolidayPreview = holiday.Key
			return
		}
	}
	if preview == "" || preview == "auto" {
		return
	}
	page.HolidayPreview = "auto"
	if preview == "none" {
		page.Holiday = nil
		page.BirthdayMessage = ""
		page.HolidayPreview = "none"
		return
	}
	for _, holiday := range page.HolidayOptions {
		if holiday.Key == preview {
			page.Holiday = &holiday
			page.BirthdayMessage = ""
			page.HolidayPreview = preview
			return
		}
	}
}

func (a *app) pageContext(ctx context.Context, now time.Time) Page {
	n := now.In(a.tz)
	days := weekStrip(n, a.tz)
	sample := []struct {
		Offset   int
		Clock    string
		Title    string
		Category string
	}{
		{0, "6:30 PM", "Family dinner", "family"},
		{1, "4:00 PM", "School activity", "school"},
		{2, "5:30 PM", "Music practice", "activities"},
		{4, "10:00 AM", "Weekend plans", "family"},
	}
	events := make([]Event, 0, len(sample))
	for _, x := range sample {
		d := n.AddDate(0, 0, x.Offset)
		label := d.Format("Jan 2")
		if x.Offset == 0 {
			label = "Today"
		} else if x.Offset == 1 {
			label = "Tomorrow"
		}
		clock, _ := time.ParseInLocation("3:04 PM", x.Clock, a.tz)
		start := time.Date(d.Year(), d.Month(), d.Day(), clock.Hour(), clock.Minute(), 0, 0, a.tz)
		end := start.Add(time.Hour)
		events = append(events, Event{Date: label, Weekday: d.Format("Mon"), Time: x.Clock, Start: start.Format(time.RFC3339), End: end.Format(time.RFC3339), Relative: relativeTime(start, n), Title: x.Title, Category: x.Category})
	}
	badge, note, message := "SCHOOL CALENDAR", "Dunlap CUSD 2026–27 · local iCal", ""
	schoolItems, schoolErr := parseICalendar(a.schoolCalendar, n, a.tz)
	if schoolErr != nil {
		message = "School calendar unavailable: " + schoolErr.Error()
	}
	if a.calendar == nil {
		events = nil
	}
	if a.calendar != nil {
		items, status, problem := a.calendar.snapshotContext(ctx, n)
		badge = "GOOGLE CALENDAR"
		note = status
		message = problem
		events = make([]Event, 0, len(items))
		for _, item := range items {
			d := item.start.In(a.tz)
			label := d.Format("Jan 2")
			if midnight(d, a.tz).Equal(midnight(n, a.tz)) {
				label = "Today"
			} else if midnight(d, a.tz).Equal(midnight(n, a.tz).AddDate(0, 0, 1)) {
				label = "Tomorrow"
			}
			clock := d.Format("3:04 PM")
			if item.allDay {
				clock = "All day"
			} else if item.end.Sub(item.start) > time.Hour {
				clock = clock + " – " + item.end.In(a.tz).Format("3:04 PM")
			}
			events = append(events, Event{Date: label, Weekday: d.Format("Mon"), Time: clock, Start: item.start.Format(time.RFC3339), End: item.end.Format(time.RFC3339), Relative: relativeTime(item.start, n), AllDay: item.allDay, SpanDays: allDayDays(item.start, item.end, a.tz), Title: item.title, Category: "family", ReviewKey: travelDecisionKey(item)})
		}
		if len(events) == 0 && message == "" {
			message = "No upcoming events this week."
		}
	}
	if a.calendar != nil {
		badge = "SCHOOL + GOOGLE CALENDAR"
	}
	if a.devMode {
		start := n.Add(75 * time.Minute).Truncate(time.Minute)
		events = append(events, Event{Date: "Today", Weekday: start.Format("Mon"), Time: start.Format("3:04 PM"), Start: start.Format(time.RFC3339), End: start.Add(time.Hour).Format(time.RFC3339), Relative: relativeTime(start, n), Title: "Demo outing", Category: "family"})
	}
	travelReview := make([]Event, 0)
	for i := range events {
		event := &events[i]
		addTravelEstimate(event, a.travelRules, n, a.tz)
		if event.ReviewKey == "" {
			continue
		}
		if decision, ok := a.travelReviews.get(event.ReviewKey); ok {
			switch decision.State {
			case travelDecisionNeeded:
				setTravelDuration(event, decision.Minutes, decision.Location, n, a.tz)
			case travelDecisionNone:
				event.TravelMinutes = 0
				event.LeaveAt = ""
				event.LeaveCountdown = ""
				event.LeaveLabel = ""
				event.TravelLabel = "No travel needed"
				event.TravelDecision = travelDecisionNone
			case travelDecisionPending:
				event.TravelMinutes = 0
				event.LeaveAt = ""
				event.LeaveCountdown = ""
				event.LeaveLabel = ""
				event.TravelLabel = ""
				event.LeaveForPickup = false
				event.TravelDecision = travelDecisionPending
			}
		} else if event.TravelMinutes > 0 {
			event.TravelDecision = travelDecisionNeeded
		} else {
			event.TravelDecision = travelDecisionPending
		}
		end, endErr := time.Parse(time.RFC3339, event.End)
		if event.TravelDecision == travelDecisionPending && endErr == nil && end.After(n) {
			travelReview = append(travelReview, *event)
		}
	}
	// Order family events by their actual start time before selecting the
	// featured event or rendering the list.
	upcoming := events[:0]
	for _, event := range events {
		end, err := time.Parse(time.RFC3339, event.End)
		if err == nil && end.After(n) {
			upcoming = append(upcoming, event)
		}
	}
	events = upcoming
	sort.SliceStable(events, func(i, j int) bool {
		startI, errI := time.Parse(time.RFC3339, events[i].Start)
		startJ, errJ := time.Parse(time.RFC3339, events[j].Start)
		if errI != nil || errJ != nil {
			return errI == nil && errJ != nil
		}
		return startI.Before(startJ)
	})
	tomorrowDate := n.AddDate(0, 0, 1)
	tomorrowEvents := make([]TomorrowEvent, 0)
	for _, event := range events {
		start, startErr := time.Parse(time.RFC3339, event.Start)
		end, endErr := time.Parse(time.RFC3339, event.End)
		if startErr != nil || endErr != nil || !start.Before(midnight(tomorrowDate, a.tz).AddDate(0, 0, 1)) || !end.After(midnight(tomorrowDate, a.tz)) {
			continue
		}
		tomorrowEvents = append(tomorrowEvents, TomorrowEvent{Title: event.Title, Time: event.Time, AllDay: event.AllDay})
	}
	tomorrowEventsMore := 0
	if len(tomorrowEvents) > 4 {
		tomorrowEventsMore = len(tomorrowEvents) - 4
		tomorrowEvents = tomorrowEvents[:4]
	}
	wv := a.weather.snapshotContext(ctx, n)
	schoolCards := schoolDayCards(schoolItems, wv, n, a.tz)
	var nextUp *Event
	if len(schoolCards) > 0 {
		nextUp, events = nextEventExcluding(events, n, isSchoolRoutineEvent)
	} else {
		nextUp, events = nextEvent(events, n)
	}
	tasks := a.store.list()
	count := 0
	for _, t := range tasks {
		if !t.Done {
			count++
		}
	}
	addEventWeather(nextUp, wv, n, a.tz)
	weatherKind := "unknown"
	if len(wv.Slots) > 0 {
		weatherKind = wv.Slots[0].Icon
	}
	return Page{WeatherKind: weatherKind, BirthdayMessage: birthdayMessage(n, a.tz), Holiday: federalHolidayForDate(n, a.tz), Hour24: n.Hour(), Today: n.Format("Mon, Jan 2"), Tomorrow: tomorrowDate.Format("Mon, Jan 2"), TomorrowEvents: tomorrowEvents, TomorrowEventsMore: tomorrowEventsMore, TomorrowWeather: weatherForTomorrow(wv, tomorrowDate, a.tz), Clock: n.Format("3:04"), Period: n.Format("PM"), Days: days, Events: events, TravelReview: travelReview, NextUp: nextUp, SchoolCards: schoolCards, SchoolAfternoon: n.Hour() >= 11, Tasks: tasks, Count: count, CSRF: a.csrf, CalendarBadge: badge, CalendarNote: note, CalendarMessage: message, Weather: wv}
}

func schoolDayCards(items []calendarItem, weather weatherView, now time.Time, loc *time.Location) []SchoolCard {
	var aylaArrive, aylaLeave, wyattBus, wyattHome *calendarItem
	for i := range items {
		x := &items[i]
		if !midnight(x.start.In(loc), loc).Equal(midnight(now, loc)) {
			continue
		}
		t := strings.ToLower(x.title)
		switch {
		case strings.Contains(t, "ayla") && strings.Contains(t, "arrive at school"):
			aylaArrive = x
		case strings.Contains(t, "ayla") && strings.Contains(t, "leave school"):
			aylaLeave = x
		case strings.Contains(t, "wyatt") && strings.Contains(t, "bus ride to school"):
			wyattBus = x
		case strings.Contains(t, "wyatt") && strings.Contains(t, "bus ride home"):
			wyattHome = x
		}
	}
	if aylaArrive == nil || aylaLeave == nil || wyattBus == nil || wyattHome == nil {
		return nil
	}
	chance := func(at time.Time) bool {
		for _, slot := range weather.Forecast {
			if d := slot.At.Sub(at); d >= -90*time.Minute && d <= 90*time.Minute && (slot.PopValue > 0 || slot.RainValue > 0 || strings.Contains(strings.ToLower(slot.Condition), "rain")) {
				return true
			}
		}
		return false
	}
	remaining := func(t time.Time) string { return formatLeaveCountdown(t.Sub(now)) }
	leaveAyla := aylaArrive.start
	// Wyatt leaves for the 7:30 bus at 7:30; the bus event is the leave target.
	leaveWyatt := wyattBus.start
	pickup := aylaLeave.start.Add(-25 * time.Minute)
	rain := chance(aylaLeave.start)
	rainNote := ""
	if rain {
		rainNote = "Rain is possible during Ayla’s walk home; plan to pick her up."
	}
	wear := "Light layers"
	if len(weather.Forecast) > 0 {
		var nearest *weatherSlot
		var best time.Duration
		for i := range weather.Forecast {
			d := weather.Forecast[i].At.Sub(leaveAyla)
			if d < 0 {
				d = -d
			}
			if nearest == nil || d < best {
				nearest = &weather.Forecast[i]
				best = d
			}
		}
		if nearest != nil {
			wear = nearest.Wear
			if nearest.RainValue > 0 || nearest.PopValue >= .2 {
				wear += " · rain jacket"
			}
			for _, s := range weather.Forecast {
				if s.At.After(leaveAyla) && s.At.Before(aylaLeave.start) && s.FeelsValue+10 < nearest.FeelsValue {
					wear += " · bring a coat for the colder afternoon"
					break
				}
			}
		}
	}
	alertAt := pickup.Add(-2 * time.Hour)
	alert := rain
	cards := []SchoolCard{
		{Name: "Ayla", LeaveAt: leaveAyla.Format(time.RFC3339), LateAt: aylaArrive.end.Format(time.RFC3339), HomeAt: aylaLeave.end.Format(time.RFC3339), LeaveClock: leaveAyla.In(loc).Format("3:04 PM"), HomeClock: aylaLeave.end.In(loc).Format("3:04 PM"), LeaveCountdown: remaining(leaveAyla), LateCountdown: remaining(aylaArrive.end), HomeCountdown: remaining(aylaLeave.end), Wear: wear, RainNote: rainNote, PickupAlert: alert, PickupAlertAt: alertAt.Format(time.RFC3339), PickupAt: pickup.Format(time.RFC3339), PickupCountdown: remaining(pickup)},
		{Name: "Wyatt", LeaveAt: leaveWyatt.Format(time.RFC3339), LateAt: wyattBus.end.Format(time.RFC3339), HomeAt: wyattHome.end.Format(time.RFC3339), LeaveClock: leaveWyatt.In(loc).Format("3:04 PM"), HomeClock: wyattHome.end.In(loc).Format("3:04 PM"), LeaveCountdown: remaining(leaveWyatt), LateCountdown: remaining(wyattBus.end), HomeCountdown: remaining(wyattHome.end), Wear: wear},
	}
	// Keep the routine cards useful on an unattended dashboard: show them from
	// one hour before the relevant leave or arrival through 15 minutes after.
	target := func(card SchoolCard) time.Time {
		if now.In(loc).Hour() >= 11 {
			t, _ := time.Parse(time.RFC3339, card.HomeAt)
			return t
		}
		t, _ := time.Parse(time.RFC3339, card.LeaveAt)
		return t
	}
	active := cards[:0]
	for _, card := range cards {
		t := target(card)
		if !now.Before(t.Add(-time.Hour)) && !now.After(t.Add(15*time.Minute)) {
			active = append(active, card)
		}
	}
	if len(active) == 0 {
		return nil
	}
	return active
}

// relativeTime gives calendar items a compact label that fits beside their time.
func relativeTime(start, now time.Time) string {
	delta := start.Sub(now).Seconds()
	if math.Abs(delta) < 1 {
		return "now"
	}
	future := delta > 0
	seconds := math.Abs(delta)
	unit, size := "s", 1.0
	switch {
	case seconds >= 365.25*24*60*60:
		unit, size = "y", 365.25*24*60*60
	case seconds >= 30.44*24*60*60:
		unit, size = "mo", 30.44*24*60*60
	case seconds >= 7*24*60*60:
		unit, size = "w", 7*24*60*60
	case seconds >= 24*60*60:
		unit, size = "d", 24*60*60
	case seconds >= 60*60:
		unit, size = "h", 60*60
	case seconds >= 60:
		unit, size = "m", 60
	}
	count := int(math.Round(seconds / size))
	if count < 1 {
		count = 1
	}
	if future {
		return fmt.Sprintf("in %d%s", count, unit)
	}
	return fmt.Sprintf("%d%s ago", count, unit)
}

// allDayDays counts calendar dates covered by an all-day event. iCalendar's
// DTEND is exclusive, so a July 1 through July 3 event covers two days.
func allDayDays(start, end time.Time, loc *time.Location) int {
	startDay := midnight(start, loc)
	endDay := midnight(end, loc)
	days := 0
	for day := startDay; day.Before(endDay) && days < 366; day = day.AddDate(0, 0, 1) {
		days++
	}
	return days
}

func nextEvent(events []Event, now time.Time) (*Event, []Event) {
	return nextEventExcluding(events, now, nil)
}

func isSchoolRoutineEvent(event Event) bool {
	title := strings.ToLower(event.Title)
	for _, phrase := range []string{"arrive at school", "leave school", "bus ride to school", "bus ride home"} {
		if strings.Contains(title, phrase) {
			return true
		}
	}
	return false
}

func nextEventExcluding(events []Event, now time.Time, excluded func(Event) bool) (*Event, []Event) {
	const nextUpWindow = 3 * time.Hour
	for i, event := range events {
		if excluded != nil && excluded(event) {
			continue
		}
		if event.TravelMinutes == 0 {
			continue
		}
		start, startErr := time.Parse(time.RFC3339, event.Start)
		end, endErr := time.Parse(time.RFC3339, event.End)
		if startErr != nil || endErr != nil || start.After(now) || !end.After(now) {
			continue
		}
		event.Status = "IN PROGRESS"
		event.Countdown = "NOW"
		return &event, append(events[:i], events[i+1:]...)
	}
	for i, event := range events {
		if excluded != nil && excluded(event) {
			continue
		}
		start, startErr := time.Parse(time.RFC3339, event.Start)
		end, endErr := time.Parse(time.RFC3339, event.End)
		if startErr != nil || endErr != nil || !start.After(now) || start.After(now.Add(nextUpWindow)) || !end.After(now) {
			continue
		}
		event.Status = "NEXT UP"
		if event.AllDay {
			event.Countdown = event.Date
		} else {
			event.Countdown = relativeTime(start, now)
		}
		return &event, append(events[:i], events[i+1:]...)
	}
	return nil, events
}

func (a *app) renderPage(w http.ResponseWriter, r *http.Request, kiosk bool) {
	securityHeaders(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	now := a.now()
	pg := a.pageContext(r.Context(), now)
	pg.KioskMode = kiosk
	pg.DevMode = a.devMode
	a.holidayPreview(r, &pg, kiosk, now)
	pg.CanManageTravel = !kiosk && a.human(r, "family-hq:manage")
	pg.CanManage = !kiosk && a.human(r, "family-hq:manage")
	a.frigateMu.Lock()
	if a.normalizeLowPowerModeLocked() {
		_ = a.saveAnnouncementLocked(a.announcement)
	}
	pg.Announcement = a.announcement
	pg.ViewPanel = a.viewPanel
	pg.LiveCamera = a.liveCamera
	pg.CameraIndex = a.cameraIndex
	pg.LowPowerMode = a.lowPowerMode
	pg.LowPowerModeUntil = a.lowPowerExpiresAt()
	pg.LowPowerUntilLabel = a.lowPowerUntilLabel()
	a.frigateMu.Unlock()
	if kiosk {
		pg.TaskAction = "/kiosk/tasks"
	} else {
		pg.TaskAction = "/tasks"
	}
	if err := a.tmpl.Execute(w, pg); err != nil {
		log.Printf("render: %v", err)
	}
}

func (a *app) receiveFrigateEvent(w http.ResponseWriter, r *http.Request) {
	if a.frigateToken == "" {
		http.Error(w, "Frigate event integration is not configured", http.StatusServiceUnavailable)
		return
	}
	provided := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if subtle.ConstantTimeCompare([]byte(provided), []byte(a.frigateToken)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 6<<20)
	var event frigateEvent
	if err := json.NewDecoder(r.Body).Decode(&event); err != nil || event.ID == "" {
		http.Error(w, "invalid Frigate event", http.StatusBadRequest)
		return
	}
	if event.Kind == "" {
		event.Kind = "person"
	}
	if event.Kind == "person" {
		if event.Label != "person" || event.Camera == "" {
			http.Error(w, "invalid person event", http.StatusBadRequest)
			return
		}
	} else if event.Kind == "temperature" || event.Kind == "water" {
		if event.Sensor == "" || event.Severity == "" {
			http.Error(w, "invalid sensor event", http.StatusBadRequest)
			return
		}
	} else {
		http.Error(w, "unsupported event kind", http.StatusBadRequest)
		return
	}
	receivedAt := a.now()
	if event.Kind == "person" {
		event.ExpiresAt = receivedAt.Add(personAlertLifetime).Format(time.RFC3339Nano)
	}
	a.frigateMu.Lock()
	if event.Kind == "person" {
		a.lastPersonEvent = event
		a.lastPersonAt = receivedAt
	}
	if a.frigateActive == nil {
		a.frigateActive = make(map[string]frigateEvent)
	}
	if event.Kind != "person" {
		key := event.Kind + ":" + event.Sensor
		if event.Active {
			a.frigateActive[key] = event
		} else {
			delete(a.frigateActive, key)
		}
	}
	for client := range a.frigateClients {
		select {
		case client <- event:
		default:
		}
	}
	a.frigateMu.Unlock()
	w.WriteHeader(http.StatusAccepted)
}

func (a *app) receiveRemoteControl(w http.ResponseWriter, r *http.Request) {
	controlToken := a.controlToken
	if controlToken == "" {
		controlToken = a.frigateToken
	}
	if controlToken == "" {
		http.Error(w, "Dashboard control integration is not configured", http.StatusServiceUnavailable)
		return
	}
	provided := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if subtle.ConstantTimeCompare([]byte(provided), []byte(controlToken)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<10)
	var command struct {
		Action             string `json:"action"`
		CommandID          string `json:"command_id"`
		BridgeReceivedAtMS int64  `json:"bridge_received_at_ms"`
	}
	if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
		http.Error(w, "invalid dashboard command", http.StatusBadRequest)
		return
	}
	command.Action = strings.ToLower(strings.TrimSpace(command.Action))
	if command.Action != "single" && command.Action != "double" && command.Action != "long" {
		http.Error(w, "unsupported dashboard command", http.StatusBadRequest)
		return
	}
	command.CommandID = strings.TrimSpace(command.CommandID)
	if len(command.CommandID) > 64 {
		http.Error(w, "invalid dashboard command id", http.StatusBadRequest)
		return
	}
	if command.CommandID == "" {
		command.CommandID = newID()
	}
	if command.Action == "single" {
		a.frigateMu.Lock()
		announcement := a.announcement
		a.frigateMu.Unlock()
		if announcement != "" {
			if err := a.updateAnnouncement(""); err != nil {
				http.Error(w, "could not clear announcement", http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusAccepted)
			return
		}
	}
	receivedAt := time.Now()
	trace.SpanFromContext(r.Context()).SetAttributes(
		attribute.String("button.command_id", command.CommandID),
		attribute.String("button.action", command.Action),
	)
	event := frigateEvent{
		ID:                 "remote-control-" + command.CommandID,
		CommandID:          command.CommandID,
		BridgeReceivedAtMS: command.BridgeReceivedAtMS,
		ServerReceivedAtMS: receivedAt.UnixMilli(),
		Kind:               "remote-control",
		Action:             command.Action,
	}
	clients, enqueued := 0, 0
	a.frigateMu.Lock()
	previousPanel, previousLive, previousCamera := a.viewPanel, a.liveCamera, a.cameraIndex
	switch command.Action {
	case "single":
		if a.liveCamera {
			a.cameraIndex = (a.cameraIndex + 1) % 10000
			event.Action = "live-open"
			event.CameraIndex = a.cameraIndex
			event.Panel = a.viewPanel
		} else {
			panels := []string{"weather", "tasks", "cameras"}
			index := 0
			for i, panel := range panels {
				if panel == a.viewPanel {
					index = i
					break
				}
			}
			a.viewPanel = panels[(index+1)%len(panels)]
			event.Panel = a.viewPanel
		}
	case "double":
		a.liveCamera = !a.liveCamera
		if a.liveCamera {
			event.Action = "live-open"
			event.CameraIndex = a.cameraIndex
			event.Panel = a.viewPanel
		} else {
			event.Action = "live-close"
			event.Panel = a.viewPanel
		}
	}
	if (command.Action == "single" || command.Action == "double") && a.saveAnnouncementLocked(a.announcement) != nil {
		a.viewPanel, a.liveCamera, a.cameraIndex = previousPanel, previousLive, previousCamera
		a.frigateMu.Unlock()
		http.Error(w, "could not save kiosk display state", http.StatusInternalServerError)
		return
	}
	for client := range a.frigateClients {
		clients++
		select {
		case client <- event:
			enqueued++
		default:
		}
	}
	a.frigateMu.Unlock()
	trace.SpanFromContext(r.Context()).SetAttributes(
		attribute.Int("button.stream_clients", clients),
		attribute.Int("button.enqueued_clients", enqueued),
		attribute.Int64("button.handler_duration_ms", time.Since(receivedAt).Milliseconds()),
	)
	w.WriteHeader(http.StatusAccepted)
}

func (a *app) setAnnouncement(w http.ResponseWriter, r *http.Request) {
	if !a.sameOrigin(r) {
		http.Error(w, "invalid request origin", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		http.Error(w, "form required", http.StatusUnsupportedMediaType)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.PostForm.Get("csrf")), []byte(a.csrf)) != 1 {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	message := strings.TrimSpace(r.PostForm.Get("message"))
	if utf8.RuneCountInString(message) > 500 || strings.ContainsRune(message, '\x00') {
		http.Error(w, "announcement must be 500 characters or fewer", http.StatusBadRequest)
		return
	}
	if err := a.updateAnnouncement(message); err != nil {
		http.Error(w, "could not save announcement", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"active":%t}`, message != "")
}

func (a *app) setKioskDisplay(w http.ResponseWriter, r *http.Request) {
	if !a.human(r, "family-hq:manage") && !a.frame(r) {
		http.Error(w, "Family HQ management access required", http.StatusForbidden)
		return
	}
	if !a.sameOrigin(r) {
		http.Error(w, "invalid request origin", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		http.Error(w, "form required", http.StatusUnsupportedMediaType)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.PostForm.Get("csrf")), []byte(a.csrf)) != 1 {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	action := strings.TrimSpace(r.PostForm.Get("action"))
	switch action {
	case "panel-weather", "panel-tasks", "panel-cameras", "panel-next", "panel-previous", "live-open", "live-next", "live-close", "low-power-on", "low-power-off", "low-power-auto":
	default:
		http.Error(w, "unsupported kiosk display action", http.StatusBadRequest)
		return
	}
	commandID, connectedKiosks, err := a.updateKioskDisplay(action)
	span := trace.SpanFromContext(r.Context())
	span.SetAttributes(
		attribute.String("kiosk.command.id", commandID),
		attribute.String("kiosk.command.action", action),
		attribute.Int("kiosk.connected_streams", connectedKiosks),
		attribute.Int("kiosk.commands_queued", connectedKiosks),
	)
	if err != nil {
		span.SetStatus(codes.Error, "could not save kiosk display state")
		http.Error(w, "could not save kiosk display state", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	a.frigateMu.Lock()
	if a.normalizeLowPowerModeLocked() {
		_ = a.saveAnnouncementLocked(a.announcement)
	}
	powerMode := a.lowPowerMode
	powerModeExpiresAt := a.lowPowerExpiresAt()
	a.frigateMu.Unlock()
	_ = json.NewEncoder(w).Encode(struct {
		OK                 bool   `json:"ok"`
		CommandID          string `json:"command_id"`
		ConnectedKiosks    int    `json:"connected_kiosks"`
		PowerMode          string `json:"power_mode"`
		PowerModeExpiresAt string `json:"power_mode_expires_at,omitempty"`
	}{OK: true, CommandID: commandID, ConnectedKiosks: connectedKiosks, PowerMode: powerMode, PowerModeExpiresAt: powerModeExpiresAt})
}

func (a *app) publishDashboardRefresh() {
	event := frigateEvent{ID: "dashboard-refresh", Kind: "dashboard-refresh"}
	a.frigateMu.Lock()
	for client := range a.frigateClients {
		select {
		case client <- event:
		default:
		}
	}
	a.frigateMu.Unlock()
}

func (a *app) requestSensorReadings(ctx context.Context) ([]byte, error) {
	backendURL := strings.TrimRight(strings.TrimSpace(os.Getenv("SENSOR_BACKEND_URL")), "/")
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, backendURL, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+a.frigateToken)
	response, err := (&http.Client{Timeout: 4 * time.Second}).Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("sensor service returned HTTP %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if len(data) > 1<<20 {
		return nil, errors.New("sensor response exceeds 1 MiB")
	}
	return data, err
}

func (a *app) essentialsSensors(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(os.Getenv("SENSOR_BACKEND_URL")) == "" || a.frigateToken == "" {
		http.Error(w, "sensor service is not configured", http.StatusServiceUnavailable)
		return
	}
	data, err := a.requestSensorReadings(r.Context())
	if err != nil {
		http.Error(w, "sensor service is unavailable", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	_, _ = w.Write(data)
}

func (a *app) displaySensorReadings(ctx context.Context) []string {
	if strings.TrimSpace(os.Getenv("SENSOR_BACKEND_URL")) == "" || a.frigateToken == "" {
		return nil
	}
	a.sensorStatusMu.Lock()
	defer a.sensorStatusMu.Unlock()
	if time.Since(a.sensorStatusAt) < 30*time.Second {
		return a.sensorStatus
	}
	a.sensorStatusAt = time.Now()
	a.sensorStatus = nil
	data, err := a.requestSensorReadings(ctx)
	if err != nil {
		return nil
	}
	var payload struct {
		Readings []struct {
			Kind         string   `json:"kind"`
			TemperatureF *float64 `json:"temperature_f"`
			Detected     *bool    `json:"detected"`
			Online       *bool    `json:"online"`
			Stale        bool     `json:"stale"`
		} `json:"readings"`
	}
	if json.Unmarshal(data, &payload) != nil {
		return nil
	}
	values := []string{"Freezer · Unknown", "Basement · Unknown"}
	for _, reading := range payload.Readings {
		value := "Unknown"
		switch {
		case reading.Stale:
			value = "Stale"
		case reading.Online != nil && !*reading.Online:
			value = "Offline"
		case reading.Kind == "temperature" && reading.TemperatureF != nil:
			value = fmt.Sprintf("%.1f°F", *reading.TemperatureF)
		case reading.Kind == "water" && reading.Detected != nil:
			value = "Dry"
			if *reading.Detected {
				value = "Wet"
			}
		}
		switch reading.Kind {
		case "temperature":
			values[0] = "Freezer · " + value
		case "water":
			values[1] = "Basement · " + value
		}
	}
	a.sensorStatus = values
	return values
}

func (a *app) frigateRequest(r *http.Request, endpoint string) (*http.Response, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(os.Getenv("FRIGATE_BASE_URL")), "/")
	if baseURL == "" {
		return nil, errors.New("Frigate is not configured")
	}
	request, err := http.NewRequestWithContext(r.Context(), http.MethodGet, baseURL+endpoint, nil)
	if err != nil {
		return nil, err
	}
	return tracedRequest(r.Context(), "frigate.request", &http.Client{Timeout: 8 * time.Second}, request)
}

// Stream mappings and enabled cameras change with Frigate configuration.
func (a *app) configuredFrigateCameras(r *http.Request) (map[string]frigateCamera, error) {
	a.frigateCameraMu.Lock()
	defer a.frigateCameraMu.Unlock()
	now := time.Now()
	if a.frigateCameras != nil && now.Sub(a.frigateCameraAt) < time.Minute {
		return a.frigateCameras, nil
	}
	response, err := a.frigateRequest(r, "/api/config")
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Frigate config returned HTTP %d", response.StatusCode)
	}
	var config struct {
		Cameras map[string]frigateCamera `json:"cameras"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 2<<20)).Decode(&config); err != nil {
		return nil, err
	}
	if config.Cameras == nil {
		return nil, errors.New("Frigate config has no camera list")
	}
	for name, camera := range config.Cameras {
		if name == "" || strings.ContainsAny(name, "/\\") || (camera.Enabled != nil && !*camera.Enabled) {
			delete(config.Cameras, name)
		}
	}
	a.frigateCameras = config.Cameras
	a.frigateCameraAt = time.Now()
	return config.Cameras, nil
}

func (a *app) essentialsCameras(w http.ResponseWriter, r *http.Request) {
	config, err := a.configuredFrigateCameras(r)
	if err != nil {
		http.Error(w, "Frigate camera list is unavailable", http.StatusBadGateway)
		return
	}
	cameras := make([]string, 0, len(config))
	for camera := range config {
		cameras = append(cameras, camera)
	}
	sort.Strings(cameras)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	_ = json.NewEncoder(w).Encode(map[string][]string{"cameras": cameras})
}

func configuredLiveStream(camera string, streams map[string]string) string {
	for label, source := range streams {
		if strings.EqualFold(label, "main stream") && source != "" {
			return source
		}
	}
	for _, preferred := range []string{camera + "_main", camera} {
		for _, source := range streams {
			if source == preferred {
				return source
			}
		}
	}
	labels := make([]string, 0, len(streams))
	for label, source := range streams {
		if source != "" {
			labels = append(labels, label)
		}
	}
	sort.Strings(labels)
	if len(labels) > 0 {
		return streams[labels[0]]
	}
	return ""
}

func (a *app) essentialsCameraSnapshot(w http.ResponseWriter, r *http.Request) {
	camera := r.PathValue("camera")
	if camera == "" {
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		offset := 0
		if len(parts) == 6 && parts[0] == "kiosk" {
			offset = 1
		}
		if len(parts) == offset+5 && parts[offset] == "api" && parts[offset+1] == "essentials" && parts[offset+2] == "cameras" && parts[offset+4] == "snapshot" {
			camera, _ = url.PathUnescape(parts[offset+3])
		}
	}
	if camera == "" || strings.ContainsAny(camera, "/\\") {
		http.Error(w, "invalid camera", http.StatusBadRequest)
		return
	}
	endpoint := "/api/" + url.PathEscape(camera) + "/latest.jpg"
	query := url.Values{}
	if height, err := strconv.Atoi(r.URL.Query().Get("height")); err == nil && height > 0 {
		if height < 120 {
			height = 120
		} else if height > 1080 {
			height = 1080
		}
		query.Set("height", strconv.Itoa(height))
		quality := 70
		if requested, err := strconv.Atoi(r.URL.Query().Get("quality")); err == nil {
			quality = requested
		}
		if quality < 40 {
			quality = 40
		} else if quality > 90 {
			quality = 90
		}
		query.Set("quality", strconv.Itoa(quality))
	}
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	response, err := a.frigateRequest(r, endpoint)
	if err != nil {
		http.Error(w, "camera snapshot is unavailable", http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		http.Error(w, "camera snapshot is unavailable", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, no-store, no-cache, must-revalidate, max-age=0")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	bytesCopied, copyErr := io.Copy(w, io.LimitReader(response.Body, 8<<20))
	if span := trace.SpanFromContext(r.Context()); span.IsRecording() {
		span.SetAttributes(attribute.Int64("camera.snapshot.response_bytes", bytesCopied))
	}
	if copyErr != nil {
		log.Printf("copy Frigate snapshot camera=%s: %v", camera, copyErr)
	}
}

func (a *app) essentialsCameraLive(w http.ResponseWriter, r *http.Request) {
	if !websocketOriginAllowed(r) {
		http.Error(w, "websocket origin is not allowed", http.StatusForbidden)
		return
	}
	camera := r.PathValue("camera")
	if camera == "" {
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		offset := 0
		if len(parts) == 6 && parts[0] == "kiosk" {
			offset = 1
		}
		if len(parts) == offset+5 && parts[offset] == "api" && parts[offset+1] == "essentials" && parts[offset+2] == "cameras" && parts[offset+4] == "live" {
			camera, _ = url.PathUnescape(parts[offset+3])
		}
	}
	if camera == "" || strings.ContainsAny(camera, "/\\") {
		http.Error(w, "invalid camera", http.StatusBadRequest)
		return
	}
	config, err := a.configuredFrigateCameras(r)
	if err != nil {
		http.Error(w, "Frigate camera list is unavailable", http.StatusBadGateway)
		return
	}
	cameraConfig, ok := config[camera]
	if !ok {
		http.Error(w, "camera is not configured", http.StatusNotFound)
		return
	}
	stream := configuredLiveStream(camera, cameraConfig.Live.Streams)
	if stream == "" {
		response, err := a.frigateRequest(r, "/api/go2rtc/streams")
		if err != nil {
			http.Error(w, "camera stream is unavailable", http.StatusBadGateway)
			return
		}
		defer response.Body.Close()
		var streams map[string]json.RawMessage
		if response.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(response.Body, 2<<20)).Decode(&streams) != nil {
			http.Error(w, "camera streams are unavailable", http.StatusBadGateway)
			return
		}
		stream = camera
		if _, ok := streams[stream]; !ok {
			stream += "_main"
		}
		if _, ok := streams[stream]; !ok {
			http.Error(w, "camera live stream is not configured", http.StatusNotFound)
			return
		}
	}

	baseURL := strings.TrimRight(strings.TrimSpace(os.Getenv("FRIGATE_BASE_URL")), "/")
	upstreamURL, err := url.Parse(baseURL)
	if err != nil || (upstreamURL.Scheme != "http" && upstreamURL.Scheme != "https") {
		http.Error(w, "Frigate is not configured", http.StatusServiceUnavailable)
		return
	}
	if upstreamURL.Scheme == "https" {
		upstreamURL.Scheme = "wss"
	} else {
		upstreamURL.Scheme = "ws"
	}
	upstreamURL.Path = strings.TrimRight(upstreamURL.Path, "/") + "/live/mse/api/ws"
	upstreamURL.RawQuery = url.Values{"src": []string{stream}}.Encode()
	upstreamHeader := http.Header{"Origin": []string{strings.TrimRight(strings.TrimSpace(os.Getenv("FRIGATE_BASE_URL")), "/")}}
	upstream, _, err := (&websocket.Dialer{HandshakeTimeout: 8 * time.Second}).DialContext(r.Context(), upstreamURL.String(), upstreamHeader)
	if err != nil {
		http.Error(w, "camera stream is unavailable", http.StatusBadGateway)
		return
	}
	defer upstream.Close()

	downstream, err := (&websocket.Upgrader{
		ReadBufferSize:  4096,
		WriteBufferSize: 4096,
		CheckOrigin:     websocketOriginAllowed,
	}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer downstream.Close()
	downstream.SetReadLimit(1 << 20)
	upstream.SetReadLimit(16 << 20)
	done := make(chan struct{}, 2)
	pipe := func(dst, src *websocket.Conn) {
		for {
			messageType, message, err := src.ReadMessage()
			if err != nil {
				break
			}
			if err := dst.WriteMessage(messageType, message); err != nil {
				break
			}
		}
		done <- struct{}{}
	}
	go pipe(upstream, downstream)
	go pipe(downstream, upstream)
	<-done
}

func websocketOriginAllowed(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	parsed, err := url.Parse(origin)
	return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && strings.EqualFold(parsed.Host, r.Host)
}

func (a *app) streamFrigateEvents(w http.ResponseWriter, r *http.Request) {
	if !a.human(r, "family-hq:read") && !a.frame(r) {
		http.Error(w, "Family HQ access is required", http.StatusForbidden)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unavailable", http.StatusInternalServerError)
		return
	}
	if err := http.NewResponseController(w).SetWriteDeadline(time.Time{}); err != nil {
		http.Error(w, "streaming deadline cannot be cleared", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	client := make(chan frigateEvent, 16)
	a.frigateMu.Lock()
	if a.normalizeLowPowerModeLocked() {
		_ = a.saveAnnouncementLocked(a.announcement)
	}
	powerMode, powerModeExpiresAt := a.lowPowerMode, a.lowPowerExpiresAt()
	a.frigateClients[client] = struct{}{}
	select {
	case client <- frigateEvent{ID: "dashboard-refresh", Kind: "dashboard-refresh"}:
	default:
	}
	if a.announcement != "" {
		select {
		case client <- frigateEvent{ID: "announcement-current", Kind: "announcement", Message: a.announcement, Active: true}:
		default:
		}
	}
	if a.liveCamera {
		select {
		case client <- frigateEvent{ID: "display-current", Kind: "remote-control", Action: "live-open", CameraIndex: a.cameraIndex, Panel: a.viewPanel, PowerMode: powerMode, PowerModeExpiresAt: powerModeExpiresAt}:
		default:
		}
	} else {
		select {
		case client <- frigateEvent{ID: "display-current", Kind: "remote-control", Action: "panel-set", Panel: a.viewPanel, PowerMode: powerMode, PowerModeExpiresAt: powerModeExpiresAt}:
		default:
		}
	}
	for _, event := range a.frigateActive {
		select {
		case client <- event:
		default:
		}
	}
	if recentPersonEvent(a.lastPersonAt, a.now()) {
		select {
		case client <- a.lastPersonEvent:
		default:
		}
	}
	a.frigateMu.Unlock()
	defer func() {
		a.frigateMu.Lock()
		delete(a.frigateClients, client)
		a.frigateMu.Unlock()
	}()
	keepalive := time.NewTicker(20 * time.Second)
	defer keepalive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepalive.C:
			_, _ = io.WriteString(w, ": keepalive\n\n")
			flusher.Flush()
		case event := <-client:
			payload, err := json.Marshal(event)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "event: frigate\ndata: %s\n\n", payload)
			flusher.Flush()
		}
	}
}

func recentPersonEvent(receivedAt, now time.Time) bool {
	return !receivedAt.IsZero() && !now.Before(receivedAt) && now.Sub(receivedAt) <= personAlertLifetime
}

type displayStatus struct {
	Sensor bool        `json:"sensor"`
	Leave  int64       `json:"leave"`
	Rail   displayRail `json:"rail"`
}

type displayRail struct {
	Sensors      []string       `json:"sensors"`
	DoorUntil    int64          `json:"doorUntil"`
	Announcement string         `json:"announcement"`
	Temp         string         `json:"temp,omitempty"`
	Condition    string         `json:"condition,omitempty"`
	Wear         string         `json:"wear,omitempty"`
	Events       []sidebarEvent `json:"events,omitempty"`
	Readings     []string       `json:"readings,omitempty"`
}

type sidebarEvent struct {
	Title string `json:"title"`
	Time  string `json:"time"`
}

func (a *app) displayAlerts(now time.Time) displayRail {
	a.frigateMu.Lock()
	sensors := make([]string, 0, len(a.frigateActive))
	for _, event := range a.frigateActive {
		label := strings.TrimSpace(event.Sensor)
		if label == "" {
			label = "Sensor"
		}
		switch event.Kind {
		case "water":
			label += " · Water detected"
		case "temperature":
			label += " · Temperature out of range"
		}
		sensors = append(sensors, label)
	}
	var doorUntil int64
	if recentPersonEvent(a.lastPersonAt, now) {
		doorUntil = a.lastPersonAt.Add(personAlertLifetime).UnixMilli()
	}
	announcement := a.announcement
	a.frigateMu.Unlock()
	sort.Strings(sensors)
	return displayRail{Sensors: sensors, DoorUntil: doorUntil, Announcement: announcement}
}

func (a *app) buildDisplayStatus(ctx context.Context) displayStatus {
	now := a.now()
	page := a.pageContext(ctx, now)
	var leave time.Time
	addDeparture := func(raw string) {
		t, err := time.Parse(time.RFC3339, raw)
		if err == nil && t.After(now.Add(-time.Minute)) && t.Before(now.Add(20*time.Minute)) && (leave.IsZero() || t.Before(leave)) {
			leave = t
		}
	}
	if page.NextUp != nil {
		addDeparture(page.NextUp.LeaveAt)
	}
	for _, card := range page.SchoolCards {
		if !page.SchoolAfternoon {
			addDeparture(card.LeaveAt)
		}
		if card.PickupAlert {
			addDeparture(card.PickupAt)
		}
	}
	var leaveAt int64
	if !leave.IsZero() {
		leaveAt = leave.UnixMilli()
	}
	events := make([]sidebarEvent, 0, 12)
	for _, event := range page.Events {
		start, err := time.Parse(time.RFC3339, event.Start)
		end, endErr := time.Parse(time.RFC3339, event.End)
		date := now.In(a.tz).Format("2006-01-02")
		if err != nil || (start.In(a.tz).Format("2006-01-02") != date &&
			!(start.Before(now) && endErr == nil && end.After(now))) {
			continue
		}
		clock := event.Time
		if event.AllDay {
			clock = "All day"
		}
		title := []rune(event.Title)
		if len(title) > 160 {
			title = append(title[:159], '…')
		}
		events = append(events, sidebarEvent{Title: string(title), Time: clock})
		if len(events) == 12 {
			break
		}
	}
	rail := a.displayAlerts(now)
	rail.Temp, rail.Condition, rail.Wear = page.Weather.Current.Temp, page.Weather.Current.Condition, page.Weather.Current.Wear
	rail.Events = events
	rail.Readings = a.displaySensorReadings(ctx)
	return displayStatus{Sensor: len(rail.Sensors) > 0, Leave: leaveAt, Rail: rail}
}

// deckStatus retains the HTML feed used by installed Deck releases.
func (a *app) deckStatus(w http.ResponseWriter, r *http.Request) {
	securityHeaders(w)
	if !a.frame(r) {
		http.Error(w, "Pair Family HQ to receive display alerts", http.StatusForbidden)
		return
	}
	status := a.buildDisplayStatus(r.Context())
	encoded, _ := json.Marshal(status.Rail)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = fmt.Fprintf(w, `<!doctype html><html lang="en"><title>Family HQ display alerts</title><body data-deck-status="1" data-sensor="%t" data-leave-at="%d" data-rail="%s"></body></html>`,
		status.Sensor, status.Leave, template.HTMLEscapeString(string(encoded)))
}

func (a *app) displayStatusJSON(w http.ResponseWriter, r *http.Request) {
	securityHeaders(w)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(a.buildDisplayStatus(r.Context()))
}

func (a *app) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		a.publicHome(w, r)
	})
	mux.HandleFunc("GET /dashboard", a.requireHuman("family-hq:read", func(w http.ResponseWriter, r *http.Request) {
		a.renderPage(w, r, false)
	}))
	mux.HandleFunc("POST /api/frigate/events", a.receiveFrigateEvent)
	mux.HandleFunc("POST /api/remote-control", a.receiveRemoteControl)
	mux.HandleFunc("POST /api/announcement", a.requireHuman("family-hq:manage", a.setAnnouncement))
	mux.HandleFunc("POST /api/kiosk-control", a.setKioskDisplay)
	mux.HandleFunc("POST /kiosk/api/kiosk-control", a.setKioskDisplay)
	mux.HandleFunc("GET /api/frigate/events/stream", a.requireHuman("family-hq:read", a.streamFrigateEvents))
	mux.HandleFunc("GET /api/essentials/sensors", a.requireDashboardReader(a.essentialsSensors))
	mux.HandleFunc("GET /api/essentials/cameras", a.requireDashboardReader(a.essentialsCameras))
	mux.HandleFunc("GET /api/essentials/cameras/{camera}/snapshot", a.requireDashboardReader(a.essentialsCameraSnapshot))
	mux.HandleFunc("GET /api/essentials/cameras/{camera}/live", a.requireDashboardReader(a.essentialsCameraLive))
	mux.HandleFunc("GET /kiosk/deck-status", a.deckStatus)
	mux.HandleFunc("GET /api/display-status", a.requireDashboardReader(a.displayStatusJSON))
	mux.HandleFunc("GET /kiosk/api/display-status", a.requireDashboardReader(a.displayStatusJSON))
	displayStatusScript := func(w http.ResponseWriter, r *http.Request) {
		serveDeckCameraAsset(w, "display-status.js", "text/javascript; charset=utf-8")
	}
	mux.HandleFunc("GET /display-status.js", displayStatusScript)
	mux.HandleFunc("GET /kiosk/display-status.js", displayStatusScript)
	mux.HandleFunc("GET /kiosk/deck-cameras", a.deckCameraPage)
	mux.HandleFunc("POST /kiosk/api/deck-camera-telemetry", a.deckCameraTelemetry)
	mux.HandleFunc("GET /kiosk/deck-cameras.js", func(w http.ResponseWriter, r *http.Request) {
		serveDeckCameraAsset(w, "deck-cameras.js", "application/javascript; charset=utf-8")
	})
	mux.HandleFunc("GET /kiosk/deck-cameras.css", func(w http.ResponseWriter, r *http.Request) {
		serveDeckCameraAsset(w, "deck-cameras.css", "text/css; charset=utf-8")
	})
	mux.HandleFunc("GET /kiosk/api/recording/{camera}", a.deckCameraRecording)
	mux.HandleFunc("GET /kiosk/api/recording-preview/{camera}", a.deckCameraPreview)
	mux.HandleFunc("GET /kiosk/api/camera-preview-index/{camera}", a.deckPreparedPreviewIndex)
	mux.HandleFunc("GET /kiosk/api/camera-preview-frames/{camera}", a.deckPreviewFrameIndex)
	mux.HandleFunc("GET /kiosk/api/camera-preview-frame/{camera}/{frame}", a.deckPreviewFrame)
	mux.HandleFunc("GET /kiosk/api/camera-activity/{camera}", a.deckCameraActivity)
	mux.HandleFunc("GET /kiosk/api/camera-prepared-preview/{camera}/{asset}", a.deckPreparedPreview)
	mux.HandleFunc("GET /kiosk/api/camera-vod/{camera}/{start}/{end}/{asset}", a.deckCameraVOD)
	mux.HandleFunc("GET /kiosk/deck-hls-1.7.5.js", func(w http.ResponseWriter, r *http.Request) {
		serveDeckCameraAsset(w, "deck-hls-1.7.5.js", "application/javascript; charset=utf-8")
	})
	mux.HandleFunc("GET /kiosk/api/essentials/sensors", a.requireDashboardReader(a.essentialsSensors))
	mux.HandleFunc("GET /kiosk/api/essentials/cameras", a.requireDashboardReader(a.essentialsCameras))
	mux.HandleFunc("GET /kiosk/api/essentials/cameras/{camera}/snapshot", a.requireDashboardReader(a.essentialsCameraSnapshot))
	mux.HandleFunc("GET /kiosk/api/essentials/cameras/{camera}/live", a.requireDashboardReader(a.essentialsCameraLive))
	mux.HandleFunc("GET /og", a.openGraphImage)
	mux.HandleFunc("GET /manifest.webmanifest", func(w http.ResponseWriter, r *http.Request) {
		b, err := webFS.ReadFile("web/manifest.webmanifest")
		if err != nil {
			http.Error(w, "unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(b)
	})
	mux.HandleFunc("GET /sw.js", func(w http.ResponseWriter, r *http.Request) {
		b, err := webFS.ReadFile("web/sw.js")
		if err != nil {
			http.Error(w, "unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Service-Worker-Allowed", "/")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(b)
	})
	mux.HandleFunc("GET /icons/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if name != "family-hq-192.png" && name != "family-hq-512.png" && name != "family-hq-maskable-512.png" && name != "screenprint-v1.png" {
			http.NotFound(w, r)
			return
		}
		b, err := webFS.ReadFile("web/icons/" + name)
		if err != nil {
			http.Error(w, "unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(b)
	})
	mux.HandleFunc("GET /session", a.requireHuman("family-hq:read", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]bool{
			"authenticated": true,
			"canManage":     hasScope(r.Header.Get("X-Hlab-Scopes"), "family-hq:manage"),
		})
	}))
	mux.HandleFunc("GET /home.js", func(w http.ResponseWriter, r *http.Request) {
		b, err := webFS.ReadFile("web/home.js")
		if err != nil {
			http.Error(w, "unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(b)
	})
	mux.HandleFunc("GET /__dev/ping", func(w http.ResponseWriter, r *http.Request) {
		if !a.devMode {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, a.devVersion)
	})
	mux.HandleFunc("GET /__dev/ws", func(w http.ResponseWriter, r *http.Request) {
		if !a.devMode {
			http.NotFound(w, r)
			return
		}
		upgrader := websocket.Upgrader{
			CheckOrigin: func(r *http.Request) bool {
				origin := r.Header.Get("Origin")
				if origin == "" {
					return true
				}
				parsed, err := url.Parse(origin)
				return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && strings.EqualFold(parsed.Host, r.Host)
			},
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		// A new server process has a new version. The client reconnects after
		// a restart and compares this value with the one it already saw.
		if err := conn.WriteMessage(websocket.TextMessage, []byte(a.devVersion)); err != nil {
			return
		}
		// net/http's WriteTimeout applies to the original request. The WebSocket
		// is a long-lived connection, so clear that request deadline after upgrade.
		_ = conn.UnderlyingConn().SetDeadline(time.Time{})
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	})
	mux.HandleFunc("GET /dev-reload.js", func(w http.ResponseWriter, r *http.Request) {
		if !a.devMode {
			http.NotFound(w, r)
			return
		}
		b, err := webFS.ReadFile("web/dev-reload.js")
		if err != nil {
			http.Error(w, "unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(b)
	})
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		b, err := webFS.ReadFile("web/favicon.ico")
		if err != nil {
			http.Error(w, "unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "image/x-icon")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(b)
	})
	mux.HandleFunc("GET /app.js", func(w http.ResponseWriter, r *http.Request) {
		b, err := webFS.ReadFile("web/app.js")
		if err != nil {
			http.Error(w, "unavailable", 500)
			return
		}
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Write(b)
	})
	mux.HandleFunc("GET /theme.js", func(w http.ResponseWriter, r *http.Request) {
		b, err := webFS.ReadFile("web/theme.js")
		if err != nil {
			http.Error(w, "unavailable", 500)
			return
		}
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Write(b)
	})
	mux.HandleFunc("GET /style.css", func(w http.ResponseWriter, r *http.Request) {
		b, err := webFS.ReadFile("web/style.css")
		if err != nil {
			http.Error(w, "unavailable", 500)
			return
		}
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=600")
		w.Write(b)
	})
	mux.HandleFunc("GET /devices.css", func(w http.ResponseWriter, r *http.Request) {
		b, err := webFS.ReadFile("web/devices.css")
		if err != nil {
			http.Error(w, "unavailable", 500)
			return
		}
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=600")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Write(b)
	})
	mux.HandleFunc("GET /devices.js", func(w http.ResponseWriter, r *http.Request) {
		b, err := webFS.ReadFile("web/devices.js")
		if err != nil {
			http.Error(w, "unavailable", 500)
			return
		}
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=600")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Write(b)
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		io.WriteString(w, "ok\n")
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		if a.metricsHandler == nil {
			http.NotFound(w, r)
			return
		}
		a.metricsHandler.ServeHTTP(w, r)
	})
	mux.HandleFunc("POST /tasks", a.requireHuman("family-hq:read", a.mutate))
	mux.HandleFunc("POST /travel-review", a.requireHuman("family-hq:read", a.reviewTravel))
	a.authRoutes(mux)
	return instrumentHTTP(mux)
}

// publicHome serves a data-free landing page. The private dashboard lives at
// /dashboard so the public root can bypass ForwardAuth at the ingress.
func (a *app) publicHome(w http.ResponseWriter, r *http.Request) {
	baseURL := a.auth.publicURL
	if baseURL == "" {
		scheme := "https"
		if r.TLS == nil {
			scheme = "http"
		}
		baseURL = scheme + "://" + r.Host
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
	imageURL := baseURL + "/og"
	reloadScript := ""
	if a.devMode {
		reloadScript = `<script src="/dev-reload.js" defer></script>`
	}
	_, _ = fmt.Fprintf(w, `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="theme-color" content="#26352c"><title>Family HQ — Our little corner of the world</title>
<link rel="icon" href="/favicon.ico" sizes="32x32" type="image/x-icon">
<meta name="description" content="A calm, shared home for the family calendar, weather, and everyday tasks.">
<meta property="og:type" content="website"><meta property="og:title" content="Family HQ">
<meta property="og:description" content="A calm, shared home for the family calendar, weather, and everyday tasks.">
<meta property="og:image" content="%s"><meta property="og:image:type" content="image/png"><meta property="og:image:alt" content="Family HQ — Our little corner of the world">
<meta property="og:image:width" content="1200"><meta property="og:image:height" content="630">
<meta name="twitter:card" content="summary_large_image"><meta name="twitter:title" content="Family HQ">
<meta name="twitter:description" content="A calm, shared home for the family calendar, weather, and everyday tasks."><meta name="twitter:image" content="%s">
%s<script src="/home.js?v=display-2" defer></script><style>*{box-sizing:border-box}body{margin:0;min-height:100vh;display:grid;place-items:center;background:#26352c;color:#f6f3e9;font:16px/1.5 system-ui,sans-serif}.card{width:min(720px,calc(100%% - 40px));padding:clamp(32px,8vw,76px);border:1px solid #536356;border-radius:28px;background:url(/icons/screenprint-v1.png),linear-gradient(145deg,#34473a,#293a30);box-shadow:0 28px 90px #1118}p{color:#c4d0bf;margin:0 0 12px}.eyebrow{text-transform:uppercase;letter-spacing:.16em;font-size:.75rem;color:#b8c58f}h1{font-size:clamp(3rem,10vw,6rem);line-height:.98;letter-spacing:-.06em;margin:0 0 24px}h1 span{color:#d4a86a}.copy{max-width:38rem;font-size:1.2rem;margin-bottom:20px}.session-status{min-height:1.5em;color:#d4a86a;font-size:.95rem}.actions{display:flex;flex-wrap:wrap;gap:10px;margin-top:16px}.pill{display:inline-block;border:1px solid #829179;border-radius:999px;padding:10px 16px;color:#f6f3e9;text-decoration:none}.pill:hover{background:#536356}.pill.secondary{background:transparent}.pill[hidden]{display:none}</style></head>
<body><main class="card"><h1>Family HQ<span>.</span></h1><p class="copy">Your family’s calendar, the weather, and everyday tasks together in one calm place.</p><p class="session-status" id="auth-status" aria-live="polite">Checking sign-in…</p><nav class="actions" aria-label="Family HQ options"><a class="pill" id="dashboard-link" href="/dashboard">Sign in to Family HQ</a><a class="pill secondary" href="/kiosk">Pair a display with your phone</a><a class="pill secondary" id="devices-link" href="/devices" hidden>Manage paired displays</a></nav></main></body></html>`, template.HTMLEscapeString(imageURL), template.HTMLEscapeString(imageURL), reloadScript)
}

func (a *app) openGraphImage(w http.ResponseWriter, r *http.Request) {
	b, err := webFS.ReadFile("web/og.png")
	if err != nil {
		http.Error(w, "unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(b)
}

func (a *app) mutate(w http.ResponseWriter, r *http.Request) {
	if !a.sameOrigin(r) {
		http.Error(w, "invalid request origin", 403)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/x-www-form-urlencoded") {
		http.Error(w, "form required", http.StatusUnsupportedMediaType)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", 400)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.PostForm.Get("csrf")), []byte(a.csrf)) != 1 {
		http.Error(w, "forbidden", 403)
		return
	}
	action := r.PostForm.Get("action")
	if (action == "add" || action == "delete") && !a.human(r, "family-hq:manage") {
		http.Error(w, "Family HQ management access required", 403)
		return
	}
	var err error
	switch action {
	case "add":
		title := strings.TrimSpace(r.PostForm.Get("title"))
		if len(title) == 0 || len(title) > 120 || strings.ContainsAny(title, "\x00\r\n") {
			http.Error(w, "task title must be 1–120 characters", 400)
			return
		}
		err = a.store.add(title)
	case "toggle", "delete":
		err = a.store.change(r.PostForm.Get("id"), action)
	default:
		http.Error(w, "invalid action", 400)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	a.publishDashboardRefresh()
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

func (a *app) reviewTravel(w http.ResponseWriter, r *http.Request) {
	if !a.human(r, "family-hq:manage") {
		http.Error(w, "Family HQ management access required", http.StatusForbidden)
		return
	}
	if a.calendar == nil {
		http.Error(w, "family calendar is not configured", http.StatusServiceUnavailable)
		return
	}
	if !a.sameOrigin(r) {
		http.Error(w, "invalid request origin", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/x-www-form-urlencoded") {
		http.Error(w, "form required", http.StatusUnsupportedMediaType)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.PostForm.Get("csrf")), []byte(a.csrf)) != 1 {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	key := r.PostForm.Get("key")
	if key == "" || len(key) > 512 {
		http.Error(w, "invalid calendar event", http.StatusBadRequest)
		return
	}
	items, _, _ := a.calendar.snapshotContext(r.Context(), a.now())
	found := false
	for _, item := range items {
		if travelDecisionKey(item) == key {
			found = true
			break
		}
	}
	if !found {
		http.Error(w, "calendar event is no longer upcoming", http.StatusConflict)
		return
	}
	var err error
	switch r.PostForm.Get("action") {
	case travelDecisionNone:
		err = a.travelReviews.set(key, travelDecisionNone, 0, "", a.now())
	case travelDecisionNeeded:
		minutes, parseErr := strconv.Atoi(r.PostForm.Get("minutes"))
		if parseErr != nil {
			http.Error(w, "enter a travel time in minutes", http.StatusBadRequest)
			return
		}
		err = a.travelReviews.set(key, travelDecisionNeeded, minutes, r.PostForm.Get("location"), a.now())
	case "reopen":
		err = a.travelReviews.set(key, travelDecisionPending, 0, "", a.now())
	default:
		http.Error(w, "invalid travel decision", http.StatusBadRequest)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	a.publishDashboardRefresh()
	http.Redirect(w, r, "/dashboard#travel-review", http.StatusSeeOther)
}

func main() {
	path := os.Getenv("TASKS_FILE")
	if path == "" {
		path = "./data/tasks.json"
	}
	a, err := newApp(path)
	if err != nil {
		log.Fatal(err)
	}
	telemetry, err := setupTelemetry(context.Background())
	if err != nil {
		log.Fatalf("initialize telemetry: %v", err)
	}
	a.metricsHandler = telemetry.metricsHandler
	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	server := &http.Server{Addr: addr, Handler: a.routes(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second}
	if err := a.validateProductionStart(addr); err != nil {
		log.Fatal(err)
	}
	a.authSummary()
	log.Printf("family dashboard listening %s", addr)
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-stop
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(ctx); err != nil {
			log.Printf("server shutdown: %v", err)
		}
	}()
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Printf("server: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := telemetry.shutdown(ctx); err != nil {
		log.Printf("telemetry shutdown: %v", err)
	}
}
