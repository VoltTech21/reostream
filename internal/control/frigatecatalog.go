package control

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/VoltTech21/reostream/internal/config"
	"github.com/VoltTech21/reostream/internal/mqtt"
)

// What Frigate has, for the rule forms' choices. The API would say outright,
// but [events] frigate is the address reostream sends its own events to, and
// setting it for this would start that. MQTT is already there, and Frigate
// keeps retained messages that list it (12-08): <prefix>/<camera>/detect/state
// for every camera, <prefix>/<camera>/zone/<zone>/state for every zone, and
// <prefix>/<camera>/<label>/snapshot for each label it has detected on the
// camera, so a label it tracks but has never seen is missing until it first
// sees one. All of it is about 460 KB on this fleet, the snapshots nearly all.
// A camera removed from Frigate keeps its retained messages, and so stays
// offered, until the broker forgets them.

// catalogWait is how long a page waits for the broker's retained messages;
// a local broker replays them in a few milliseconds.
var catalogWait = 700 * time.Millisecond

const catalogTTL = 5 * time.Minute

type frigateCatalog struct {
	mu   sync.Mutex
	cams map[string]*frigateCam
	at   time.Time
}

type frigateCam struct {
	labels, zones []string
}

// frigateCameras is Frigate's cameras with their labels and zones; nil when
// there is no broker or it says nothing.
func (s *Server) frigateCameras(ev *config.EventsConfig) map[string]*frigateCam {
	if ev == nil || ev.MQTT == "" {
		return nil
	}
	c := &s.catalog
	c.mu.Lock()
	if c.cams != nil && time.Since(c.at) < catalogTTL {
		defer c.mu.Unlock()
		return c.cams
	}
	c.mu.Unlock()
	fp := strings.Trim(ev.FrigatePrefix, "/")
	if fp == "" {
		fp = "frigate"
	}
	var mu sync.Mutex
	cams := map[string]*frigateCam{}
	get := func(name string) *frigateCam {
		if cams[name] == nil {
			cams[name] = &frigateCam{}
		}
		return cams[name]
	}
	add := func(list *[]string, v string) {
		if !slices.Contains(*list, v) {
			*list = append(*list, v)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), catalogWait)
	defer cancel()
	mqtt.Subscribe(ctx, mqtt.SubscribeOptions{Addr: ev.MQTT, ClientID: motionClientID(), User: ev.MQTTUser, Pass: ev.MQTTPassword},
		[]string{fp + "/+/detect/state", fp + "/+/zone/+/state", fp + "/+/+/snapshot"}, func(topic string, _ []byte) {
			p := strings.Split(strings.TrimPrefix(topic, fp+"/"), "/")
			mu.Lock()
			defer mu.Unlock()
			switch {
			case len(p) == 3 && p[1] == "detect" && p[2] == "state":
				get(p[0])
			case len(p) == 4 && p[1] == "zone":
				add(&get(p[0]).zones, p[2])
			// "all" is Frigate's any-label snapshot, not a label.
			case len(p) == 3 && p[2] == "snapshot" && p[1] != "all":
				add(&get(p[0]).labels, p[1])
			}
		})
	mu.Lock()
	for _, fc := range cams {
		slices.Sort(fc.labels)
		slices.Sort(fc.zones)
	}
	mu.Unlock()
	if len(cams) == 0 {
		cams = nil
	}
	c.mu.Lock()
	c.cams, c.at = cams, time.Now()
	c.mu.Unlock()
	return cams
}

// defaultFrigateCamera is what a camera with no rule is offered: the
// Frigate camera of its own name when Frigate has one, else nothing chosen.
// With Frigate not asked, its own name, which the text box shows.
func defaultFrigateCamera(cams map[string]*frigateCam, name string) string {
	if cams == nil || cams[name] != nil {
		return name
	}
	return ""
}

// labelChoice is one checkbox.
type labelChoice struct {
	Value, Name string
	Checked     bool
}

// lightLabelChoices is what Frigate tracks, plus whatever the rule already
// names and person, then any motion last when withMotion. An empty rule is
// person, as lightRules reads it.
func lightLabelChoices(tracked, chosen []string, withMotion bool) []labelChoice {
	if len(chosen) == 0 {
		chosen = []string{"person"}
	}
	names := slices.Clone(tracked)
	for _, l := range append([]string{"person"}, chosen...) {
		if l != lightMotion && !slices.Contains(names, l) {
			names = append(names, l)
		}
	}
	slices.Sort(names)
	if withMotion {
		names = append(names, lightMotion)
	}
	var out []labelChoice
	for _, n := range names {
		c := labelChoice{Value: n, Name: n, Checked: slices.Contains(chosen, n)}
		if n == lightMotion {
			c.Name = "any motion"
		}
		out = append(out, c)
	}
	return out
}

// ruleView is the shared part of the floodlight and sound rule forms: which
// Frigate camera, what it sees and where, and when.
type ruleView struct {
	// Cameras is every Frigate camera with its own checkboxes; empty when
	// Frigate could not be asked, and the form falls back to text boxes.
	Cameras []ruleCam
	// For the fallback: the rule as text.
	FrigateCamera, Zones string
	// Labels are kept as they are by the fallback, which cannot offer them.
	Labels []string
	// When is "any", "dark" or "between"; From and To are HH:MM.
	When, From, To string
	// Motion offers any motion among the labels.
	Motion bool
	// For titles the labels row: "Lights for", "Plays for".
	For string
	// NVR is the recorder's name as the page says it.
	NVR string
	// Generic is a recorder other than Frigate: a camera name typed in and
	// labels from a common list, with no zones.
	Generic       bool
	GenericLabels []labelChoice
}

// nvrNames is how the page names each [events] nvr.
var nvrNames = map[string]string{"frigate": "Frigate", "blueiris": "Blue Iris", "homeassistant": "Home Assistant", "other": "NVR"}

// commonLabels are offered for a recorder that cannot be asked what it
// detects: the COCO names Frigate, Blue Iris's CodeProject.AI and most
// others use.
var commonLabels = []string{"person", "car", "truck", "bicycle", "motorcycle", "dog", "cat", "bird"}

// setNVR fits the form to the recorder. fresh is a camera with no rule
// yet, which a recorder that may send no labels starts at any alert.
func (v *ruleView) setNVR(ev *config.EventsConfig, labels []string, fresh bool) {
	kind := "frigate"
	if ev != nil {
		kind = ev.NVRKind()
	}
	v.NVR = nvrNames[kind]
	if kind == "frigate" {
		return
	}
	v.Generic, v.Cameras, v.Motion = true, nil, true
	if fresh {
		labels = []string{nvrAlert}
	}
	v.GenericLabels = lightLabelChoices(commonLabels, labels, true)
	for i := range v.GenericLabels {
		if v.GenericLabels[i].Value == nvrAlert {
			v.GenericLabels[i].Name = "any alert"
		}
	}
}

// nvrName is the configured NVR as the page says it.
func (s *Server) nvrName() string {
	var ev *config.EventsConfig
	if cfg, err := config.LoadRaw(s.opts.ConfigPath); err == nil {
		ev = cfg.Events
	}
	if ev == nil {
		return nvrNames["frigate"]
	}
	return nvrNames[ev.NVRKind()]
}

// nvrCameras is Frigate's catalog when the recorder is Frigate.
func (s *Server) nvrCameras(ev *config.EventsConfig) map[string]*frigateCam {
	if ev != nil && ev.NVRKind() != "frigate" {
		return nil
	}
	return s.frigateCameras(ev)
}

type ruleCam struct {
	Name     string
	Selected bool
	Labels   []labelChoice
	Zones    []labelChoice
}

// newRuleView builds the form for a rule on Frigate camera chosen with these labels,
// zones and hours, offering any motion when withMotion.
func newRuleView(cams map[string]*frigateCam, chosen string, labels, zones []string, hours string, withMotion bool) ruleView {
	v := ruleView{FrigateCamera: chosen, Zones: strings.Join(zones, ", "), Labels: labels, When: "any", Motion: withMotion}
	switch {
	case config.LightHoursDark(hours):
		v.When = "dark"
	case hours != "":
		if from, to, err := config.ParseHours(hours); err == nil {
			v.When = "between"
			v.From, v.To = fmt.Sprintf("%02d:%02d", from/60, from%60), fmt.Sprintf("%02d:%02d", to/60, to%60)
		}
	}
	if len(cams) == 0 {
		return v
	}
	names := make([]string, 0, len(cams)+1)
	for n := range cams {
		names = append(names, n)
	}
	if chosen != "" && cams[chosen] == nil {
		names = append(names, chosen)
	}
	slices.Sort(names)
	for _, n := range names {
		var fc frigateCam
		if cams[n] != nil {
			fc = *cams[n]
		}
		rc := ruleCam{Name: n, Selected: n == chosen}
		// Only the chosen camera carries the rule's own choices; another
		// camera starts at person and anywhere.
		var chosenLabels, chosenZones []string
		if rc.Selected {
			chosenLabels, chosenZones = labels, zones
		}
		rc.Labels = lightLabelChoices(fc.labels, chosenLabels, withMotion)
		zs := slices.Clone(fc.zones)
		for _, z := range chosenZones {
			if !slices.Contains(zs, z) {
				zs = append(zs, z)
			}
		}
		slices.Sort(zs)
		for _, z := range zs {
			rc.Zones = append(rc.Zones, labelChoice{Value: z, Name: z, Checked: slices.Contains(chosenZones, z)})
		}
		v.Cameras = append(v.Cameras, rc)
	}
	return v
}

// ruleForm is what a rule form posted.
type ruleForm struct {
	FrigateCamera string
	Labels, Zones []string
	Hours         string
}

// parseRuleForm reads the shared rule fields. Each camera's checkboxes are
// named after it (labels.<camera>, zones.<camera>), so only the chosen
// camera's count, with or without the page's script.
func parseRuleForm(r *http.Request) (ruleForm, error) {
	f := ruleForm{FrigateCamera: strings.TrimSpace(r.FormValue("frigate_camera"))}
	if f.FrigateCamera == "" {
		return f, fmt.Errorf("choose the NVR's camera whose detections it follows")
	}
	// The checkbox form says so in a hidden field: with nothing ticked
	// its checkboxes send nothing at all.
	if r.FormValue("picker") == "1" {
		f.Labels = r.Form["labels."+f.FrigateCamera]
		f.Zones = r.Form["zones."+f.FrigateCamera]
	} else {
		// The text fallback, when Frigate could not be asked.
		f.Labels = r.Form["labels"]
		f.Zones = splitList(r.FormValue("zones"))
	}
	// Person alone is the default and written as nothing, so a rule never
	// saved with labels stays as it was.
	if slices.Equal(f.Labels, []string{"person"}) {
		f.Labels = nil
	}
	var err error
	f.Hours, err = parseRuleHours(r)
	return f, err
}

// parseRuleHours reads the rule's When fields as a *_hours value.
func parseRuleHours(r *http.Request) (string, error) {
	switch when := r.FormValue("when"); when {
	case "", "any":
		return "", nil
	case "dark":
		return "dark", nil
	case "between":
		from, to := strings.TrimSpace(r.FormValue("from")), strings.TrimSpace(r.FormValue("to"))
		if from == "" || to == "" {
			return "", fmt.Errorf("give both times for between")
		}
		h := from + "-" + to
		if _, _, err := config.ParseHours(h); err != nil {
			return "", err
		}
		return h, nil
	default:
		return "", fmt.Errorf("%q is not any, dark or between", when)
	}
}
