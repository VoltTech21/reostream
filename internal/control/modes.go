package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/VoltTech21/reostream/internal/config"
	"github.com/VoltTech21/reostream/internal/mqtt"
)

// Modes: Home, Away, Night or any name, each a set of switches turned on
// or off on its cameras in one go, from the Modes page, MQTT or Home
// Assistant's select. Kept beside the config in modes.json, not in the
// config: they are edited on the page and hold no secrets.

// modeSwitches are what a mode can set, in the page's order. Each but
// "sound" is a curated field on the camera, written as the camera's page
// writes it; "sound" pauses or resumes reostream's own Sound on detection.
var modeSwitches = []struct{ Key, Label, XPath string }{
	{"push", "Push notifications", "PushTask/enable"},
	{"siren", "Siren on detection", "AudioTask/enable"},
	{"record", "Record to SD card", "Record/enable"},
	{"email", "Email alerts", "EmailTask/enable"},
	{"ftp", "Upload to FTP", "FtpTask/enable"},
	{"sound", "reostream's sound on detection", ""},
}

type mode struct {
	Name string `json:"name"`
	// Cameras the mode sets; empty is every camera.
	Cameras []string `json:"cameras,omitempty"`
	// Set holds the switches this mode turns on (true) or off (false);
	// one not listed is left as it is.
	Set map[string]bool `json:"set"`
}

type modeFile struct {
	Modes   []mode `json:"modes"`
	Current string `json:"current,omitempty"`
}

type modeStore struct {
	mu sync.Mutex
	// applying serializes runs: two modes at once would race on the same
	// camera's blocks.
	applying sync.Mutex
}

func (s *Server) modesPath() string {
	return filepath.Join(filepath.Dir(s.opts.ConfigPath), "modes.json")
}

func (s *Server) loadModes() modeFile {
	s.modes.mu.Lock()
	defer s.modes.mu.Unlock()
	var f modeFile
	if b, err := os.ReadFile(s.modesPath()); err == nil {
		_ = json.Unmarshal(b, &f)
	}
	return f
}

func (s *Server) saveModes(f modeFile) error {
	s.modes.mu.Lock()
	defer s.modes.mu.Unlock()
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.modesPath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.modesPath())
}

func (f modeFile) named(name string) (mode, bool) {
	for _, m := range f.Modes {
		if strings.EqualFold(m.Name, name) {
			return m, true
		}
	}
	return mode{}, false
}

func modeName(s string) (string, error) {
	n, err := replyName(s)
	if err != nil {
		return "", errors.New("give the mode a name, in letters and digits")
	}
	return n, nil
}

// modeSetter turns one switch on one camera on or off. errNoSwitch is a
// camera without it, which is skipped rather than failed.
type modeSetter func(ctx context.Context, cam Camera, key string, on bool) error

var errNoSwitch = errors.New("does not have it")

// applyMode sets m's switches on its cameras, the cameras at once and each
// camera's switches in turn. It reports one line per camera that did not
// take everything.
func applyMode(ctx context.Context, m mode, cams []Camera, set modeSetter) []string {
	var targets []Camera
	for _, c := range cams {
		if len(m.Cameras) == 0 || slices.Contains(m.Cameras, c.Name) {
			targets = append(targets, c)
		}
	}
	var keys []string
	for _, sw := range modeSwitches {
		if _, ok := m.Set[sw.Key]; ok {
			keys = append(keys, sw.Key)
		}
	}
	problems := make([]string, len(targets))
	var wg sync.WaitGroup
	for i, c := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var bad []string
			for _, k := range keys {
				err := set(ctx, c, k, m.Set[k])
				if err != nil && !errors.Is(err, errNoSwitch) {
					bad = append(bad, k+": "+err.Error())
				}
			}
			if len(bad) > 0 {
				problems[i] = c.Name + " (" + strings.Join(bad, "; ") + ")"
			}
		}()
	}
	wg.Wait()
	var out []string
	for _, p := range problems {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// setModeSwitch is the real modeSetter.
func (s *Server) setModeSwitch(ctx context.Context, cam Camera, key string, on bool) error {
	if key == "sound" {
		raw, err := config.LoadRaw(s.opts.ConfigPath)
		if err != nil {
			return err
		}
		c, ok := cameraNamed(raw, cam.Name)
		if !ok || (c.SoundFollows == "" && c.SoundBy == "") {
			return errNoSwitch
		}
		want := "camera"
		if on {
			want = ""
		}
		if c.SoundControl == want {
			return nil
		}
		_, _, err = s.editCamera(cam.Name, func(c *config.Camera) error {
			c.SoundControl = want
			return nil
		})
		return err
	}
	xpath := ""
	for _, sw := range modeSwitches {
		if sw.Key == key {
			xpath = sw.XPath
		}
	}
	var group *Group
	for _, g := range groups() {
		for _, f := range g.Fields {
			if f.XPath == xpath {
				g := g
				group = &g
			}
		}
	}
	if group == nil {
		return fmt.Errorf("no setting %q", key)
	}
	cctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	conn, err := s.dial(cctx, cam)
	if err != nil {
		return fmt.Errorf("could not connect")
	}
	pair, doc, why := resolveGroupBlock(cctx, conn, *group)
	conn.Close()
	if why != "" {
		return errNoSwitch
	}
	cur, ok := fieldValue(doc, xpath)
	if !ok {
		return errNoSwitch
	}
	want := "0"
	if on {
		want = "1"
	}
	if strings.TrimSpace(cur) == want {
		return nil
	}
	body, err := setField(doc, xpath, want)
	if err != nil {
		return errNoSwitch
	}
	res, err := s.writeBlockWith(cctx, cam, pair.Set, body, true, blockRequest(pair.Name, cam.Channel))
	if err != nil {
		return err
	}
	if res.Outcome == "refused" {
		return fmt.Errorf("refused: %s", res.Detail)
	}
	return nil
}

// runMode applies the named mode and makes it current. Each run is
// logged, and Home Assistant told, whatever came of it.
func (s *Server) runMode(ctx context.Context, name, by string) (mode, []string, error) {
	f := s.loadModes()
	m, ok := f.named(name)
	if !ok {
		return mode{}, nil, fmt.Errorf("no mode named %q", name)
	}
	s.modes.applying.Lock()
	defer s.modes.applying.Unlock()
	cams, err := s.fleet()
	if err != nil {
		return m, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	problems := applyMode(ctx, m, cams, s.setModeSwitch)
	f = s.loadModes()
	f.Current = m.Name
	if err := s.saveModes(f); err != nil {
		log.Printf("control: modes: %v", err)
	}
	if len(problems) > 0 {
		log.Printf("control: mode %s (%s): not all set: %s", m.Name, by, strings.Join(problems, "; "))
	} else {
		log.Printf("control: mode %s (%s): set", m.Name, by)
	}
	s.publishMode(m.Name)
	return m, problems, nil
}

func modeStateTopic(prefix string) string   { return prefix + "/mode" }
func modeCommandTopic(prefix string) string { return prefix + "/mode/set" }

func (s *Server) publishMode(name string) {
	s.relay.mu.Lock()
	mq, prefix := s.relay.mq, s.relay.prefix
	s.relay.mu.Unlock()
	if mq != nil {
		mq.Publish(modeStateTopic(prefix), []byte(name), 0, true)
	}
}

// listenModes takes a mode's name on <prefix>/mode/set.
func (s *Server) listenModes(ctx context.Context, ev config.EventsConfig, prefix string) {
	if len(s.loadModes().Modes) == 0 {
		return
	}
	go mqtt.Subscribe(ctx, mqtt.SubscribeOptions{
		Addr: ev.MQTT, ClientID: motionClientID(), User: ev.MQTTUser, Pass: ev.MQTTPassword,
		SkipRetained: true,
		OnError:      func(err error) { log.Printf("control: mode topic: %v", err) },
	}, []string{modeCommandTopic(prefix)}, func(_ string, payload []byte) {
		go func() {
			if _, _, err := s.runMode(ctx, strings.TrimSpace(string(payload)), "mqtt"); err != nil {
				log.Printf("control: mode from mqtt: %v", err)
			}
		}()
	})
}

// haModeConfig is Home Assistant's select for the modes.
func haModeConfig(prefix, version string, f modeFile) (discoveryMessage, bool) {
	if len(f.Modes) == 0 {
		return discoveryMessage{}, false
	}
	var names []string
	for _, m := range f.Modes {
		names = append(names, m.Name)
	}
	node := haUpdateNode(prefix)
	doc := map[string]any{
		"name":                  "Mode",
		"unique_id":             node + "_mode",
		"state_topic":           modeStateTopic(prefix),
		"command_topic":         modeCommandTopic(prefix),
		"options":               names,
		"icon":                  "mdi:shield-home",
		"availability_topic":    haStatusTopic(prefix),
		"payload_available":     "online",
		"payload_not_available": "offline",
		"device": map[string]any{
			"identifiers":  []string{node},
			"name":         "reostream",
			"manufacturer": "reostream",
			"sw_version":   version,
		},
	}
	b, _ := json.Marshal(doc)
	return discoveryMessage{Topic: haDiscoveryPrefix + "/select/" + node + "/mode/config", Payload: b}, true
}

type modeView struct {
	Name     string
	Current  bool
	All      bool
	Cameras  map[string]bool
	Switches []modeSwitchView
}

type modeSwitchView struct {
	Key, Label string
	// State is "on", "off" or "" (leave).
	State string
}

func viewMode(m mode, current string) modeView {
	v := modeView{Name: m.Name, Current: strings.EqualFold(m.Name, current), All: len(m.Cameras) == 0, Cameras: map[string]bool{}}
	for _, c := range m.Cameras {
		v.Cameras[c] = true
	}
	for _, sw := range modeSwitches {
		st := ""
		if on, ok := m.Set[sw.Key]; ok {
			st = onOff(on)
		}
		v.Switches = append(v.Switches, modeSwitchView{Key: sw.Key, Label: sw.Label, State: st})
	}
	return v
}

func (s *Server) serveModesPage(w http.ResponseWriter, r *http.Request) {
	f := s.loadModes()
	var views []modeView
	for _, m := range f.Modes {
		views = append(views, viewMode(m, f.Current))
	}
	cams, _ := s.fleet()
	var names []string
	for _, c := range cams {
		names = append(names, c.Name)
	}
	sort.Strings(names)
	blank := viewMode(mode{}, "")
	s.render(w, r, "modes.html", struct {
		Title   string
		Modes   []modeView
		New     modeView
		Cameras []string
	}{Title: "Modes", Modes: views, New: blank, Cameras: names})
}

// serveModeSave adds a mode or replaces the one of that name.
func (s *Server) serveModeSave(w http.ResponseWriter, r *http.Request) {
	done := func(f Flash) {
		s.setFlash(w, r, f)
		http.Redirect(w, r, "/modes", http.StatusSeeOther)
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	name, err := modeName(r.FormValue("name"))
	if err != nil {
		done(Flash{Outcome: "refused", Message: err.Error()})
		return
	}
	m := mode{Name: name, Set: map[string]bool{}}
	if r.FormValue("all") != "1" {
		m.Cameras = r.Form["cam"]
		if len(m.Cameras) == 0 {
			done(Flash{Outcome: "refused", Message: name + ": tick All or at least one camera."})
			return
		}
	}
	for _, sw := range modeSwitches {
		switch r.FormValue("sw." + sw.Key) {
		case "on":
			m.Set[sw.Key] = true
		case "off":
			m.Set[sw.Key] = false
		}
	}
	if len(m.Set) == 0 {
		done(Flash{Outcome: "refused", Message: name + ": set at least one switch on or off."})
		return
	}
	f := s.loadModes()
	was := r.FormValue("was")
	replaced := false
	for i, old := range f.Modes {
		if strings.EqualFold(old.Name, was) || strings.EqualFold(old.Name, name) {
			if !replaced {
				f.Modes[i] = m
				replaced = true
			} else {
				f.Modes = slices.Delete(f.Modes, i, i+1)
			}
			break
		}
	}
	if !replaced {
		f.Modes = append(f.Modes, m)
	}
	if err := s.saveModes(f); err != nil {
		done(Flash{Outcome: "refused", Message: err.Error()})
		return
	}
	go s.syncRelay()
	done(Flash{Outcome: "confirmed", Message: "Mode " + name + " saved. Apply it to set the cameras."})
}

func (s *Server) serveModeDelete(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	f := s.loadModes()
	name := r.FormValue("name")
	f.Modes = slices.DeleteFunc(f.Modes, func(m mode) bool { return strings.EqualFold(m.Name, name) })
	if strings.EqualFold(f.Current, name) {
		f.Current = ""
	}
	if err := s.saveModes(f); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	go s.syncRelay()
	s.setFlash(w, r, Flash{Outcome: "confirmed", Message: "Mode " + name + " deleted."})
	http.Redirect(w, r, "/modes", http.StatusSeeOther)
}

func (s *Server) serveModeApply(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	m, problems, err := s.runMode(r.Context(), r.FormValue("name"), "the page")
	f := Flash{Outcome: "confirmed", Message: "Mode " + m.Name + " is on: every camera set."}
	switch {
	case err != nil:
		f = Flash{Outcome: "refused", Message: err.Error()}
	case len(problems) > 0:
		f = Flash{Outcome: "accepted", Message: "Mode " + m.Name + " is on, but not everything was set: " + strings.Join(problems, "; ")}
	}
	s.setFlash(w, r, f)
	http.Redirect(w, r, "/modes", http.StatusSeeOther)
}
