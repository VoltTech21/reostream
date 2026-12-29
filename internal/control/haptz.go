package control

import (
	"context"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/VoltTech21/reostream/internal/baichuan"
	"github.com/VoltTech21/reostream/internal/mqtt"
)

// Pan, tilt, zoom and presets in Home Assistant (#76)
//
// A camera whose Support block says PTZ gets buttons to move it and to
// stop, zoom buttons when it zooms, and a select of its saved presets. A
// button moves one step, ptzStep at the Live tab's speed, then stops by
// itself, so a press in Home Assistant can never leave the camera turning;
// the stop button ends a move to a preset. The commands go over the same
// held connection as the Live tab's pad (withPtzConn).
//
// Zoom and the presets are read off a wired camera at most every
// ptzInfoEvery, on the connection learnControls makes anyway. A battery
// camera is never woken for them: it gets what the ONVIF facts kept from
// when it was last awake, and the move buttons, which wake it when pressed,
// as the Live tab's pad does.

// ptzStep is how long one button press moves the camera.
var ptzStep = 700 * time.Millisecond

// ptzInfoEvery is how often a wired camera's zoom and presets are read
// again, so a preset saved in the Reolink app shows up in the select.
var ptzInfoEvery = 15 * time.Minute

type ptzInfo struct {
	zoom    bool
	presets []baichuan.Preset
	at      time.Time
}

var ptzInfos struct {
	mu sync.Mutex
	m  map[string]ptzInfo
}

// haPtz is what a PTZ camera's entities need: whether it zooms and its
// presets. ok is false for a camera with no PTZ.
func (s *Server) haPtz(ctx context.Context, cam Camera, sup *baichuan.Support) (ptzInfo, bool) {
	if sup == nil || !sup.HasPTZ() {
		return ptzInfo{}, false
	}
	ptzInfos.mu.Lock()
	in, ok := ptzInfos.m[cam.Name]
	ptzInfos.mu.Unlock()
	if ok && time.Since(in.at) < ptzInfoEvery {
		return in, true
	}
	if cam.Sleeps() {
		f, _ := s.ptzFactsFor(cam.Name)
		return ptzInfo{zoom: f.Zoom, presets: f.Presets}, true
	}
	rctx, cancel := context.WithTimeout(ctx, readTimeout*2)
	defer cancel()
	v := s.readPresets(rctx, cam)
	if v.PresetErr != "" && ok {
		return in, true // keep what was read before
	}
	in = ptzInfo{zoom: v.HasZoom, presets: v.Presets, at: time.Now()}
	ptzInfos.mu.Lock()
	if ptzInfos.m == nil {
		ptzInfos.m = map[string]ptzInfo{}
	}
	ptzInfos.m[cam.Name] = in
	ptzInfos.mu.Unlock()
	return in, true
}

// ptzKinds are the PTZ entities in for a camera.
func ptzKinds(in ptzInfo) []string {
	out := []string{"ptz_left", "ptz_right", "ptz_up", "ptz_down"}
	if in.zoom {
		out = append(out, "ptz_zoom_in", "ptz_zoom_out")
	}
	out = append(out, "ptz_stop")
	if len(in.presets) > 0 {
		out = append(out, "ptz_preset")
	}
	return out
}

func presetNames(ps []baichuan.Preset) []string {
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, p.Name)
	}
	return out
}

// ptzMoves maps a button to the pad's command.
var ptzMoves = map[string]string{
	"ptz_left": "left", "ptz_right": "right", "ptz_up": "up", "ptz_down": "down",
	"ptz_zoom_in": "zoomInc", "ptz_zoom_out": "zoomDec", "ptz_stop": "stop",
}

// handlePtzCommand carries out a PTZ button press or a preset choice. It
// reports whether kind was a PTZ kind.
func (s *Server) handlePtzCommand(ctx context.Context, mq *mqtt.Client, prefix string, cam Camera, kind, payload string) bool {
	if cmd, ok := ptzMoves[kind]; ok {
		if payload != "PRESS" {
			log.Printf("control: %s: %s command %q is not PRESS", cam.Name, kind, payload)
			return true
		}
		err := s.withPtzConn(ctx, cam, func(conn *baichuan.Conn) error { return conn.PtzControl(ctx, cmd, ptzSpeed) })
		if err == nil && cmd != "stop" {
			select {
			case <-time.After(ptzStep):
			case <-ctx.Done():
			}
			// Stopped even when ctx has ended, so a move never runs on.
			sctx, cancel := context.WithTimeout(context.Background(), readTimeout)
			err = s.withPtzConn(sctx, cam, func(conn *baichuan.Conn) error { return conn.PtzControl(sctx, "stop", ptzSpeed) })
			cancel()
		}
		if err != nil {
			log.Printf("control: %s: %s: %v", cam.Name, kind, err)
		}
		return true
	}
	if kind != "ptz_preset" {
		return false
	}
	ptzInfos.mu.Lock()
	in := ptzInfos.m[cam.Name]
	ptzInfos.mu.Unlock()
	if len(in.presets) == 0 {
		f, _ := s.ptzFactsFor(cam.Name)
		in.presets = f.Presets
	}
	// The command topics are read upper-cased (listenCommands), so the
	// name is matched without case.
	for _, p := range in.presets {
		if strings.EqualFold(p.Name, payload) {
			if err := s.withPtzConn(ctx, cam, func(conn *baichuan.Conn) error { return conn.PtzPreset(ctx, "toPos", p.ID, p.Name) }); err != nil {
				log.Printf("control: %s: preset %q: %v", cam.Name, p.Name, err)
				return true
			}
			mq.Publish(prefix+"/"+cam.Name+"/ptz_preset", []byte(p.Name), 0, true)
			return true
		}
	}
	log.Printf("control: %s: no preset named %q", cam.Name, payload)
	return true
}
