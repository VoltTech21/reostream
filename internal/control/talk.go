package control

import (
	"context"
	"encoding/binary"
	"log"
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

// serveTalk is the camera page's hold-to-talk button. The browser sends 16
// bit mono PCM at ?rate= over a WebSocket while the button is held, and it
// goes to the camera's speaker through internal/talk, the same path the
// RTSP back channel uses. Text messages back are status for the page.
//
// The page keeps the WebSocket, and so the camera's talk session, open for
// a while after the button is let go, so pressing again is instant: a new
// session costs a login and the camera's own pause of its sound at each
// open and close. While it is open, binary messages back are the camera's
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
		say("could not start talk: " + err.Error())
		return
	}
	started := time.Now()
	log.Printf("control: %s: talk from the page started (%d Hz from the browser, %d Hz to the camera)", cam.Name, rate, sess.Rate())
	defer func() {
		log.Printf("control: %s: talk from the page ended after %s", cam.Name, time.Since(started).Round(time.Second))
	}()
	defer sess.Close()
	sess.SetGain(cam.TalkGainDB)
	// Live players elsewhere (a Home app watching the camera) play silence
	// while this is open; see talk.Listen.
	sess.Share(cam.Name)
	say("talking, release to stop")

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

	// The page sends sound only while Talk is held, so sound is what starts
	// and extends a recording (talkrec.go): only once the camera has taken
	// the session, so a refused talk saves nothing.
	var rec *talkRecording
	tried := false
	for {
		mt, data, err := ws.ReadMessage()
		if err != nil {
			return
		}
		if mt != websocket.BinaryMessage {
			continue
		}
		pcm := make([]int16, len(data)/2)
		for i := range pcm {
			pcm[i] = int16(binary.LittleEndian.Uint16(data[i*2:]))
		}
		if err := sess.Write(rate, pcm); err != nil {
			log.Printf("control: %s: talk from the page stopped: %v", cam.Name, err)
			say("talk stopped: " + err.Error())
			return
		}
		if cam.RecordTalk {
			if !tried || rec.Over() {
				rec, tried = s.startTalkRecording(cam), true
			}
			rec.Heard()
		}
	}
}
