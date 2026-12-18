package control

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/VoltTech21/reostream/internal/config"
)

// also_mark: one camera's detections mark others, for as long as they last.
// A mark is reostream's to say (prefix/<camera>/marked, the webhooks, a
// Frigate event when Frigate is set); nothing is written to a camera.

// markQuiet is how long after its own mark ends a camera still does not
// pass marks on. A recorder told to trigger a marked camera reports that
// trigger back as the camera's own alert, a moment later; without this,
// two cameras marking each other would take turns for ever.
const markQuiet = 10 * time.Second

type markRule struct {
	Camera  string   // reostream's camera, whose detections mark
	NVRName string   // the recorder's name for it
	Targets []string // the cameras it marks
	ByNVR   bool     // the recorder's detections, not the camera's own
}

func markRules(cfg *config.Config) []markRule {
	var out []markRule
	for _, c := range cfg.Cameras {
		if len(c.AlsoMark) == 0 {
			continue
		}
		out = append(out, markRule{Camera: c.Name, NVRName: nvrNameFor(c), Targets: c.AlsoMark, ByNVR: c.MarksByNVR(cfg.Events)})
	}
	return out
}

// nvrNameFor is the recorder's name for cam: the one its light or sound
// rule names, else its own.
func nvrNameFor(cam config.Camera) string {
	for _, n := range []string{cam.LightFollows, cam.SoundFollows} {
		if n != "" {
			return n
		}
	}
	return cam.Name
}

// markOut tells the world a target's mark started or ended: from is the
// camera whose detection it is, label what was seen.
type markOut func(target, from, label string, on bool, at time.Time)

type marker struct {
	rules map[string]markRule // by source camera
	byNVR map[string]string   // the recorder's name -> source camera, for ByNVR rules
	out   markOut

	mu    sync.Mutex
	holds map[string]map[string]time.Time // target -> source keys -> last seen
	ended map[string]time.Time            // target -> when its last mark ended
}

func newMarker(rules []markRule, out markOut) *marker {
	m := &marker{rules: map[string]markRule{}, byNVR: map[string]string{}, out: out,
		holds: map[string]map[string]time.Time{}, ended: map[string]time.Time{}}
	for _, r := range rules {
		m.rules[r.Camera] = r
		if r.ByNVR {
			m.byNVR[r.NVRName] = r.Camera
		}
	}
	return m
}

// marked reports whether camera is being marked, or was a moment ago.
func (m *marker) markedLocked(camera string, now time.Time) bool {
	if len(m.holds[camera]) > 0 {
		return true
	}
	t, ok := m.ended[camera]
	return ok && now.Sub(t) < markQuiet
}

// source is one detection on camera starting or ending; key tells it from
// the camera's other detections.
func (m *marker) source(camera, key, label string, on bool, now time.Time) {
	r, ok := m.rules[camera]
	if !ok {
		return
	}
	m.mu.Lock()
	if on && m.markedLocked(camera, now) {
		m.mu.Unlock()
		return
	}
	type change struct {
		target string
		on     bool
	}
	var changes []change
	hk := camera + "/" + key
	for _, t := range r.Targets {
		h := m.holds[t]
		was := len(h) > 0
		if on {
			if h == nil {
				h = map[string]time.Time{}
				m.holds[t] = h
			}
			h[hk] = now
		} else {
			delete(h, hk)
		}
		if is := len(h) > 0; is != was {
			changes = append(changes, change{t, is})
			if !is {
				m.ended[t] = now
			}
		}
	}
	m.mu.Unlock()
	for _, c := range changes {
		m.out(c.target, camera, label, c.on, now)
	}
}

// camera is a camera's own alert, for rules that follow the camera. Plain
// motion does not mark: a camera's motion is every shadow and raindrop,
// and the point of marking is that something worth recording is there.
func (m *marker) camera(camera, kind string, on bool, now time.Time) {
	if r, ok := m.rules[camera]; !ok || r.ByNVR || kind == "motion" {
		return
	}
	m.source(camera, "cam:"+kind, kind, on, now)
}

// event is the recorder's, for rules that follow it. An object reostream
// put there itself (sub_label "reolink" or "from ...") is not passed on.
func (m *marker) event(e frigateEventMsg, now time.Time) {
	o := e.After
	camera, ok := m.byNVR[o.Camera]
	if !ok || o.ID == "" || fromReostream(o.SubLabel) {
		return
	}
	on := e.Type != "end" && !o.FalsePositive && !o.Stationary
	m.source(camera, "nvr:"+o.ID, o.Label, on, now)
}

// sweep drops sources unheard of for lightStale: a recorder restarted
// mid-object never sends its end.
func (m *marker) sweep(now time.Time) {
	m.mu.Lock()
	var ends [][2]string
	for t, h := range m.holds {
		if len(h) == 0 {
			continue
		}
		for k, at := range h {
			if strings.Contains(k, "/nvr:") && now.Sub(at) > lightStale {
				delete(h, k)
			}
		}
		if len(h) == 0 {
			m.ended[t] = now
			ends = append(ends, [2]string{t, ""})
		}
	}
	m.mu.Unlock()
	for _, e := range ends {
		m.out(e[0], e[1], "", false, now)
	}
}

// targets is every camera some rule marks.
func (m *marker) targets() []string {
	var out []string
	for _, r := range m.rules {
		for _, t := range r.Targets {
			if !slices.Contains(out, t) {
				out = append(out, t)
			}
		}
	}
	slices.Sort(out)
	return out
}

// fromReostream reads Frigate's sub_label, a string or [name, score].
func fromReostream(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var name string
	if json.Unmarshal(raw, &name) != nil {
		var pair []any
		if json.Unmarshal(raw, &pair) != nil || len(pair) == 0 {
			return false
		}
		name, _ = pair[0].(string)
	}
	return name == "reolink" || strings.HasPrefix(name, "from ")
}

// markRow is one camera's line in the NVR tab's table.
type markRow struct {
	Name    string
	Others  []labelChoice // every other camera, ticked when marked
	ByNVR   bool
	CanNVR  bool // the recorder is heard, so "NVR" is a choice
	Summary string
}

func markRows(cfg *config.Config) []markRow {
	var names []string
	for _, c := range cfg.Cameras {
		names = append(names, c.Name)
	}
	var out []markRow
	for _, c := range cfg.Cameras {
		row := markRow{Name: c.Name, ByNVR: c.MarksByNVR(cfg.Events), CanNVR: cfg.Events != nil && cfg.Events.MQTT != ""}
		for _, n := range names {
			if n != c.Name {
				row.Others = append(row.Others, labelChoice{Value: n, Name: n, Checked: slices.Contains(c.AlsoMark, n)})
			}
		}
		out = append(out, row)
	}
	return out
}

// saveMarks writes every camera's also_mark and mark_by from the NVR tab's
// table at once: one write and one restart of the relay, not one a camera.
func (s *Server) saveMarks(w http.ResponseWriter, r *http.Request) {
	back := "/settings/integrations/frigate"
	done := func(f Flash) {
		s.setFlash(w, r, f)
		http.Redirect(w, r, back, http.StatusSeeOther)
	}
	text, err := loadRawConfig(s.opts.ConfigPath)
	if err != nil {
		done(Flash{Outcome: "refused", Message: "Not saved: " + err.Error()})
		return
	}
	cfg, err := config.LoadRaw(s.opts.ConfigPath)
	if err != nil {
		done(Flash{Outcome: "refused", Message: "Not saved: " + err.Error()})
		return
	}
	changed := 0
	for i, c := range cfg.Cameras {
		marks := r.Form["mark."+c.Name]
		by := r.FormValue("by." + c.Name)
		def := "camera"
		if c.MarksByNVR(cfg.Events) {
			def = "nvr"
		}
		if by == "" || (c.MarkBy == "" && by == def) {
			// The default as it reads now is left unwritten, so it keeps
			// following the recorder being set up or taken away.
			by = c.MarkBy
		}
		if slices.Equal(marks, c.AlsoMark) && by == c.MarkBy {
			continue
		}
		c.AlsoMark, c.MarkBy = marks, by
		cfg.Cameras[i] = c
		if text, err = upsertCameraBlock(text, c); err != nil {
			done(Flash{Outcome: "refused", Message: "Not saved: " + err.Error()})
			return
		}
		changed++
	}
	if changed == 0 {
		done(Flash{Outcome: "confirmed", Message: "Nothing changed"})
		return
	}
	if err := cfg.Validate(); err != nil {
		done(Flash{Outcome: "refused", Message: "Not saved: " + err.Error()})
		return
	}
	if _, err := s.writeAndApply(text); err != nil {
		done(Flash{Outcome: "refused", Message: "Not saved: " + err.Error()})
		return
	}
	s.syncRelay()
	done(Flash{Outcome: "confirmed", Message: "Saved. Nothing is written to the cameras; marks are told over MQTT, the webhooks and Frigate."})
}
