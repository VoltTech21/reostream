// Time: the clock, and nothing else. The project this task belongs to
// started from one camera's OSD clock drifting, and keeping a fleet's
// clocks in step is the point of curating this at all.
//
// This goes over CGI, not Baichuan. The recovered message table (see
// docs/control.md, and the id/name pairs in internal/baichuan/msgids.go)
// carries no set-time message at all: nothing that writes NTP configuration
// or the clock exists in it, so there is nothing to pair a Get with here the
// way settings.go pairs "osd get" with "osd set". SetNtp and SetTime are
// real CGI commands and they are the only way this codebase has found to
// change either setting.
//
// Both forms on this page carry an "apply to every camera" checkbox,
// unticked. Ticking it runs that same single-camera write once per camera
// through applyAll in fleet.go and reports every camera's own answer, one
// row each. It replaced a separate /fleet/apply page that carried a second
// copy of these two forms, always targeted the whole fleet, and had no way
// to write one camera at all.
//
// Accounts share this file's route wiring in camctl.go but not this file:
// they get their own, accounts.go, because they are read only for a
// different and much sharper reason than "no message id was recovered".
package control

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/VoltTech21/reostream/internal/config"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/VoltTech21/reostream/internal/cgi"
)

// readNTPDoc reads the camera's whole GetNtp document as a generic map
// rather than a fixed four-field struct.
//
// Port and Interval exist on the wire and this code offers no control for
// either: composing a SetNtp body from a struct that only knows Server and
// Enable would send zeros for every field this code has never modeled,
// exactly the mistake setField's own comment in settings.go warns against
// for XML. setNTP changes only server and enable on top of whatever this
// returns, never the whole document.
func readNTPDoc(ctx context.Context, c *cgi.Client) (map[string]any, error) {
	value, _, _, err := c.Get(ctx, "GetNtp", 0)
	if err != nil {
		return nil, err
	}
	var v struct {
		Ntp map[string]any `json:"Ntp"`
	}
	if err := json.Unmarshal(value, &v); err != nil {
		return nil, fmt.Errorf("control: parsing GetNtp: %w", err)
	}
	if v.Ntp == nil {
		return nil, fmt.Errorf("control: GetNtp carried no Ntp document")
	}
	return v.Ntp, nil
}

// ntpEnableServer reads the two fields this page actually curates off an
// NTP document, defaulting to the zero value for a field the document does
// not carry rather than failing outright: a document this code cannot
// fully parse is still worth showing what could be read from it.
func ntpEnableServer(doc map[string]any) (enabled bool, server string) {
	if f, ok := doc["enable"].(float64); ok {
		enabled = f != 0
	}
	if s, ok := doc["server"].(string); ok {
		server = s
	}
	return enabled, server
}

// deviceTimeZone is the small slice of GetTime this page actually renders:
// the camera's own timezone setting.
//
// It is the DISPLAY read that is narrow, not the write. setTimeZone reads
// the whole GetTime document back through readFullTime and changes one key
// on top of it, because composing a SetTime body out of this struct would
// send zeros for every clock field this code has never modeled. See
// readFullTime and setTimeZone below.
type deviceTimeZone struct {
	TimeZone int `json:"timeZone"`
}

type timeParam struct {
	Time deviceTimeZone `json:"Time"`
}

// ntpState is how an NTP reading is shown on the page and compared after a
// write: on/off, and the server it names either way, so a person can see
// at a glance whether the field they are about to change already matches
// what they are about to send.
func ntpState(enabled bool, server string) string {
	state := "off"
	if enabled {
		state = "on"
	}
	return fmt.Sprintf("%s, server %q", state, server)
}

// readNTP reads the camera's current enable/server pair over CGI, for
// display.
func readNTP(ctx context.Context, c *cgi.Client) (enabled bool, server string, err error) {
	doc, err := readNTPDoc(ctx, c)
	if err != nil {
		return false, "", err
	}
	enabled, server = ntpEnableServer(doc)
	return enabled, server, nil
}

// readTimeZone reads the camera's timezone over CGI.
//
// GetTime carries the camera's clock fields too (year, month, hour, and so
// on), none of which this page shows: a clock reading is stale the instant
// it is read, and rendering one invites a person to compare it against a
// wall clock and draw a conclusion this snapshot cannot support. The
// timezone is the one field on this reply that is actually a setting rather
// than a sample, so it is the one field read out here.
func readTimeZone(ctx context.Context, c *cgi.Client) (int, error) {
	value, _, _, err := c.Get(ctx, "GetTime", 0)
	if err != nil {
		return 0, err
	}
	var v timeParam
	if err := json.Unmarshal(value, &v); err != nil {
		return 0, fmt.Errorf("control: parsing GetTime: %w", err)
	}
	return v.Time.TimeZone, nil
}

// setNTP sends server and enabled to the camera over CGI SetNtp, changing
// only those two fields on top of the camera's current NTP document, and
// reports what actually happened using the same confirmed/accepted/refused
// vocabulary writeBlock uses for a Baichuan write, for the same reason
// setFloodlight in lights.go already does: SetNtp answering 200 is not
// evidence of effect any more than a Baichuan status 200 is, so this reads
// GetNtp back rather than trusting the write's own reply.
//
// It reads the camera's current NTP document first through readNTPDoc and
// changes only Server and Enable on top of it, never composing Port or
// Interval from nothing; see readNTPDoc's own comment for why.
//
// This is the only NTP write in the package: the single-camera form calls
// it directly, and the every-camera checkbox calls it once per camera
// through applyAll. Two implementations of one write would be two things
// to keep honest about read-back.
// prevNTP is the enable/server pair a camera held before a write, in the
// shape the form posts rather than the sentence WriteResult.Before renders.
//
// It exists so undo can be offered here at all. "on, server
// \"pool.ntp.org\"" is for a person to read; posting it back as a server
// name would write nonsense to the camera, which is why this page carried
// no undo until now.
type prevNTP struct {
	Server  string
	Enabled bool
	// Known is false when the pre-write read failed. No undo is offered
	// then, rather than one that would post a zero value as if it were the
	// camera's previous setting.
	Known bool
}

func (s *Server) setNTPPrev(ctx context.Context, cam Camera, server string, enabled bool) (WriteResult, prevNTP, error) {
	c, err := s.cgiDial(cam)
	if err != nil {
		return WriteResult{}, prevNTP{}, fmt.Errorf("control: connecting to %q for NTP: %w", cam.Name, err)
	}
	defer c.Close()
	cur, err := readNTPDoc(ctx, c)
	if err != nil {
		return WriteResult{}, prevNTP{}, fmt.Errorf("control: reading NTP for %q before writing: %w", cam.Name, err)
	}
	curEnabled, curServer := ntpEnableServer(cur)

	result, err := s.setNTP(ctx, cam, server, enabled)
	return result, prevNTP{Server: curServer, Enabled: curEnabled, Known: err == nil}, err
}

func (s *Server) setNTP(ctx context.Context, cam Camera, server string, enabled bool) (WriteResult, error) {
	c, err := s.cgiDial(cam)
	if err != nil {
		return WriteResult{}, fmt.Errorf("control: connecting to %q for NTP: %w", cam.Name, err)
	}
	defer c.Close()

	cur, err := readNTPDoc(ctx, c)
	if err != nil {
		return WriteResult{}, fmt.Errorf("control: reading NTP for %q before writing: %w", cam.Name, err)
	}
	curEnabled, curServer := ntpEnableServer(cur)
	before := ntpState(curEnabled, curServer)

	next := make(map[string]any, len(cur))
	for k, v := range cur {
		next[k] = v
	}
	next["server"] = server
	if enabled {
		next["enable"] = 1
	} else {
		next["enable"] = 0
	}

	result := WriteResult{Before: []byte(before)}
	if err := c.Set(ctx, "SetNtp", map[string]any{"Ntp": next}); err != nil {
		result.Outcome = "refused"
		result.Detail = err.Error()
		return result, nil
	}

	afterEnabled, afterServer, readErr := readNTP(ctx, c)
	if readErr != nil {
		result.Outcome = "accepted"
		result.Detail = fmt.Sprintf("the camera took the command, but reading it back failed: %v. This is not proof the camera changed anything.", readErr)
		return result, nil
	}
	afterState := ntpState(afterEnabled, afterServer)
	result.After = []byte(afterState)
	if afterServer == server && afterEnabled == enabled {
		result.Outcome = "confirmed"
		result.Detail = "confirmed: read back after the write, and the camera reports " + afterState + "."
	} else {
		result.Outcome = "accepted"
		result.Detail = fmt.Sprintf("the camera answered success, but reads back as %s rather than %s. Acceptance is not effect.", afterState, ntpState(enabled, server))
	}
	return result, nil
}

// readFullTime reads the camera's whole GetTime document as a generic map
// rather than the narrow deviceTimeZone struct this page reads for display.
//
// GetTime carries fields this codebase does not model at all: year, month,
// day, hour, minute, second, and more, most of them a sample rather than a
// setting. setTimeZone changes only one key on top of whatever this
// returns; composing a SetTime body from a struct that only knows about
// timeZone would send zeros for every field this code has never modeled,
// exactly the mistake setField's own comment in settings.go warns against
// for XML, and setNTP already avoids for Port and Interval.
func readFullTime(ctx context.Context, c *cgi.Client) (map[string]any, error) {
	value, _, _, err := c.Get(ctx, "GetTime", 0)
	if err != nil {
		return nil, err
	}
	var v struct {
		Time map[string]any `json:"Time"`
	}
	if err := json.Unmarshal(value, &v); err != nil {
		return nil, fmt.Errorf("control: parsing GetTime: %w", err)
	}
	return v.Time, nil
}

// setTimeZone sends tz to cam over CGI SetTime, changing only the timeZone
// field on top of the camera's current clock document, and reports what
// actually happened using the same confirmed/accepted/refused vocabulary
// setNTP already uses for the same reason: a 200 from SetTime is not
// evidence the camera changed anything, only a fresh read-back is.
//
// As with setNTP, this is the package's only timezone write: the
// single-camera form and the every-camera checkbox both go through it.
func (s *Server) setTimeZone(ctx context.Context, cam Camera, tz int) (WriteResult, error) {
	c, err := s.cgiDial(cam)
	if err != nil {
		return WriteResult{}, fmt.Errorf("control: connecting to %q for the timezone: %w", cam.Name, err)
	}
	defer c.Close()

	cur, err := readFullTime(ctx, c)
	if err != nil {
		return WriteResult{}, fmt.Errorf("control: reading the clock for %q before writing: %w", cam.Name, err)
	}
	before := fmt.Sprintf("timezone %v", cur["timeZone"])

	next := make(map[string]any, len(cur))
	for k, v := range cur {
		next[k] = v
	}
	next["timeZone"] = tz

	result := WriteResult{Before: []byte(before)}
	if err := c.Set(ctx, "SetTime", map[string]any{"Time": next}); err != nil {
		result.Outcome = "refused"
		result.Detail = err.Error()
		return result, nil
	}

	after, readErr := readFullTime(ctx, c)
	if readErr != nil {
		result.Outcome = "accepted"
		result.Detail = fmt.Sprintf("the camera took the command, but reading it back failed: %v. This is not proof the camera changed anything.", readErr)
		return result, nil
	}
	afterState := fmt.Sprintf("timezone %v", after["timeZone"])
	result.After = []byte(afterState)

	matched := false
	if f, ok := after["timeZone"].(float64); ok && int(f) == tz {
		matched = true
	}
	if matched {
		result.Outcome = "confirmed"
		result.Detail = "confirmed: read back after the write, and the camera reports " + afterState + "."
	} else {
		result.Outcome = "accepted"
		result.Detail = fmt.Sprintf("the camera answered success, but reads back as %s rather than timezone %d. Acceptance is not effect.", afterState, tz)
	}
	return result, nil
}

// timePage is what time.html renders.
type timePage struct {
	Title  string
	Camera Camera
	// Head is the camera shell (camshell.go).
	Head camHead

	// Flash is the one-line report a write on this page left behind, or
	// nil when this page was simply opened. See flash.go.
	Flash *Flash

	NTPServer  string
	NTPEnabled bool
	NTPErr     string

	TimeZone    int
	TimeZoneErr string

	// DST is the camera's daylight saving rule (dst.go).
	DST dstView

	// ClockDrift is how far the camera's clock is from this machine's,
	// for a person ("in sync", "2 min 10 s fast"); DailySync the fleet's
	// daily sync time ("" off) and LastDailySync how its last run went.
	// TwelveHour is the camera's clock format; HourFmtRead says it was read.
	TwelveHour  bool
	HourFmtRead bool
	// DateFormat is the camera's timeFmt, DateFormats the choices.
	DateFormat    string
	DateFormats   []string
	ClockDrift    string
	DailySync     string
	LastDailySync string

	// TimeZoneLabel is TimeZone read the way a person reads a timezone,
	// and TimeZoneChoices is the picker beside the raw field. See
	// timezone.go: the field counts seconds WEST of UTC, so the number
	// and the label carry opposite signs and the bare number reads as a
	// mystery on its own.
	TimeZoneLabel   string
	TimeZoneChoices []timeZoneChoice
	// TimeZoneUnlisted is true when the camera's offset matches none of
	// TimeZoneChoices, so the picker keeps the camera's own value selected
	// rather than silently showing the first choice.
	TimeZoneUnlisted bool

	// Results is one row per camera, filled in only when a write on this
	// page was ticked "apply to every camera". It is never a summary: see
	// applyAll in fleet.go for why a fleet of three models cannot honestly
	// be collapsed into one line.
	//
	// A single-camera write leaves this nil and reports through Flash
	// instead, which is the default and the ordinary case.
	Results []FleetResult

	// ResultsTarget names which setting those rows belong to ("ntp",
	// "timezone"). The two settings write through two different CGI
	// commands, and a camera refusing one must not be read as it refusing
	// the other.
	ResultsTarget string
}

// readTimePage builds the page from a fresh read of this camera: NTP and
// timezone as the camera currently holds them.
//
// serveTime and both POST handlers use it, so the forms an operator lands
// on are always seeded from the camera rather than from whatever was just
// submitted: a write that was accepted but did not take must not leave the
// page showing the value that failed to stick.
func (s *Server) readTimePage(ctx context.Context, cam Camera) timePage {
	page := timePage{Title: cam.Name + " time", Camera: cam, TimeZoneChoices: timeZoneChoices()}
	page.Head = s.camHeadFor(ctx, cam, "settings", "time")

	c, err := s.cgiDial(cam)
	if err != nil {
		page.NTPErr = fmt.Sprintf("could not connect: %v", err)
		page.TimeZoneErr = page.NTPErr
		return page
	}
	defer c.Close()

	if enabled, server, readErr := readNTP(ctx, c); readErr != nil {
		page.NTPErr = fmt.Sprintf("could not read NTP: %v", readErr)
	} else {
		page.NTPServer = server
		page.NTPEnabled = enabled
	}

	if cc, readErr := readCameraClock(ctx, c); readErr == nil {
		page.ClockDrift = driftText(cc.drift(time.Now()))
		if f, ok := cc.doc["hourFmt"].(float64); ok {
			page.TwelveHour, page.HourFmtRead = f == 1, true
		}
		if f, ok := cc.doc["timeFmt"].(string); ok {
			page.DateFormat, page.DateFormats = f, timeFormats
		}
	}
	if cfg, err := config.Load(s.opts.ConfigPath); err == nil && cfg.Clock != nil {
		page.DailySync = cfg.Clock.DailySync
	}
	dailySync.mu.Lock()
	page.LastDailySync = dailySync.summary
	dailySync.mu.Unlock()

	if v, _, inEffect, readErr := readDST(ctx, c); readErr != nil {
		page.DST.Err = fmt.Sprintf("could not read daylight saving: %v", readErr)
	} else {
		page.DST = dstViewOf(v, inEffect)
	}

	if tz, readErr := readTimeZone(ctx, c); readErr != nil {
		page.TimeZoneErr = fmt.Sprintf("could not read the timezone: %v", readErr)
	} else {
		page.TimeZone = tz
		page.TimeZoneLabel = utcOffsetLabel(tz)
		page.TimeZoneUnlisted = true
		for _, c := range page.TimeZoneChoices {
			if c.Seconds == tz {
				page.TimeZoneUnlisted = false
				break
			}
		}
	}
	return page
}

// timeCamera resolves the camera named in the URL, answering 404 itself
// when there is no such camera. serveTime and both POST handlers open the
// same way, and a name that is not in the config is the same answer for
// all three.
func (s *Server) timeCamera(w http.ResponseWriter, r *http.Request) (Camera, bool) {
	cam, err := s.byNameDirect(r.PathValue("name"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return Camera{}, false
	}
	return cam, true
}

// serveTime shows the camera's current NTP configuration and timezone, both
// read fresh over CGI, seeding the forms the same way serveSettings seeds a
// curated Baichuan field: from what the camera actually holds, not a guess.
func (s *Server) serveTime(w http.ResponseWriter, r *http.Request) {
	cam, ok := s.timeCamera(w, r)
	if !ok {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), probeTimeout)
	defer cancel()

	page := s.readTimePage(ctx, cam)
	page.Flash = s.takeFlash(r)
	// The rows an every-camera apply left behind, read once and then gone:
	// a reload of this page shows the forms and nothing else, because by
	// then the write it reported is no longer what just happened.
	if fleet := s.takeFleetFlash(r); fleet != nil {
		page.ResultsTarget = fleet.Target
		page.Results = fleet.Results
	}
	s.render(w, r, "time.html", page)
}

// applyEveryCamera reports whether the operator ticked "apply to every
// camera" on the form they submitted.
//
// The checkbox is unticked by default, and an unticked checkbox sends
// nothing at all, so the field being absent means this camera only. That
// default is the point of the change: the page this replaced had no choice
// to make, its only button was "apply to every camera". Writing eight
// cameras is now something asked for, not what happens to anyone who fills
// in a form without reading it.
func applyEveryCamera(r *http.Request) bool {
	return r.FormValue("every") == "1"
}

// redirectFleetResults stashes an every-camera apply's rows and sends the
// operator back to this camera's time page to read them.
//
// It used to render the rows straight onto the POST response, which meant
// refresh re-submitted the form and wrote every camera on the fleet a
// second time -- the same defect post/redirect/get already fixed for a
// single write, only with the whole fleet behind it. The rows travel
// through the flash store (see FleetFlash in flash.go), never through the
// URL: they name cameras, and values on this project do not reach URLs.
func (s *Server) redirectFleetResults(w http.ResponseWriter, r *http.Request, cam Camera, target string, results []FleetResult) {
	s.setFleetFlash(w, r, FleetFlash{Target: target, Results: results})
	if fromFleet(r) {
		http.Redirect(w, r, "/settings/time", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, timeBack(r, cam), http.StatusSeeOther)
}

// serveApplyTime is the NTP form's POST: setNTP against this camera, or,
// when the operator ticked the box, against every camera in the fleet with
// one result reported each.
func (s *Server) serveApplyTime(w http.ResponseWriter, r *http.Request) {
	cam, ok := s.timeCamera(w, r)
	if !ok {
		return
	}

	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	server := r.FormValue("server")
	enabled := r.FormValue("enabled") == "1"

	if applyEveryCamera(r) {
		// The request context goes through unclamped: applyAll gives each
		// camera its own fleetApplyTimeout, and wrapping the whole fleet
		// in one probeTimeout here would take that budget back.
		results := s.applyAll(r.Context(), func(ctx context.Context, c Camera) (WriteResult, error) {
			return s.setNTP(ctx, c, server, enabled)
		})
		s.redirectFleetResults(w, r, cam, "ntp", results)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), probeTimeout)
	defer cancel()

	result, prev, err := s.setNTPPrev(ctx, cam, server, enabled)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}

	// Back to this camera's own time page with a one-line report, rather
	// than onto result.html: see serveApplySetting for why.
	//
	// Undo posts the pair the camera actually held before the write, back
	// through this same handler -- the form's own two fields, not a
	// rendering of them. Offered only when the pre-write read succeeded:
	// without it there is no previous setting to restore, and a button
	// that posted a zero value as though there were would be worse than no
	// button.
	flash := flashFor(cam.Name+": ntp", result)
	if prev.Known {
		flash.UndoAction = "/cameras/" + url.PathEscape(cam.Name) + "/time"
		flash.UndoParam = "server"
		flash.UndoValue = prev.Server
		hidden := map[string]string{"return": "/cameras/" + url.PathEscape(cam.Name) + "/time"}
		if prev.Enabled {
			hidden["enabled"] = "1"
		}
		flash.UndoHidden = hidden
	}
	s.setFlash(w, r, flash)
	http.Redirect(w, r, timeBack(r, cam), http.StatusSeeOther)
}

// serveApplyTimezone is the timezone form's POST: setTimeZone against this
// camera, or against every camera when the box is ticked.
//
// It is its own route rather than a mode of the NTP one because the two
// settings reach the camera through two different CGI commands, so a camera
// that refuses one may well take the other, and one POST carrying both
// would have to report that as a single outcome.
func (s *Server) serveApplyTimezone(w http.ResponseWriter, r *http.Request) {
	cam, ok := s.timeCamera(w, r)
	if !ok {
		return
	}

	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	tz, err := strconv.Atoi(strings.TrimSpace(r.FormValue("timezone")))
	if err != nil {
		http.Error(w, "timezone must be a number", http.StatusBadRequest)
		return
	}

	if applyEveryCamera(r) {
		results := s.applyAll(r.Context(), func(ctx context.Context, c Camera) (WriteResult, error) {
			return s.setTimeZone(ctx, c, tz)
		})
		s.redirectFleetResults(w, r, cam, "timezone", results)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), probeTimeout)
	defer cancel()

	result, err := s.setTimeZone(ctx, cam, tz)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}

	// No undo here either, and for the same reason: Before is a rendering
	// ("timezone -28800"), not a resubmittable field, and the previous
	// value is back in the form on the page the operator lands on.
	s.setFlash(w, r, flashFor(cam.Name+": timezone", result))
	http.Redirect(w, r, timeBack(r, cam), http.StatusSeeOther)
}
