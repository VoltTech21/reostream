package control

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/VoltTech21/reostream/internal/adpcm"
	"github.com/VoltTech21/reostream/internal/baichuan"
)

// Custom siren sound: the page decodes any audio file in the browser to 16
// kHz mono 16-bit PCM and posts it here; it is encoded to the camera's raw
// ADPCM stream, uploaded (import audio 261 + save 262) and selected as the
// siren sound (audio cfg audioSelect 1), the same three steps the Reolink app
// takes. The app records at most 5 seconds, but the camera takes more: an E1
// fisheye (2026-12-08) accepted 80000 bytes of ADPCM, 10 s, and refused
// 88000 with a 400 on the header, and played all 10 s on the siren.

const soundMaxBytes = 10 * 16000 * 2

func (s *Server) serveSound(w http.ResponseWriter, r *http.Request) {
	cam, err := s.byName(r.PathValue("name"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	reply := func(ok bool, detail string) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"ok": ok, "detail": detail})
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, soundMaxBytes+1))
	if err != nil || len(raw) < 2 || len(raw)%2 != 0 {
		reply(false, "the sound did not arrive whole")
		return
	}
	if len(raw) > soundMaxBytes {
		reply(false, "a siren sound is at most 10 seconds")
		return
	}
	pcm := make([]int16, len(raw)/2)
	for i := range pcm {
		pcm[i] = int16(binary.LittleEndian.Uint16(raw[2*i:]))
	}
	ctx, cancel := context.WithTimeout(r.Context(), probeTimeout)
	defer cancel()
	conn, err := s.dial(ctx, cam)
	if err != nil {
		reply(false, err.Error())
		return
	}
	defer conn.Close()
	if err := baichuan.UploadSound(ctx, conn, adpcm.EncodeStream(pcm)); err != nil {
		if strings.Contains(err.Error(), "sound header") && strings.Contains(err.Error(), "400") {
			// Refused on its size alone, before any of it was sent.
			reply(false, "the camera refused a sound this long; try a shorter one")
			return
		}
		reply(false, err.Error())
		return
	}
	// Select it, as the app does after saving one.
	pair, _ := pairForName("audio cfg get")
	doc, status, err := baichuan.ReadConfig(ctx, conn, pair.Get)
	if err == nil && status == 200 {
		if body, err := setField(doc, "audioCfg/audioSelect", "1"); err == nil {
			baichuan.WriteConfig(ctx, conn, pair.Set, body)
		}
	}
	reply(true, fmt.Sprintf("uploaded %.1f seconds and set as the siren sound", float64(len(pcm))/16000))
}

// serveSoundTest plays the selected siren sound once on the camera (play
// stop audio, 263, the app's Sound Test).
func (s *Server) serveSoundTest(w http.ResponseWriter, r *http.Request) {
	cam, err := s.byName(r.PathValue("name"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	ctx, cancel := context.WithTimeout(r.Context(), probeTimeout)
	defer cancel()
	conn, err := s.dial(ctx, cam)
	if err != nil {
		json.NewEncoder(w).Encode(map[string]any{"ok": false, "detail": err.Error()})
		return
	}
	defer conn.Close()
	status, err := baichuan.WriteConfig(ctx, conn, baichuan.MsgIDPlayStopAudio, baichuan.SirenXML(cam.Channel))
	if err != nil || status != 200 {
		json.NewEncoder(w).Encode(map[string]any{"ok": false, "detail": fmt.Sprintf("%v %s", err, baichuan.ExplainStatus(status))})
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"ok": true, "detail": "playing"})
}
