package control

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"sync"
	"time"
)

// The floodlight as it is now, for the camera page's button, which used to
// show the light as of the page's load: a light that went out by itself
// (a motion timer, the schedule, the Reolink app) still showed lit.
//
// Two sources. The alert connection, when the relay runs, hears each
// floodlight report the camera pushes (alarms.WatchLight) and is the truth
// as soon as the light changes. Without it, the page's own poll reads the
// light on a short connection, at most once per lightReadEvery per camera,
// and only while someone has the page open.

// lightReadEvery bounds the reads a page's poll causes when nothing pushes.
var lightReadEvery = 10 * time.Second

type lightState struct {
	Known, Lit bool
	At         time.Time
	// Live is pushed by the camera on the alert connection: current
	// until that connection is replaced.
	Live bool
}

type lightBook struct {
	mu      sync.Mutex
	m       map[string]lightState
	reading sync.Mutex
}

func (b *lightBook) get(camera string) (lightState, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	st, ok := b.m[camera]
	return st, ok
}

func (b *lightBook) set(camera string, st lightState) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.m == nil {
		b.m = map[string]lightState{}
	}
	b.m[camera] = st
}

// forget drops what a command may have made stale. A pushed state stays:
// the camera's report after the command replaces it.
func (b *lightBook) forget(camera string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if st, ok := b.m[camera]; ok && !st.Live {
		delete(b.m, camera)
	}
}

// dropLive forgets every pushed state, when the alert connections that
// kept them current are being replaced.
func (b *lightBook) dropLive() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for k, st := range b.m {
		if st.Live {
			delete(b.m, k)
		}
	}
}

// lightPushed is the alert connection's floodlight report.
func (s *Server) lightPushed(camera string, on bool) {
	switch was, ok := s.lights.get(camera); {
	case !ok || !was.Live:
		s.reports.add(camera, "floodlight "+onOff(on))
	case was.Lit != on:
		log.Printf("control: %s: the camera reports its floodlight %s", camera, onOff(on))
	}
	s.lights.set(camera, lightState{Known: true, Lit: on, At: time.Now(), Live: true})
}

// serveFloodlightNow answers the camera page's poll: {"known", "lit"}.
func (s *Server) serveFloodlightNow(w http.ResponseWriter, r *http.Request) {
	cam, err := s.byName(r.PathValue("name"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	// Never read: that would wake a battery camera every few seconds.
	if cam.Sleeps() {
		json.NewEncoder(w).Encode(lightState{})
		return
	}
	st, ok := s.lights.get(cam.Name)
	if !ok || (!st.Live && time.Since(st.At) >= lightReadEvery) {
		st = s.readLightNow(r.Context(), cam)
	}
	json.NewEncoder(w).Encode(struct {
		Known bool `json:"known"`
		Lit   bool `json:"lit"`
	}{st.Known, st.Lit})
}

// readLightNow reads cam's light the way the camera page does on load, one
// read at a time, and keeps it for lightReadEvery.
func (s *Server) readLightNow(ctx context.Context, cam Camera) lightState {
	s.lights.reading.Lock()
	defer s.lights.reading.Unlock()
	if st, ok := s.lights.get(cam.Name); ok && (st.Live || time.Since(st.At) < lightReadEvery) {
		return st
	}
	st := lightState{At: time.Now()}
	ctx, cancel := context.WithTimeout(ctx, readTimeout*2)
	defer cancel()
	if c, viaBaichuan, err := s.lightWebAPI(cam); c != nil {
		if _, state, err := readFloodlight(ctx, c, cam.Channel); err == nil {
			st.Known, st.Lit = true, state != 0
		}
		c.Close()
	} else if viaBaichuan && err == nil {
		if l, err := s.readFloodlightBC(ctx, cam); err == nil {
			st.Known, st.Lit = l.Known, l.Lit
		}
	}
	s.lights.set(cam.Name, st)
	return st
}

// hasFloodlight is whether a camera's connect report should mention its
// floodlight. Every camera pushes a floodlight report (msg 291), status 0
// on those with no light at all, so the report alone says nothing; the
// Support block's ledCtrl does (baichuan.Support.HasFloodlight). Unknown
// support keeps the mention rather than hide a real light.
func (s *Server) hasFloodlight(camera string) bool {
	cam, err := s.byName(camera)
	if err != nil {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), readTimeout)
	defer cancel()
	id := s.identForView(ctx, cam)
	return id.Support == nil || id.Support.HasFloodlight(cam.Channel)
}
