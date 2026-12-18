package control

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/VoltTech21/reostream/internal/baichuan"
)

// ptzFacts is what ONVIF needs to know about a PTZ camera without asking
// it: Frigate reads profiles and presets once, when it starts, and a
// battery camera must not be woken for that. Kept in <config dir>/ptz/
// and refreshed whenever reostream talks to the camera anyway.
type ptzFacts struct {
	PanTilt bool `json:"pan_tilt"`
	Zoom    bool `json:"zoom"`
	ZoomMin int  `json:"zoom_min"`
	ZoomMax int  `json:"zoom_max"`
	// Location3D is the camera taking a box to centre on (msg 445).
	Location3D bool              `json:"location_3d"`
	Presets    []baichuan.Preset `json:"presets"`
	Hardware   string            `json:"hardware,omitempty"`
	Read       time.Time         `json:"read"`
}

// has3DFirmware is the firmware whose 3D location was confirmed
// (docs/design/onvif-ptz.md), for a camera whose web API is off and so
// cannot list supportPtz3DLocation.
var has3DFirmware = map[string]bool{"IPC_523SD10": true, "IPC_NT2NA48MPSD12": true}

// location3D reads supportPtz3DLocation from a GetAbility answer, or with
// none, goes by the firmware.
func location3D(ability []byte, hardware string) bool {
	if len(ability) > 0 {
		var tree any
		if json.Unmarshal(ability, &tree) == nil {
			if v, ok := findKey(tree, "supportPtz3DLocation"); ok {
				m, _ := v.(map[string]any)
				ver, _ := m["ver"].(float64)
				return ver >= 1
			}
		}
	}
	return has3DFirmware[hardware]
}

func findKey(v any, key string) (any, bool) {
	switch t := v.(type) {
	case map[string]any:
		if x, ok := t[key]; ok {
			return x, true
		}
		for _, x := range t {
			if r, ok := findKey(x, key); ok {
				return r, true
			}
		}
	case []any:
		for _, x := range t {
			if r, ok := findKey(x, key); ok {
				return r, true
			}
		}
	}
	return nil, false
}

func (s *Server) ptzFactsDir() string {
	return filepath.Join(filepath.Dir(s.opts.ConfigPath), "ptz")
}

func ptzFactsFile(name string) string {
	return strings.NewReplacer("/", "_", "\\", "_", "..", "_").Replace(name) + ".json"
}

// ptzFactsFor is what was last learned about the camera called name, from
// memory or from its file.
func (s *Server) ptzFactsFor(name string) (ptzFacts, bool) {
	s.ptzFactsMu.Lock()
	defer s.ptzFactsMu.Unlock()
	if f, ok := s.ptzFactsMem[name]; ok {
		return f, true
	}
	b, err := os.ReadFile(filepath.Join(s.ptzFactsDir(), ptzFactsFile(name)))
	if err != nil {
		return ptzFacts{}, false
	}
	var f ptzFacts
	if json.Unmarshal(b, &f) != nil {
		return ptzFacts{}, false
	}
	if s.ptzFactsMem == nil {
		s.ptzFactsMem = map[string]ptzFacts{}
	}
	s.ptzFactsMem[name] = f
	return f, true
}

// savePtzFacts keeps f for name, in memory and on disk.
func (s *Server) savePtzFacts(name string, f ptzFacts) error {
	s.ptzFactsMu.Lock()
	defer s.ptzFactsMu.Unlock()
	if s.ptzFactsMem == nil {
		s.ptzFactsMem = map[string]ptzFacts{}
	}
	s.ptzFactsMem[name] = f
	dir := s.ptzFactsDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".ptz-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	tmp.Close()
	return os.Rename(tmp.Name(), filepath.Join(dir, ptzFactsFile(name)))
}

// learnPtzFacts reads the camera's PTZ facts over conn (already open, so a
// battery camera is already awake) and keeps them. The ability list comes
// over the web API when it answers.
func (s *Server) learnPtzFacts(ctx context.Context, cam Camera, conn *baichuan.Conn) (ptzFacts, error) {
	var f ptzFacts
	sup, err := baichuan.GetSupport(ctx, conn)
	if err != nil {
		return f, fmt.Errorf("ptz facts: %w", err)
	}
	f.PanTilt = sup.HasPTZ()
	if lo, hi, _, err := conn.PtzZoomRange(ctx); err == nil && hi > lo {
		f.Zoom, f.ZoomMin, f.ZoomMax = true, lo, hi
	}
	if !f.PanTilt && !f.Zoom {
		return f, nil
	}
	if ps, _, err := conn.PtzPresets(ctx); err == nil {
		f.Presets = ps
	} else if old, ok := s.ptzFactsFor(cam.Name); ok {
		f.Presets = old.Presets
	}
	if msg, ok := baichuan.ConfigMessages["versioninfo"]; ok && cam.Channel == 0 {
		if doc, status, err := baichuan.ReadConfig(ctx, conn, msg); err == nil && status == 200 {
			f.Hardware, _ = fieldValue(doc, "VersionInfo/hardwareVersion")
		}
	}
	var ability []byte
	if !cam.Sleeps() && cam.Channel == 0 {
		if c, err := s.cgiDialCtx(ctx, cam); err == nil {
			ability, _ = c.Ability(ctx, cam.Username)
			c.Close()
		}
	}
	f.Location3D = location3D(ability, f.Hardware)
	f.Read = time.Now()
	if err := s.savePtzFacts(cam.Name, f); err != nil {
		log.Printf("control: %s: keeping PTZ facts: %v", cam.Name, err)
	}
	return f, nil
}

// refreshPtzPresets re-reads the presets after one was saved, so Frigate's
// list is current the next time it starts. The camera writes a save in the
// background (the emulated 823A listed it a moment later), so saved is
// added whatever the read says.
func (s *Server) refreshPtzPresets(ctx context.Context, cam Camera, conn *baichuan.Conn, saved baichuan.Preset) {
	f, ok := s.ptzFactsFor(cam.Name)
	if !ok {
		return
	}
	if ps, _, err := conn.PtzPresets(ctx); err == nil {
		f.Presets = ps
	}
	f.Presets = withPreset(f.Presets, saved)
	s.savePtzFacts(cam.Name, f)
}

// forgetPtzPreset drops a deleted preset from the kept list.
func (s *Server) forgetPtzPreset(name string, id int) {
	f, ok := s.ptzFactsFor(name)
	if !ok {
		return
	}
	kept := f.Presets[:0:0]
	for _, p := range f.Presets {
		if p.ID != id {
			kept = append(kept, p)
		}
	}
	f.Presets = kept
	s.savePtzFacts(name, f)
}

// shouldLearnPtz is whether a page visit, which has the camera connected
// anyway, should read its PTZ facts: only with ONVIF on, and at most
// hourly.
func (s *Server) shouldLearnPtz(name string) bool {
	if !s.onvifOn.Load() {
		return false
	}
	f, ok := s.ptzFactsFor(name)
	return !ok || time.Since(f.Read) > time.Hour
}
