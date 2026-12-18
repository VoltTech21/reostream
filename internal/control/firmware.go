package control

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"
)

// Firmware check: the camera asked whether Reolink has newer firmware for
// it (CheckFirmware over the web API; the camera asks Reolink's servers
// itself and answers {"newFirmware": 0 or 1}). Read only: nothing is
// downloaded or installed, and it runs only when the button is pressed.
//
// Reolink's download site lists firmware by its own product ids, and the
// list that maps a model to its id was down for maintenance when this was
// written (2026-12-08), so the camera's own check is the one used. A
// camera that cannot reach the internet cannot check, and says so as an
// error or a 0; the page says which it asked.

// firmwareCacheFor is how long an answer is kept, so the page and a
// reload do not ask the camera again.
const firmwareCacheFor = 24 * time.Hour

var firmwareCache struct {
	mu  sync.Mutex
	got map[string]firmwareAnswer
}

type firmwareAnswer struct {
	At     time.Time `json:"at"`
	Newer  bool      `json:"newer"`
	Err    string    `json:"err,omitempty"`
	Detail string    `json:"detail"`
}

func (s *Server) serveFirmwareCheck(w http.ResponseWriter, r *http.Request) {
	cam, err := s.byName(r.PathValue("name"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	firmwareCache.mu.Lock()
	if firmwareCache.got == nil {
		firmwareCache.got = map[string]firmwareAnswer{}
	}
	a, ok := firmwareCache.got[cam.Name]
	firmwareCache.mu.Unlock()
	if ok && time.Since(a.At) < firmwareCacheFor && r.URL.Query().Get("again") == "" {
		json.NewEncoder(w).Encode(a)
		return
	}
	a = s.checkFirmware(r.Context(), cam)
	if a.Err == "" {
		firmwareCache.mu.Lock()
		firmwareCache.got[cam.Name] = a
		firmwareCache.mu.Unlock()
	}
	json.NewEncoder(w).Encode(a)
}

func (s *Server) checkFirmware(ctx context.Context, cam Camera) firmwareAnswer {
	a := firmwareAnswer{At: time.Now()}
	c, err := s.cgiDial(cam)
	if err != nil {
		a.Err = "could not reach the camera's web API: " + err.Error()
		return a
	}
	defer c.Close()
	// The camera waits on Reolink's servers before it answers.
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	value, _, _, err := c.Get(ctx, "CheckFirmware", cam.Channel)
	if err != nil {
		a.Err = "the camera could not check: " + err.Error()
		return a
	}
	var v struct {
		NewFirmware *int `json:"newFirmware"`
	}
	if json.Unmarshal(value, &v) != nil || v.NewFirmware == nil {
		a.Err = "the camera answered without saying"
		return a
	}
	a.Newer = *v.NewFirmware != 0
	if a.Newer {
		a.Detail = "Reolink has newer firmware for this camera. Install it from the Reolink app, or download it from reolink.com/download-center."
	} else {
		a.Detail = "Up to date: the camera asked Reolink and there is nothing newer for it."
	}
	return a
}
