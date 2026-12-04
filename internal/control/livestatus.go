package control

import (
	"encoding/json"
	"net/http"
)

// Live status: every page used to show each camera's health and stream
// numbers as of its load, so a camera that dropped still read healthy
// until a refresh. assets/livestatus.js asks for this every few seconds
// while a page is in view and updates the sidebar's dots, the Fleet
// cards and the camera page's badge. Built from memory like the Fleet
// page itself: answering it never contacts a camera.

type statusStream struct {
	Stream   string  `json:"stream"`
	State    string  `json:"state"`
	FPS      float64 `json:"fps"`
	Mb       string  `json:"mb"`
	Restarts int     `json:"restarts"`
	Error    string  `json:"error,omitempty"`
}

type statusCamera struct {
	Name    string         `json:"name"`
	State   string         `json:"state"`
	Label   string         `json:"label"`
	Streams []statusStream `json:"streams"`
}

func (s *Server) serveLiveStatus(w http.ResponseWriter, r *http.Request) {
	out := []statusCamera{}
	for _, c := range s.statusCards(RecorderURLs{}) {
		lc := statusCamera{Name: c.Camera, State: c.State, Label: stateLabel(c.State), Streams: []statusStream{}}
		for _, st := range c.Streams {
			lc.Streams = append(lc.Streams, statusStream{
				Stream: st.Stream, State: st.State, FPS: st.FPS, Mb: st.MbpsBitrate(),
				Restarts: st.Restarts, Error: st.LastError,
			})
		}
		out = append(out, lc)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(out)
}
