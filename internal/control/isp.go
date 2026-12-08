package control

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/VoltTech21/reostream/internal/cgi"
)

// Exposure and color: the picture settings the Image group does not carry,
// from the camera's own GetIsp. Every control is drawn from the range the
// camera returns with it (action 1), so a camera that lacks a setting shows
// no control for it and the choices are the camera's own words. Written as
// the camera's own document with one value changed, never a composed one,
// and only when someone changes a control: nothing here writes on its own.
//
// Seen on an E1 fisheye and a Duo floodlight (2026-12-08): exposure
// Auto/LowNoise/Anti-Smearing/Manual, backLight Off/BackLightControl/
// DynamicRangeControl, dayNightThreshold 0-100, gain 1-100, shutter 0-125,
// whiteBalance Auto/Manual with red and blue gain 0-255, nr3d boolean.

type ispSpec struct {
	Key, Label, Help string
}

var ispSpecs = []ispSpec{
	{"dayNightThreshold", "Day and night switch point", "The light level at which Auto day and night switches over, 0 to 100. Leave it alone unless the camera switches too early or too late."},
	{"exposure", "Exposure", "Low noise favours a clean picture in the dark, anti-smearing a sharp one of moving things. Manual uses the gain and shutter limits below."},
	{"gain.min", "Gain, least", ""},
	{"gain.max", "Gain, most", "Lower keeps night pictures cleaner and darker."},
	{"shutter.min", "Shutter, least", ""},
	{"shutter.max", "Shutter, most", "Lower keeps moving things sharper at night."},
	{"backLight", "Backlight", "For a bright background: backlight control brightens the subject, dynamic range control evens out the whole picture."},
	{"blc", "Backlight level", "With backlight control on."},
	{"drc", "Dynamic range level", "With dynamic range control on."},
	{"whiteBalance", "White balance", "Manual uses the red and blue gains below."},
	{"redGain", "Red gain", "With white balance on manual."},
	{"blueGain", "Blue gain", "With white balance on manual."},
	{"nr3d", "3D noise reduction", "Smooths grain across frames; off can sharpen motion at night."},
}

type ispControl struct {
	Key, Label, Help string
	Kind             string // choice, number or toggle
	Choices          []string
	Min, Max         int
	Value, Initial   string
}

type ispPage struct {
	Have     bool
	Err      string
	Controls []ispControl
}

func ispLookup(doc map[string]any, key string) (any, bool) {
	var cur any = doc
	for _, part := range strings.Split(key, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		if cur, ok = m[part]; !ok {
			return nil, false
		}
	}
	return cur, true
}

func ispSet(doc map[string]any, key string, v any) {
	parts := strings.Split(key, ".")
	m := doc
	for _, p := range parts[:len(parts)-1] {
		next, ok := m[p].(map[string]any)
		if !ok {
			return
		}
		m = next
	}
	m[parts[len(parts)-1]] = v
}

func ispText(v any) string {
	switch x := v.(type) {
	case float64:
		return strconv.Itoa(int(x))
	case string:
		return x
	case nil:
		return ""
	}
	return fmt.Sprint(v)
}

// ispDocs reads GetIsp: the value, the factory values and the ranges, each
// the Isp document.
func ispDocs(ctx context.Context, c *cgi.Client, channel int) (value, initial, rng map[string]any, err error) {
	v, i, r, err := c.Get(ctx, "GetIsp", channel)
	if err != nil {
		return nil, nil, nil, err
	}
	unwrap := func(raw json.RawMessage) map[string]any {
		var d struct {
			Isp map[string]any `json:"Isp"`
		}
		if json.Unmarshal(raw, &d) != nil {
			return nil
		}
		return d.Isp
	}
	value, initial, rng = unwrap(v), unwrap(i), unwrap(r)
	if value == nil || rng == nil {
		return nil, nil, nil, fmt.Errorf("GetIsp carried no Isp value and range")
	}
	return value, initial, rng, nil
}

// ispControlFor is spec as this camera offers it, or false when the camera
// gives it no range.
func ispControlFor(spec ispSpec, value, initial, rng map[string]any) (ispControl, bool) {
	r, ok := ispLookup(rng, spec.Key)
	if !ok {
		return ispControl{}, false
	}
	cur, ok := ispLookup(value, spec.Key)
	if !ok {
		return ispControl{}, false
	}
	c := ispControl{Key: spec.Key, Label: spec.Label, Help: spec.Help, Value: ispText(cur)}
	if init, ok := ispLookup(initial, spec.Key); ok {
		c.Initial = ispText(init)
	}
	// Gain and shutter come as {min, max} pairs, and their range is one
	// {min, max} for the pair: the bounds both ends move within.
	if _, isNum := r.(float64); isNum {
		if base, _, ok := strings.Cut(spec.Key, "."); ok {
			if pr, ok := ispLookup(rng, base); ok {
				r = pr
			}
		}
	}
	switch x := r.(type) {
	case []any:
		c.Kind = "choice"
		for _, o := range x {
			c.Choices = append(c.Choices, ispText(o))
		}
	case map[string]any:
		lo, ok1 := x["min"].(float64)
		hi, ok2 := x["max"].(float64)
		if !ok1 || !ok2 {
			return ispControl{}, false
		}
		c.Kind, c.Min, c.Max = "number", int(lo), int(hi)
	case string:
		if x != "boolean" {
			return ispControl{}, false
		}
		c.Kind = "toggle"
	default:
		return ispControl{}, false
	}
	return c, true
}

func readISPPage(ctx context.Context, c *cgi.Client, channel int) ispPage {
	value, initial, rng, err := ispDocs(ctx, c, channel)
	if err != nil {
		return ispPage{Err: fmt.Sprintf("could not read exposure and color: %v", err)}
	}
	p := ispPage{Have: true}
	for _, spec := range ispSpecs {
		if ctl, ok := ispControlFor(spec, value, initial, rng); ok {
			p.Controls = append(p.Controls, ctl)
		}
	}
	return p
}

// ispValue checks a posted value against the camera's range and returns it
// typed as the camera wants it back.
func ispValue(ctl ispControl, text string) (any, error) {
	text = strings.TrimSpace(text)
	switch ctl.Kind {
	case "choice":
		for _, o := range ctl.Choices {
			if o == text {
				return o, nil
			}
		}
		return nil, fmt.Errorf("%q is not one of %s", text, strings.Join(ctl.Choices, ", "))
	case "number":
		n, err := strconv.Atoi(text)
		if err != nil || n < ctl.Min || n > ctl.Max {
			return nil, fmt.Errorf("%q is not a number from %d to %d", text, ctl.Min, ctl.Max)
		}
		return n, nil
	case "toggle":
		if text == "1" || text == "0" {
			n, _ := strconv.Atoi(text)
			return n, nil
		}
		return nil, fmt.Errorf("%q is not on or off", text)
	}
	return nil, fmt.Errorf("%s cannot be set here", ctl.Label)
}

// serveApplyISP writes one exposure and color value: read the camera's own
// document, change that one value, write it back, read it again.
func (s *Server) serveApplyISP(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	cam, err := s.byName(name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	key := r.FormValue("key")
	var spec ispSpec
	for _, sp := range ispSpecs {
		if sp.Key == key {
			spec = sp
		}
	}
	back := "/cameras/" + url.PathEscape(name) + "/settings/image"
	done := func(res WriteResult) {
		s.setFlash(w, r, flashFor(name+": "+strings.ToLower(spec.Label), res))
		http.Redirect(w, r, back, http.StatusSeeOther)
	}
	refused := func(err error) { done(WriteResult{Outcome: "refused", Detail: err.Error()}) }
	if spec.Key == "" {
		http.Error(w, fmt.Sprintf("%q is not an exposure and color setting", key), http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), probeTimeout)
	defer cancel()
	c, err := s.cgiDial(cam)
	if err != nil {
		refused(err)
		return
	}
	defer c.Close()
	value, initial, rng, err := ispDocs(ctx, c, cam.Channel)
	if err != nil {
		refused(err)
		return
	}
	ctl, ok := ispControlFor(spec, value, initial, rng)
	if !ok {
		refused(fmt.Errorf("this camera does not offer it"))
		return
	}
	v, err := ispValue(ctl, r.FormValue("value"))
	if err != nil {
		refused(err)
		return
	}
	// A least above a most is refused by some cameras and silently swapped
	// by others; neither is what was asked.
	if base, side, ok := strings.Cut(key, "."); ok {
		other := base + ".max"
		if side == "max" {
			other = base + ".min"
		}
		if o, ok := ispLookup(value, other); ok {
			n, on := v.(int), int(o.(float64))
			if (side == "min" && n > on) || (side == "max" && n < on) {
				refused(fmt.Errorf("the least would be above the most (%s is %d)", other, on))
				return
			}
		}
	}
	before := ctl.Value
	ispSet(value, key, v)
	value["channel"] = cam.Channel
	if err := c.Set(ctx, "SetIsp", map[string]any{"Isp": value}); err != nil {
		refused(err)
		return
	}
	after, _, _, err := ispDocs(ctx, c, cam.Channel)
	res := WriteResult{Before: []byte(before)}
	if err != nil {
		res.Outcome, res.Detail = "accepted", fmt.Sprintf("the camera took it, but reading it back failed: %v", err)
	} else if got, _ := ispLookup(after, key); ispText(got) != ispText(v) {
		res.Outcome, res.Detail = "accepted", fmt.Sprintf("the camera answered success but reads %s", ispText(got))
	} else {
		res.Outcome, res.After = "confirmed", []byte(ispText(v))
	}
	f := flashFor(name+": "+strings.ToLower(spec.Label), res)
	if before != "" {
		f.UndoAction = "/cameras/" + name + "/isp"
		f.UndoParam = "value"
		f.UndoValue = before
		f.UndoHidden = map[string]string{"key": key}
	}
	s.setFlash(w, r, f)
	http.Redirect(w, r, back, http.StatusSeeOther)
}
