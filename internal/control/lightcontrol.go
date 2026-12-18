package control

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/VoltTech21/reostream/internal/config"
)

// Who drives a floodlight: the camera's own trigger, or the NVR through
// light_follows. Both at once is the failure this switch exists to
// prevent: the camera lights for every car while the NVR waits for a
// person. So the switch always moves both halves, the config lines and
// the camera's own mode, together.

// lightControlView is what the Lights page shows of it.
type lightControlView struct {
	Frigate bool
	// Rule is the shared Frigate rule fields; a camera that has never had
	// one is offered the Frigate camera of its own name, when there is
	// one, and "dark".
	Rule    ruleView
	Hold    int
	Summary string
}

func (s *Server) lightControlFor(name string) (lightControlView, bool) {
	if s.opts.ConfigPath == "" {
		return lightControlView{}, false
	}
	cfg, err := config.LoadRaw(s.opts.ConfigPath)
	if err != nil {
		return lightControlView{}, false
	}
	cam, ok := cameraNamed(cfg, name)
	if !ok || cam.Sleeps() {
		return lightControlView{}, false
	}
	v := lightControlView{Frigate: cam.FrigateLights(), Hold: cam.LightHold}
	fcams := s.nvrCameras(cfg.Events)
	follows, hours := cam.LightFollows, cam.LightHours
	if follows == "" {
		follows, hours = defaultFrigateCamera(fcams, cam.Name), "dark"
	}
	v.Rule = newRuleView(fcams, follows, cam.LightLabels, cam.LightZones, hours, true)
	v.Rule.For = "Lights for"
	v.Rule.setNVR(cfg.Events, cam.LightLabels, cam.LightFollows == "")
	if v.Frigate {
		if rules := lightRules([]config.Camera{cam}); len(rules) == 1 {
			v.Summary = describeRule(rules[0])
		}
	}
	return v, true
}

func splitList(s string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		out = append(out, f)
	}
	return out
}

// serveLightControl switches who drives the light, writing the camera's
// config lines and then the camera's own mode: off when the NVR takes it,
// motion when the camera does.
func (s *Server) serveLightControl(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	defer s.lights.forget(name)
	back := "/cameras/" + url.PathEscape(name) + "/settings/lights"
	done := func(f Flash) {
		s.setFlash(w, r, f)
		http.Redirect(w, r, back, http.StatusSeeOther)
	}
	refuse := func(format string, a ...any) {
		done(Flash{Outcome: "refused", Message: name + ": floodlight control refused: " + fmt.Sprintf(format, a...)})
	}
	live, err := s.byName(name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}

	var opt floodlightOption
	cam, note, err := s.editCamera(name, func(cam *config.Camera) error {
		switch r.FormValue("by") {
		case "nvr", "frigate":
			f, err := parseRuleForm(r)
			if err != nil {
				return err
			}
			cam.LightFollows, cam.LightLabels, cam.LightZones = f.FrigateCamera, f.Labels, f.Zones
			hold, err := formSeconds(r.FormValue("hold"), "hold")
			if err != nil {
				return err
			}
			cam.LightHold = hold
			cam.LightHours = f.Hours
			cam.LightControl = ""
			opt, _ = floodlightOptionByValue("off")
		case "camera":
			if cam.LightFollows != "" {
				cam.LightControl = "camera"
			}
			opt, _ = floodlightOptionByValue("motion")
		default:
			return fmt.Errorf("%q is neither camera nor NVR", r.FormValue("by"))
		}
		return nil
	})
	if err != nil {
		refuse("%v", err)
		return
	}

	// The config is the half that matters most and it is in place; the
	// camera's own mode follows it, and a failure there is said plainly
	// rather than undoing the config.
	ctx, cancel := context.WithTimeout(r.Context(), probeTimeout)
	defer cancel()
	who := "the camera's own trigger (on motion)"
	if cam.FrigateLights() {
		who = s.nvrName()
		if rules := lightRules([]config.Camera{cam}); len(rules) == 1 {
			who += " (" + describeRule(rules[0]) + ")"
		}
	}
	f := Flash{Outcome: "confirmed", Message: name + ": floodlight now driven by " + who}
	c, viaBaichuan, err := s.lightWebAPI(live)
	switch {
	case viaBaichuan:
		f.Outcome = "accepted"
		f.Message += fmt.Sprintf(". This camera has no web API, so set its own light to %s in the Reolink app.", opt.Value)
	case err != nil:
		f.Outcome = "accepted"
		f.Message += fmt.Sprintf(", but the camera's own light could not be set to %s: %v. Set it below.", opt.Value, err)
	default:
		err = setFloodlight(ctx, c, live.Channel, opt.Mode, opt.State)
		c.Close()
		if err == nil {
			var got string
			if got, err = s.confirmFloodlight(ctx, live, opt.Value); err == nil && got != opt.Value {
				err = fmt.Errorf("it still reads %s", got)
			}
		}
		if err != nil {
			f.Outcome = "accepted"
			f.Message += fmt.Sprintf(", but the camera's own light was not confirmed at %s: %v.", opt.Value, err)
		} else if opt.Value == "off" {
			f.Message += "; the camera's own trigger is off"
		}
	}
	if note != "" {
		f.Message += " " + note
	}
	done(f)
}

func formSeconds(v, what string) (int, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("the %s is %q, not a number of seconds", what, v)
	}
	return n, nil
}

// editCamera changes one camera's block in the config file through edit,
// validates the whole config as startup would, writes it and applies it.
// LoadRaw, as saveCamera explains: the block is written back, and a "$NAME"
// password must stay a reference.
func (s *Server) editCamera(name string, edit func(*config.Camera) error) (config.Camera, string, error) {
	text, err := loadRawConfig(s.opts.ConfigPath)
	if err != nil {
		return config.Camera{}, "", err
	}
	cfg, err := config.LoadRaw(s.opts.ConfigPath)
	if err != nil {
		return config.Camera{}, "", err
	}
	idx := -1
	for i, c := range cfg.Cameras {
		if c.Name == name {
			idx = i
		}
	}
	if idx < 0 {
		return config.Camera{}, "", fmt.Errorf("%q is not in the config file", name)
	}
	cam := cfg.Cameras[idx]
	if err := edit(&cam); err != nil {
		return config.Camera{}, "", err
	}
	cfg.Cameras[idx] = cam
	if err := cfg.Validate(); err != nil {
		return config.Camera{}, "", err
	}
	newText, err := upsertCameraBlock(text, cam)
	if err != nil {
		return config.Camera{}, "", err
	}
	note, err := s.writeAndApply(newText)
	return cam, note, err
}
