package control

import (
	"context"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/VoltTech21/reostream/internal/config"
)

// Settings > Date and time: the whole fleet's clocks on one page. Each
// wired camera's settings are read when the page opens and shown side by
// side, the ones that differ from the rest marked; each form below writes
// every camera, through the same handlers the camera page's "all cameras"
// boxes use, and lists one result per camera. Nothing is written until a
// form is saved. Battery cameras are listed but not read, so opening the
// page wakes none of them.

type fleetTimeRow struct {
	Camera     string
	Battery    bool
	Err        string
	Drift      string
	TimeZone   string
	DST        string
	HourFormat string
	DateFormat string
	NTP        string
}

type fleetTimePage struct {
	Title string
	Flash *Flash
	Rows  []fleetTimeRow
	// Differs marks, per column, the cameras whose value is not the
	// commonest one ("camera/column").
	Differs map[string]bool
	// First is a read camera's page, to seed the forms.
	First         timePage
	HaveFirst     bool
	DailySync     string
	LastDailySync string
	Results       []FleetResult
	ResultsTarget string
}

// fromFleet reports whether a time form came from the fleet page.
func fromFleet(r *http.Request) bool { return r.FormValue("back") == "fleet" }

// timeBack is where a time form returns to.
func timeBack(r *http.Request, cam Camera) string {
	if fromFleet(r) {
		return "/settings/time"
	}
	return "/cameras/" + url.PathEscape(cam.Name) + "/time"
}

func (s *Server) serveFleetTime(w http.ResponseWriter, r *http.Request) {
	page := fleetTimePage{Title: "Date and time", Flash: s.takeFlash(r), Differs: map[string]bool{}}
	if fleet := s.takeFleetFlash(r); fleet != nil {
		page.ResultsTarget, page.Results = fleet.Target, fleet.Results
	}
	cams, _ := s.fleet()
	page.Rows = make([]fleetTimeRow, len(cams))
	pages := make([]timePage, len(cams))
	var wg sync.WaitGroup
	for i, cam := range cams {
		page.Rows[i] = fleetTimeRow{Camera: cam.Name, Battery: cam.Sleeps()}
		if cam.Sleeps() {
			continue
		}
		wg.Add(1)
		go func(i int, cam Camera) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
			defer cancel()
			p := s.readTimePage(ctx, cam)
			pages[i] = p
			row := &page.Rows[i]
			if p.TimeZoneErr != "" && p.NTPErr != "" {
				row.Err = p.TimeZoneErr
				return
			}
			row.Drift = p.ClockDrift
			row.TimeZone = p.TimeZoneLabel
			switch {
			case p.DST.Err != "":
				row.DST = "not read"
			case p.DST.Enabled:
				row.DST = "on"
			default:
				row.DST = "off"
			}
			if p.HourFmtRead {
				row.HourFormat = "24 hour"
				if p.TwelveHour {
					row.HourFormat = "12 hour"
				}
			}
			row.DateFormat = p.DateFormat
			row.NTP = "off"
			if p.NTPEnabled {
				row.NTP = p.NTPServer
			}
		}(i, cam)
	}
	wg.Wait()
	for i := range pages {
		if !page.HaveFirst && page.Rows[i].Err == "" && !page.Rows[i].Battery && pages[i].Camera.Name != "" {
			page.First, page.HaveFirst = pages[i], true
		}
	}
	cols := map[string]func(fleetTimeRow) string{
		"tz": func(r fleetTimeRow) string { return r.TimeZone }, "dst": func(r fleetTimeRow) string { return r.DST },
		"hour": func(r fleetTimeRow) string { return r.HourFormat }, "date": func(r fleetTimeRow) string { return r.DateFormat },
		"ntp": func(r fleetTimeRow) string { return r.NTP },
	}
	for col, get := range cols {
		count := map[string]int{}
		for _, row := range page.Rows {
			if v := get(row); v != "" {
				count[v]++
			}
		}
		common, n := "", 0
		for v, c := range count {
			if c > n || (c == n && v < common) {
				common, n = v, c
			}
		}
		for _, row := range page.Rows {
			if v := get(row); v != "" && v != common {
				page.Differs[row.Camera+"/"+col] = true
			}
		}
	}
	if cfg, err := config.Load(s.opts.ConfigPath); err == nil && cfg.Clock != nil {
		page.DailySync = cfg.Clock.DailySync
	}
	dailySync.mu.Lock()
	page.LastDailySync = dailySync.summary
	dailySync.mu.Unlock()
	s.render(w, r, "fleettime.html", page)
}

// serveFleetTimePost runs one of the camera page's time forms for every
// camera, returning here. The camera named is only the one those handlers
// need in the path; with every set, each of them writes the whole fleet.
func (s *Server) serveFleetTimePost(w http.ResponseWriter, r *http.Request) {
	cams, err := s.fleet()
	if err != nil || len(cams) == 0 {
		http.Error(w, "no cameras", http.StatusNotFound)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	r.Form.Set("every", "1")
	r.Form.Set("back", "fleet")
	r.SetPathValue("name", cams[0].Name)
	switch r.PathValue("what") {
	case "sync":
		s.serveSyncClock(w, r)
	case "hourfmt":
		s.serveHourFormat(w, r)
	case "datefmt":
		s.serveDateFormat(w, r)
	case "dst":
		s.serveApplyDST(w, r)
	case "timezone":
		s.serveApplyTimezone(w, r)
	case "ntp":
		s.serveApplyTime(w, r)
	case "daily":
		s.serveDailySync(w, r)
	default:
		http.NotFound(w, r)
	}
}
