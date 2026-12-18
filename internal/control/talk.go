package control

import (
	"context"
	"encoding/binary"
	"fmt"
	"log"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/VoltTech21/reostream/internal/baichuan"
	"github.com/VoltTech21/reostream/internal/talk"
)

// talkUpgrader refuses a request whose Origin is not this page's own host:
// without that, any site the operator visits could open a talk session
// through their logged-in browser. originMatches is the library's default
// check plus one case, Home Assistant's ingress, where the browser's host
// may reach this page only as X-Forwarded-Host.
var talkUpgrader = websocket.Upgrader{ReadBufferSize: 8192, CheckOrigin: originMatches}

// serveTalk is the camera page's talk session. The page opens the WebSocket
// with Talk and closes it with End or by being left; in between, the
// browser sends 16 bit mono PCM at ?rate= while Push to talk is held, and
// it goes to the camera's speaker through internal/talk, the same path the
// RTSP back channel uses. Text messages back are status for the page.
//
// The session stays open between presses, so pressing again is instant: a
// new session costs a login and the camera's own pause of its sound at
// each open and close. While it is open, binary messages back are the camera's
// microphone from its talk return, the talker's echo already silenced
// (talk.LiveReturn), 16 bit mono at 16 kHz, which the page plays in place
// of its players' sound: the visitor is heard while talking, the talker is
// not.
func (s *Server) serveTalk(w http.ResponseWriter, r *http.Request) {
	cam, err := s.byName(r.PathValue("name"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	rate, err := strconv.Atoi(r.URL.Query().Get("rate"))
	if err != nil || rate < 8000 || rate > 96000 {
		http.Error(w, "rate must be a sample rate between 8000 and 96000", http.StatusBadRequest)
		return
	}
	ws, err := talkUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	// One writer at a time, as the WebSocket requires: status from here,
	// the camera's sound from the goroutine below.
	var wmu sync.Mutex
	write := func(mt int, b []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		_ = ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
		return ws.WriteMessage(mt, b)
	}
	say := func(msg string) { _ = write(websocket.TextMessage, []byte(msg)) }

	sess, err := talk.Open(r.Context(), func(ctx context.Context) (*baichuan.Conn, error) {
		return baichuan.Dial(ctx, cam.Address, baichuan.Options{
			Username: cam.Username,
			Password: cam.Password,
			Channel:  cam.Channel,
			// A battery camera keeps port 9000 shut; it talks over the
			// same UDP session its video uses.
			UID: cam.UID,
			// Nothing comes back during talk; the session ends with the button.
			IdleTimeout: 24 * time.Hour,
		})
	})
	if err != nil {
		log.Printf("control: %s: talk from the page could not start: %v", cam.Name, err)
		say("Talk failed: " + err.Error())
		return
	}
	started := time.Now()
	log.Printf("control: %s: talk from the page started (%d Hz from the browser, %d Hz to the camera)", cam.Name, rate, sess.Rate())
	// How much sound the page sent, and how loud: "talking" on the page
	// with none arriving here was #55, and the log could not tell it from
	// a camera that would not play it.
	var samples int64
	peak := 0
	defer func() {
		heard := "no sound from the browser"
		if samples > 0 {
			heard = fmt.Sprintf("%.1f s of sound from the browser, loudest %s", float64(samples)/float64(rate), dbfs(peak))
		}
		log.Printf("control: %s: talk from the page ended after %s, %s", cam.Name, time.Since(started).Round(time.Second), heard)
	}()
	defer sess.Close()
	sess.SetGain(cam.TalkGainDB)
	// Live players elsewhere (a Home app watching the camera) play silence
	// while this is open; see talk.Listen.
	sess.Share(cam.Name)
	say("connected")

	// Saved to Recordings, when the camera's Save talk is on, for exactly
	// as long as the session (talkrec.go): only once the camera has taken
	// it, so a refused talk saves nothing. Finished before this returns, so
	// the clip is listed by the time the page has closed the session.
	if cam.RecordTalk {
		defer s.startTalkRecording(cam).Finish()
	}
	// A session left open ends at talkMax, as its recording does.
	limit := time.AfterFunc(talkMax, func() {
		log.Printf("control: %s: talk from the page ended at the %s limit", cam.Name, talkMax)
		say(fmt.Sprintf("ended: Ended at the %d minute limit", int(talkMax.Minutes())))
		ws.Close()
	})
	defer limit.Stop()

	done := make(chan struct{})
	defer close(done)
	ret, stopRet := talk.LiveReturn(cam.Name)
	defer stopRet()
	go func() {
		// While the page holds the session open between presses, nothing
		// is sent to the camera; a ping keeps the session from being let
		// go, as the back channel's does.
		ping := time.NewTicker(5 * time.Second)
		defer ping.Stop()
		for {
			select {
			case <-done:
				return
			case <-ping.C:
				_ = sess.Ping()
			case block := <-ret:
				b := make([]byte, 2*len(block))
				for i, v := range block {
					binary.LittleEndian.PutUint16(b[2*i:], uint16(v))
				}
				if write(websocket.BinaryMessage, b) != nil {
					return
				}
			}
		}
	}()

	notes := 0
	for {
		mt, data, err := ws.ReadMessage()
		if err != nil {
			return
		}
		if mt != websocket.BinaryMessage {
			// The page reports how its microphone was set up, once per
			// session; a few lines at most, so a page cannot fill the log.
			if notes < 3 && len(data) > 0 {
				notes++
				if len(data) > 300 {
					data = data[:300]
				}
				log.Printf("control: %s: talk: the page says %q", cam.Name, data)
			}
			continue
		}
		pcm := make([]int16, len(data)/2)
		for i := range pcm {
			v := int16(binary.LittleEndian.Uint16(data[i*2:]))
			pcm[i] = v
			if a := int(v); a > peak {
				peak = a
			} else if -a > peak {
				peak = -a
			}
		}
		samples += int64(len(pcm))
		if err := sess.Write(rate, pcm); err != nil {
			log.Printf("control: %s: talk from the page stopped: %v", cam.Name, err)
			say("Talk stopped: " + err.Error())
			return
		}
	}
}

// dbfs is a 16 bit sample's level in dB below full scale.
func dbfs(peak int) string {
	if peak <= 0 {
		return "silent"
	}
	db := math.Round(20 * math.Log10(float64(peak)/32768))
	if db >= 0 {
		return "0 dBFS (full scale)"
	}
	return fmt.Sprintf("%.0f dBFS", db)
}

// talkReports bounds how often pages can write to the log through
// serveTalkReport: a few problems a minute is plenty.
var talkReports struct {
	sync.Mutex
	at []time.Time
}

// serveTalkReport logs a problem the camera page's Talk button ran into in
// the browser (talk.js report), so it shows on the Logs page under the
// camera instead of only in the browser's console (#55).
func (s *Server) serveTalkReport(w http.ResponseWriter, r *http.Request) {
	cam, err := s.byName(r.PathValue("name"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	talkReports.Lock()
	now := time.Now()
	kept := talkReports.at[:0]
	for _, t := range talkReports.at {
		if now.Sub(t) < time.Minute {
			kept = append(kept, t)
		}
	}
	talkReports.at = kept
	full := len(kept) >= 20
	if !full {
		talkReports.at = append(talkReports.at, now)
	}
	talkReports.Unlock()
	if full {
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	msg := r.FormValue("m")
	if len(msg) > 300 {
		msg = msg[:300]
	}
	log.Printf("control: %s: talk: the page says %q", cam.Name, msg)
	w.WriteHeader(http.StatusNoContent)
}
