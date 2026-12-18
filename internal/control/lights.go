// Lights and IR: the curated controls whose write is not a document field
// but a physical effect a person or a camera can see happen. That is what
// separates this file from settings.go's own groups: every control here
// confirms before acting, every time, not once per session, because a light
// switching on in a shop at two in the morning should never be a stray
// click.
package control

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/VoltTech21/reostream/internal/cgi"
)

// lightsConfirmReason is the reason shown next to every control in the
// Lights and IR group, and used as the confirmation prompt each control's
// form asks before it submits. It belongs in the template as much as in
// this comment: a person choosing "on" needs to read this before the click
// happens, not discover it afterward in a log.
const lightsConfirmReason = "Change this light on the camera?"

// mode and state are different things, and conflating them makes the light
// look as though it only has an on switch. mode is what the light does;
// state is whether it is lit right now. See docs/control.md, "The
// floodlight, as a worked example": mode 1 with state 1 is "on", mode 1
// with state 0 is "motion", which is how these cameras ship.
//
// GetWhiteLed and SetWhiteLed carry a real WhiteLed document over CGI, and
// this codebase does not model all of it: bright and LightingSchedule are
// both real fields a camera sends that no struct here names. See
// setFloodlight for why that means mode and state are read as a
// map[string]any rather than a narrow struct.

// floodlightOption is one choice the settings page offers for the
// floodlight: a name, and the (mode, state) pair over CGI that produces it.
//
// CGI modes 1 and 2 both read back as FloodlightTask alarmMode 1, enable 1
// ("lights on detection"), so only the canonical mode 1 is offered here;
// nothing distinguishes 2 from 1 in what a person would choose.
type floodlightOption struct {
	Value string
	Mode  int
	State int
}

// floodlightOptions is every choice the settings page offers, in the order
// docs/control.md's floodlight table lists them.
var floodlightOptions = []floodlightOption{
	{Value: "off", Mode: 0, State: 0},
	{Value: "on", Mode: 1, State: 1},
	{Value: "motion", Mode: 1, State: 0},
	{Value: "schedule", Mode: 3, State: 0},
}

// floodlightOptionByValue finds the option a form posted, refusing an
// unrecognized value rather than passing it through to the camera.
func floodlightOptionByValue(value string) (floodlightOption, bool) {
	for _, o := range floodlightOptions {
		if o.Value == value {
			return o, true
		}
	}
	return floodlightOption{}, false
}

// floodlightState names what a (mode, state) pair means, the same mapping
// docs/control.md's floodlight table records, established by setting each
// CGI mode and reading the Baichuan FloodlightTask back.
func floodlightState(mode, state int) string {
	switch mode {
	case 0:
		return "off"
	case 3:
		return "schedule"
	case 1, 2:
		if state != 0 {
			return "on"
		}
		return "motion"
	default:
		return fmt.Sprintf("unknown mode %d", mode)
	}
}

// cgiDial opens a CGI session to cam, using opts.CGIDial when the caller
// supplied one so a test can substitute a fake HTTP server, and cgi.Dial
// otherwise. This mirrors dial in camera.go, which does the same for
// Baichuan: the floodlight's modes, the fisheye and the stitch are set over
// CGI, so it needs its own transport and its own substitution point.
//
// This does not take ctx, on purpose, even though every caller now has one
// in hand: Options.CGIDial is the substitution point every test in this
// package already builds against with the two-argument (cam Camera) shape,
// and widening it to take ctx too would mean rewriting every one of those
// test doubles for a dial that already carries its own 20 second timeout
// and is not part of the repeated read/write/read-back chain the fleet
// timeout actually needs to bound. See cgi.Client.Get and Set, which do
// take ctx, for the calls that chain matters for.
// cgiDialCtx is cgiDial bounded by ctx, so a web port that drops packets
// can't hold the caller for the client's own 20 s per scheme.
func (s *Server) cgiDialCtx(ctx context.Context, cam Camera) (*cgi.Client, error) {
	if s.opts.CGIDial != nil {
		return s.opts.CGIDial(cam)
	}
	return cgi.DialContext(ctx, cam.Address, cam.Username, cam.Password)
}

func (s *Server) cgiDial(cam Camera) (*cgi.Client, error) {
	if s.opts.CGIDial != nil {
		return s.opts.CGIDial(cam)
	}
	return cgi.Dial(cam.Address, cam.Username, cam.Password)
}

// readFloodlightDoc reads the floodlight's whole GetWhiteLed document as a
// generic map rather than a narrow struct, the same discipline
// time.go's readFullTime already uses for GetTime: a real WhiteLed
// object carries bright and LightingSchedule, fields this codebase does not
// model, and setFloodlight changes only mode and state on top of whatever
// this returns rather than composing a document that drops them.
//
// GetWhiteLed intermittently answers "please login first" on a connection
// that logged in seconds earlier; c already logs in again and retries once,
// so nothing here adds a second retry layer on top of it.
func readFloodlightDoc(ctx context.Context, c *cgi.Client, channel int) (map[string]any, error) {
	value, _, _, err := c.Get(ctx, "GetWhiteLed", channel)
	if err != nil {
		return nil, err
	}
	var v struct {
		WhiteLed map[string]any `json:"WhiteLed"`
	}
	if err := json.Unmarshal(value, &v); err != nil {
		return nil, fmt.Errorf("control: parsing GetWhiteLed: %w", err)
	}
	if v.WhiteLed == nil {
		return nil, fmt.Errorf("control: GetWhiteLed carried no WhiteLed document")
	}
	return v.WhiteLed, nil
}

// floodlightModeState reads mode and state off a WhiteLed document, the
// only two fields this page curates a control for.
func floodlightModeState(doc map[string]any) (mode, state int) {
	if f, ok := doc["mode"].(float64); ok {
		mode = int(f)
	}
	if f, ok := doc["state"].(float64); ok {
		state = int(f)
	}
	return mode, state
}

// readFloodlight reads the floodlight's current mode and state over CGI,
// for display: serveSettings only ever shows floodlightState(mode, state),
// never the raw document, so it keeps this narrow entry point.
func readFloodlight(ctx context.Context, c *cgi.Client, channel int) (mode, state int, err error) {
	doc, err := readFloodlightDoc(ctx, c, channel)
	if err != nil {
		return 0, 0, err
	}
	mode, state = floodlightModeState(doc)
	return mode, state, nil
}

// setFloodlight sends mode and state over CGI, changed on top of the
// camera's current WhiteLed document rather than composed from nothing.
//
// This sets the light's mode as well as whether it is lit. Its Baichuan
// counterpart, message 288, only lights it or puts it out now and leaves
// the mode alone, so it drives the light on a camera with no web API
// (bclight.go) and this stays the write wherever the web API answers.
//
// The body posted here is readFloodlightDoc's own reply with mode and state
// overwritten, never a three-field object built from scratch: the camera
// supplies its own schema, including bright and LightingSchedule, and a
// composed document drops both. That is what made the "schedule" option
// (mode 3) send no schedule at all before this changed.
func setFloodlight(ctx context.Context, c *cgi.Client, channel, mode, state int) error {
	cur, err := readFloodlightDoc(ctx, c, channel)
	if err != nil {
		return err
	}
	cur["mode"] = mode
	cur["state"] = state
	cur["channel"] = channel
	return c.Set(ctx, "SetWhiteLed", map[string]any{"WhiteLed": cur})
}

// floodlightSettle is how long confirmFloodlight waits for the light to
// report the state just written. On the fake TrackMix GetWhiteLed still
// said state 0 0.4 s after an "on" and 1 from 0.6 s.
var floodlightSettle = 3 * time.Second

// confirmFloodlight reads the light back, each time on a fresh CGI
// session, until it reports want or floodlightSettle has passed, and
// returns the last state read.
func (s *Server) confirmFloodlight(ctx context.Context, cam Camera, want string) (string, error) {
	deadline := time.Now().Add(floodlightSettle)
	for {
		got, err := func() (string, error) {
			c, err := s.cgiDial(cam)
			if err != nil {
				return "", err
			}
			defer c.Close()
			mode, state, err := readFloodlight(ctx, c, cam.Channel)
			if err != nil {
				return "", err
			}
			return floodlightState(mode, state), nil
		}()
		if (err == nil && got == want) || !time.Now().Before(deadline) {
			return got, err
		}
		select {
		case <-ctx.Done():
			return got, err
		case <-time.After(floodlightSettle / 6):
		}
	}
}

// serveApplyFloodlight is the floodlight's POST: set the requested option
// over CGI, then read GetWhiteLed back on a fresh session to see whether
// it actually took.
//
// The read-back is not the write's own session, which can answer from
// state the camera has not committed, and it is not immediate: the light
// changes at once, but GetWhiteLed can report the old state for most of a
// second after the write, which read as "reads back as motion" while the
// light was on (fake hardware, 10-30, bug 4). See confirmFloodlight.
//
// The confirmation dialog itself is not this handler's job. It runs
// client-side, in the template, before the browser ever issues this
// request; by the time this runs, the person has already been asked.
func (s *Server) serveApplyFloodlight(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	// What the page's poll last read is out of date once this runs.
	defer s.lights.forget(name)
	cam, err := s.byName(name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}

	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	opt, ok := floodlightOptionByValue(r.FormValue("option"))
	if !ok {
		http.Error(w, fmt.Sprintf("%q is not a floodlight option", r.FormValue("option")), http.StatusBadRequest)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), probeTimeout)
	defer cancel()

	c, viaBaichuan, err := s.lightWebAPI(cam)
	if viaBaichuan {
		// No web API: the light over the media port (bclight.go). No
		// undo: putting it out is the other half of the same button.
		s.setFlash(w, r, flashFor(cam.Name+": floodlight", s.applyFloodlightBC(ctx, cam, opt)))
		http.Redirect(w, r, "/cameras/"+url.PathEscape(cam.Name)+"/settings/lights", http.StatusSeeOther)
		return
	}
	if err != nil {
		http.Error(w, fmt.Sprintf("connecting to %s: %v", cam.Name, err), http.StatusBadGateway)
		return
	}
	defer c.Close()

	// Best effort: a failed pre-read is not a reason to refuse the write
	// itself, only to leave Before blank.
	var before string
	if beforeMode, beforeState, readErr := readFloodlight(ctx, c, cam.Channel); readErr == nil {
		before = floodlightState(beforeMode, beforeState)
	}

	result := WriteResult{Before: []byte(before)}
	err = setFloodlight(ctx, c, cam.Channel, opt.Mode, opt.State)
	// The read-back takes sessions of its own; this one is done.
	c.Close()
	if err != nil {
		result.Outcome = "refused"
		result.Detail = err.Error()
	} else if after, readErr := s.confirmFloodlight(ctx, cam, opt.Value); readErr != nil {
		result.Outcome = "accepted"
		result.Detail = fmt.Sprintf("the camera took the command, but reading it back failed: %v. This is not proof the camera changed anything.", readErr)
	} else {
		result.After = []byte(after)
		if after == opt.Value {
			result.Outcome = "confirmed"
		} else {
			result.Outcome = "accepted"
			result.Detail = fmt.Sprintf("the camera answered success, but still reads back as %q rather than %q after %s. Acceptance is not effect.", after, opt.Value, floodlightSettle)
		}
	}

	flash := flashFor(cam.Name+": floodlight", result)
	// Undo resubmits this same form with the state read before this write:
	// floodlightState's own output is exactly the option Value
	// floodlightOptionByValue accepts, so a valid Before is always a
	// resubmittable option. A Before that is not one (the pre-read failed,
	// or the camera reported a mode this page has no name for) gets no
	// undo at all, rather than a button that would post something the
	// handler refuses.
	if _, ok := floodlightOptionByValue(before); ok {
		flash.UndoAction = fmt.Sprintf("/cameras/%s/floodlight", cam.Name)
		flash.UndoParam = "option"
		flash.UndoValue = before
	}
	s.setFlash(w, r, flash)
	// Back to the camera page, where the floodlight control lives, rather
	// than onto a result page: see serveApplySetting for why every curated
	// write now redirects instead of rendering.
	http.Redirect(w, r, "/cameras/"+url.PathEscape(cam.Name)+"/settings/lights", http.StatusSeeOther)
}
