package control

import (
	"fmt"
	"html/template"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"rsc.io/qr"

	"github.com/VoltTech21/reostream/internal/alarms"
	"github.com/VoltTech21/reostream/internal/config"
	"github.com/VoltTech21/reostream/internal/homekit"
)

// HomeKit is the bridge as the page sees it: homekit.Manager.
type HomeKit interface {
	Apply(cfg *config.Config) error
	Status() homekit.Status
	Reset() error
	Alert(camera, kind string, on bool)
}

// SetHomeKit gives the page the HomeKit bridge and applies the config to
// it. Its motion sensors hear the cameras' alerts while it is on.
func (s *Server) SetHomeKit(hk HomeKit) {
	s.hkMu.Lock()
	s.hk = hk
	s.hkMu.Unlock()
	s.syncHomeKit()
}

func (s *Server) homeKit() HomeKit {
	s.hkMu.Lock()
	defer s.hkMu.Unlock()
	return s.hk
}

// syncHomeKit makes the bridge follow the config file, as syncRelay does
// for the alert relay.
func (s *Server) syncHomeKit() {
	hk := s.homeKit()
	if hk == nil {
		return
	}
	cfg, err := config.Load(s.opts.ConfigPath)
	if err != nil {
		return
	}
	if err := hk.Apply(cfg); err != nil {
		log.Printf("homekit: %v", err)
	}
	// The relay runs the cameras' alert connections; with HomeKit off and
	// nothing else to send to, it should not.
	if cfg.HomeKit != nil {
		s.SetAlertListener(func(c alarms.Change) { hk.Alert(c.Camera, c.Kind, c.On) })
	} else {
		s.SetAlertListener(nil)
	}
}

type homeKitPage struct {
	Title   string
	Flash   *Flash
	Status  homekit.Status
	Name    string
	Port    int
	Config  bool // the config has a [homekit] section
	QR      template.HTML
	Default int
	Cameras []homeKitCamera
}

// homeKitCamera is one camera's row in the live view list.
type homeKitCamera struct {
	Name    string
	HasMain bool // runs a main stream, so there is a choice
	HasSub  bool
	Main    bool // homekit_main
	Off     bool // homekit_off
}

func (s *Server) serveHomeKitPage(w http.ResponseWriter, r *http.Request) {
	page := homeKitPage{Title: "HomeKit", Flash: s.takeFlash(r), Default: homekit.DefaultPort}
	if cfg, err := config.LoadRaw(s.opts.ConfigPath); err == nil && cfg.HomeKit != nil {
		page.Config = true
		page.Name, page.Port = cfg.HomeKit.Name, cfg.HomeKit.Port
		for _, c := range cfg.Cameras {
			if c.Sleeps() {
				continue
			}
			page.Cameras = append(page.Cameras, homeKitCamera{
				Name: c.Name, Main: c.HomeKitMain, Off: c.HomeKitOff,
				HasMain: slices.Contains(c.Streams, "main"), HasSub: slices.Contains(c.Streams, "sub"),
			})
		}
	}
	if hk := s.homeKit(); hk != nil {
		page.Status = hk.Status()
		if page.Status.On && !page.Status.Paired {
			page.QR = qrSVG(page.Status.SetupURI)
		}
	}
	s.render(w, r, "homekit.html", page)
}

func (s *Server) saveHomeKitPage(w http.ResponseWriter, r *http.Request) {
	on := r.FormValue("on") == "1"
	name := strings.TrimSpace(r.FormValue("name"))
	port := 0
	if p := strings.TrimSpace(r.FormValue("port")); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			s.setFlash(w, r, Flash{Outcome: "refused", Message: "Not saved: the port is a number from 1 to 65535"})
			http.Redirect(w, r, "/settings/homekit", http.StatusSeeOther)
			return
		}
		port = n
	}
	text, err := loadRawConfig(s.opts.ConfigPath)
	if err == nil {
		var section string
		if on {
			var b strings.Builder
			b.WriteString("[homekit]\n")
			if name != "" {
				fmt.Fprintf(&b, "name = %q\n", name)
			}
			if port != 0 {
				fmt.Fprintf(&b, "port = %d\n", port)
			}
			// A code set in the file by hand is kept; the page never
			// shows a box for it.
			if cfg, err := config.LoadRaw(s.opts.ConfigPath); err == nil && cfg.HomeKit != nil && cfg.HomeKit.Pin != "" {
				fmt.Fprintf(&b, "pin = %q\n", cfg.HomeKit.Pin)
			}
			section = b.String()
		}
		if on || hasSection(text, "homekit") {
			_, err = s.writeAndApply(upsertSection(text, "homekit", section))
		}
	}
	if err != nil {
		s.setFlash(w, r, Flash{Outcome: "refused", Message: "Not saved: " + err.Error()})
	} else {
		s.syncHomeKit()
		s.setFlash(w, r, Flash{Outcome: "confirmed", Message: "Saved"})
	}
	http.Redirect(w, r, "/settings/homekit", http.StatusSeeOther)
}

// saveHomeKitCameras sets each listed camera's homekit_off and homekit_main
// from its boxes. The form lists every camera it showed in "cam", so one
// left unticked is turned off and one added since the page loaded is left
// alone.
func (s *Server) saveHomeKitCameras(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	shown, main, show := r.Form["cam"], r.Form["main"], r.Form["show"]
	text, err := loadRawConfig(s.opts.ConfigPath)
	var cfg *config.Config
	if err == nil {
		cfg, err = config.LoadRaw(s.opts.ConfigPath)
	}
	changed := false
	if err == nil {
		for _, cam := range cfg.Cameras {
			if !slices.Contains(shown, cam.Name) {
				continue
			}
			// A form from before the show boxes (a page left open across an
			// update) sends no "shows", and must not hide every camera.
			wantOff, wantMain := cam.HomeKitOff, cam.HomeKitMain
			if r.FormValue("shows") == "1" {
				wantOff = !slices.Contains(show, cam.Name)
			}
			if slices.Contains(cam.Streams, "main") && slices.Contains(cam.Streams, "sub") {
				wantMain = slices.Contains(main, cam.Name) // otherwise its box is disabled and never sent
			}
			if cam.HomeKitMain == wantMain && cam.HomeKitOff == wantOff {
				continue
			}
			cam.HomeKitMain, cam.HomeKitOff = wantMain, wantOff
			if text, err = upsertCameraBlock(text, cam); err != nil {
				break
			}
			changed = true
		}
	}
	if err == nil && changed {
		_, err = s.writeAndApply(text)
	}
	if err != nil {
		s.setFlash(w, r, Flash{Outcome: "refused", Message: "Not saved: " + err.Error()})
	} else {
		s.syncHomeKit()
		s.setFlash(w, r, Flash{Outcome: "confirmed", Message: "Saved. Close and reopen a camera in the Home app to see the change."})
	}
	http.Redirect(w, r, "/settings/homekit", http.StatusSeeOther)
}

func (s *Server) serveHomeKitReset(w http.ResponseWriter, r *http.Request) {
	hk := s.homeKit()
	switch {
	case r.FormValue("sure") != "1":
		s.setFlash(w, r, Flash{Outcome: "refused", Message: "Not reset: tick the box to confirm"})
	case hk == nil:
		s.setFlash(w, r, Flash{Outcome: "refused", Message: "Not reset: HomeKit is not running"})
	default:
		if err := hk.Reset(); err != nil {
			s.setFlash(w, r, Flash{Outcome: "refused", Message: "Not reset: " + err.Error()})
		} else {
			s.setFlash(w, r, Flash{Outcome: "confirmed", Message: "Reset. Remove the old bridge from the Home app, then add it again with the code below."})
		}
	}
	http.Redirect(w, r, "/settings/homekit", http.StatusSeeOther)
}

func hasSection(text, name string) bool {
	for _, l := range strings.Split(text, "\n") {
		if strings.TrimSpace(l) == "["+name+"]" {
			return true
		}
	}
	return false
}

// qrSVG draws text as a QR code, dark squares on the page's own background.
func qrSVG(text string) template.HTML {
	code, err := qr.Encode(text, qr.M)
	if err != nil {
		return ""
	}
	const quiet = 4
	n := code.Size + 2*quiet
	var b strings.Builder
	fmt.Fprintf(&b, `<svg class="hk-qr" viewBox="0 0 %d %d" role="img" aria-label="HomeKit setup code" shape-rendering="crispEdges"><rect width="%d" height="%d" fill="#fff"/><path fill="#000" d="`, n, n, n, n)
	for y := 0; y < code.Size; y++ {
		for x := 0; x < code.Size; x++ {
			if code.Black(x, y) {
				fmt.Fprintf(&b, "M%d %dh1v1h-1z", x+quiet, y+quiet)
			}
		}
	}
	b.WriteString(`"/></svg>`)
	return template.HTML(b.String())
}
