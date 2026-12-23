package control

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/VoltTech21/reostream/internal/config"
)

// The Audio page's "Sound on detection": who sounds the speaker, the
// camera's own siren on its own detection or reostream playing the clip on
// the NVR's, and the clip itself. As with the light, the switch moves both
// halves together: the sound_* lines and the camera's siren on detection,
// off when the NVR takes it and on when the camera does.

type soundControlView struct {
	Frigate bool
	// By is "camera" (its own siren), "self" (the clips, on the camera's
	// own detection) or "nvr".
	By         string
	SelfLabels []labelChoice
	Clips      []labelChoice
	Order      string
	After      int
	Rule       ruleView
	Cooldown   int
	Summary    string
	// ClipSeconds is the saved clip's length, 0 when there is none.
	ClipSeconds float64
}

func (s *Server) soundControlFor(name string) (soundControlView, bool) {
	if s.opts.ConfigPath == "" {
		return soundControlView{}, false
	}
	cfg, err := config.LoadRaw(s.opts.ConfigPath)
	if err != nil {
		return soundControlView{}, false
	}
	cam, ok := cameraNamed(cfg, name)
	if !ok || cam.Sleeps() {
		return soundControlView{}, false
	}
	v := soundControlView{Frigate: cam.FrigateSound(), Cooldown: cam.SoundCooldown, Order: cam.SoundOrder, After: cam.SoundAfter, By: "camera"}
	switch {
	case cam.CameraSound():
		v.By = "self"
	case v.Frigate:
		v.By = "nvr"
	}
	if v.Order == "" {
		v.Order = "rotate"
	}
	labels := cam.SoundLabels
	if len(labels) == 0 {
		labels = []string{"person"}
	}
	for _, l := range []struct{ name, value string }{{"person", "person"}, {"vehicle", "car"}, {"animal", "animal"}, {"package", "package"}} {
		v.SelfLabels = append(v.SelfLabels, labelChoice{Name: l.name, Value: l.value, Checked: slices.Contains(labels, l.value)})
	}
	clips := cam.SoundClips
	if len(clips) == 0 {
		clips = []string{config.SoundClip}
	}
	v.Clips = append(v.Clips, labelChoice{Name: "the clip", Value: config.SoundClip, Checked: slices.Contains(clips, config.SoundClip)})
	for _, rep := range s.replies(name) {
		v.Clips = append(v.Clips, labelChoice{Name: rep.Name, Value: rep.Name, Checked: slices.Contains(clips, rep.Name)})
	}
	fcams := s.nvrCameras(cfg.Events)
	follows, hours := cam.SoundFollows, cam.SoundHours
	if follows == "" {
		follows, hours = defaultFrigateCamera(fcams, cam.Name), "dark"
	}
	v.Rule = newRuleView(fcams, follows, cam.SoundLabels, cam.SoundZones, hours, false)
	v.Rule.For = "Plays for"
	v.Rule.setNVR(cfg.Events, cam.SoundLabels, cam.SoundFollows == "")
	if v.By != "camera" {
		if rules := soundRules([]config.Camera{cam}); len(rules) == 1 {
			v.Summary = describeSoundRule(rules[0])
		}
	}
	if fi, err := os.Stat(s.clipPath(name)); err == nil {
		v.ClipSeconds = float64(fi.Size()/2) / clipRate
	}
	return v, true
}

func jsonReply(w http.ResponseWriter, ok bool, detail string) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"ok": ok, "detail": detail})
}

// serveClip saves the clip the page decoded: 16 kHz mono 16-bit PCM, up to
// clipMax. Written beside and renamed over, so a play never reads half a
// file.
func (s *Server) serveClip(w http.ResponseWriter, r *http.Request) {
	cam, err := s.byName(r.PathValue("name"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	limit := int64(clipMax.Seconds()) * clipRate * 2
	raw, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil || len(raw) < 2 || len(raw)%2 != 0 {
		jsonReply(w, false, "the clip did not arrive whole")
		return
	}
	if int64(len(raw)) > limit {
		jsonReply(w, false, fmt.Sprintf("a clip is at most %d seconds", int(clipMax.Seconds())))
		return
	}
	path := s.clipPath(cam.Name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		jsonReply(w, false, err.Error())
		return
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		jsonReply(w, false, err.Error())
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		jsonReply(w, false, err.Error())
		return
	}
	jsonReply(w, true, fmt.Sprintf("saved, %.1f seconds", float64(len(raw)/2)/clipRate))
}

// serveClipTest plays the saved clip now, answering once it has played.
func (s *Server) serveClipTest(w http.ResponseWriter, r *http.Request) {
	cam, err := s.byName(r.PathValue("name"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), clipMax+15*time.Second)
	defer cancel()
	if err := s.playClip(ctx, cam); err != nil {
		if errors.Is(err, errClipBusy) {
			jsonReply(w, false, "the speaker is in use; try again when it is free")
			return
		}
		jsonReply(w, false, err.Error())
		return
	}
	jsonReply(w, true, "played")
}

// serveSoundPreview plays a sound the page has not saved through the
// speaker over talk: a recording or a file, heard from the camera before
// Upload replaces the siren with it. Nothing is stored and nothing on the
// camera changes. Its loudness follows the talk gain, not the siren's
// volume.
func (s *Server) serveSoundPreview(w http.ResponseWriter, r *http.Request) {
	cam, err := s.byName(r.PathValue("name"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	limit := int(clipMax/time.Second) * clipRate * 2
	raw, err := io.ReadAll(io.LimitReader(r.Body, int64(limit)+1))
	if err != nil || len(raw) < 2 || len(raw)%2 != 0 {
		jsonReply(w, false, "the sound did not arrive whole")
		return
	}
	if len(raw) > limit {
		jsonReply(w, false, "a preview is at most 30 seconds")
		return
	}
	pcm := make([]int16, len(raw)/2)
	for i := range pcm {
		pcm[i] = int16(binary.LittleEndian.Uint16(raw[2*i:]))
	}
	ctx, cancel := context.WithTimeout(r.Context(), clipMax+15*time.Second)
	defer cancel()
	if err := s.playSamples(ctx, cam, pcm); err != nil {
		if errors.Is(err, errClipBusy) {
			jsonReply(w, false, "the speaker is in use; try again when it is free")
			return
		}
		jsonReply(w, false, err.Error())
		return
	}
	jsonReply(w, true, "played")
}

// serveSoundControl switches who sounds the speaker.
func (s *Server) serveSoundControl(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	back := "/cameras/" + url.PathEscape(name) + "/settings/audio"
	done := func(f Flash) {
		s.setFlash(w, r, f)
		http.Redirect(w, r, back, http.StatusSeeOther)
	}
	refuse := func(format string, a ...any) {
		done(Flash{Outcome: "refused", Message: name + ": sound on detection refused: " + fmt.Sprintf(format, a...)})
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
	var sirenOn bool
	cam, note, err := s.editCamera(name, func(cam *config.Camera) error {
		play := func() error {
			cd, err := formSeconds(r.FormValue("cooldown"), "cooldown")
			if err != nil {
				return err
			}
			after, err := formSeconds(r.FormValue("after"), "keep playing")
			if err != nil {
				return err
			}
			clips := r.Form["clips"]
			if slices.Equal(clips, []string{config.SoundClip}) {
				clips = nil
			}
			order := r.FormValue("order")
			if order == "rotate" {
				order = ""
			}
			cam.SoundCooldown, cam.SoundAfter, cam.SoundClips, cam.SoundOrder = cd, after, clips, order
			cam.SoundControl = ""
			return nil
		}
		switch r.FormValue("by") {
		case "self":
			hours, err := parseRuleHours(r)
			if err != nil {
				return err
			}
			labels := r.Form["self_labels"]
			if slices.Equal(labels, []string{"person"}) {
				labels = nil
			}
			// sound_follows and its zones stay, for switching back.
			cam.SoundBy, cam.SoundLabels, cam.SoundHours = "camera", labels, hours
			if err := play(); err != nil {
				return err
			}
		case "nvr", "frigate":
			f, err := parseRuleForm(r)
			if err != nil {
				return err
			}
			cam.SoundFollows, cam.SoundLabels, cam.SoundZones = f.FrigateCamera, f.Labels, f.Zones
			cam.SoundHours = f.Hours
			cam.SoundBy = ""
			if err := play(); err != nil {
				return err
			}
		case "camera":
			if cam.SoundFollows != "" || cam.SoundBy != "" {
				cam.SoundControl = "camera"
			}
			sirenOn = true
		default:
			return fmt.Errorf("%q is neither camera nor NVR", r.FormValue("by"))
		}
		return nil
	})
	if err != nil {
		refuse("%v", err)
		return
	}

	who := "the camera's own siren on its own detection"
	if cam.FrigateSound() || cam.CameraSound() {
		who = "reostream's clips, on " + s.nvrName() + "'s detections"
		if cam.CameraSound() {
			who = "reostream's clips, on the camera's own detections"
		}
		if rules := soundRules([]config.Camera{cam}); len(rules) == 1 {
			who += " (" + describeSoundRule(rules[0]) + ")"
		}
	}
	f := Flash{Outcome: "confirmed", Message: name + ": sound on detection is now " + who}
	ctx, cancel := context.WithTimeout(r.Context(), probeTimeout)
	defer cancel()
	res, err := s.setSirenOnDetection(ctx, live, sirenOn)
	if err == nil && res.Outcome != "confirmed" {
		err = fmt.Errorf("%s", res.Detail)
	}
	if err != nil {
		f.Outcome = "accepted"
		f.Message += fmt.Sprintf(", but the camera's own siren on detection was not confirmed %s: %v. Set it below.", onOff(sirenOn), err)
	} else if !sirenOn {
		f.Message += "; the camera's own siren on detection is off"
	}
	if (cam.FrigateSound() || cam.CameraSound()) && (len(cam.SoundClips) == 0 || slices.Contains(cam.SoundClips, config.SoundClip)) {
		if _, err := os.Stat(s.clipPath(name)); err != nil {
			f.Message += ". No clip is saved yet: upload one below."
		}
	}
	if note != "" {
		f.Message += " " + note
	}
	done(f)
}
