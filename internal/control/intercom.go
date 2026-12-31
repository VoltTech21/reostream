package control

import (
	"context"
	"encoding/binary"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/VoltTech21/reostream/internal/baichuan"
	"github.com/VoltTech21/reostream/internal/talk"
	"github.com/gorilla/websocket"
)

// The intercom: one Push to talk heard on every ticked camera at once.
// Each camera gets its own talk session, as Talk on its page would open;
// the browser's sound is copied to each. Nothing comes back: several
// cameras' microphones at once would be noise.

type intercomCam struct {
	Name    string
	Battery bool
	// Unread: the camera has not said yet whether it has a speaker.
	Unread bool
}

// intercomCams are the cameras that can take talk, as far as known.
func (s *Server) intercomCams() []intercomCam {
	cams, _ := s.fleet()
	var out []intercomCam
	for _, c := range cams {
		sup := identCached(c).Support
		if sup != nil && !sup.CanTalkOn(c.Channel) {
			continue
		}
		out = append(out, intercomCam{Name: c.Name, Battery: c.Sleeps(), Unread: sup == nil})
	}
	return out
}

func (s *Server) serveIntercomPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, "intercom.html", struct {
		Title string
		Cams  []intercomCam
	}{Title: "Intercom", Cams: s.intercomCams()})
}

// intercomLeg is one camera's session; its own queue, so a slow camera
// does not hold back the others.
type intercomLeg struct {
	name string
	sess *talk.Session
	in   chan []int16
}

// serveIntercomTalk is the intercom's WebSocket: ?cams=a,b,c&rate=, then
// as serveTalk, 16 bit mono PCM while Push to talk is held.
func (s *Server) serveIntercomTalk(w http.ResponseWriter, r *http.Request) {
	rate, err := strconv.Atoi(r.URL.Query().Get("rate"))
	if err != nil || rate < 8000 || rate > 96000 {
		http.Error(w, "rate must be a sample rate between 8000 and 96000", http.StatusBadRequest)
		return
	}
	var cams []Camera
	for _, n := range strings.Split(r.URL.Query().Get("cams"), ",") {
		if n = strings.TrimSpace(n); n == "" {
			continue
		}
		cam, err := s.byName(n)
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		cams = append(cams, cam)
	}
	if len(cams) == 0 {
		http.Error(w, "no cameras", http.StatusBadRequest)
		return
	}
	ws, err := talkUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	var wmu sync.Mutex
	say := func(msg string) {
		wmu.Lock()
		defer wmu.Unlock()
		_ = ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_ = ws.WriteMessage(websocket.TextMessage, []byte(msg))
	}

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	legs := make([]*intercomLeg, len(cams))
	fails := make([]string, len(cams))
	var wg sync.WaitGroup
	for i, cam := range cams {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sess, err := talk.Open(ctx, func(ctx context.Context) (*baichuan.Conn, error) {
				return baichuan.Dial(ctx, cam.Address, baichuan.Options{
					Username: cam.Username, Password: cam.Password, Channel: cam.Channel, UID: cam.UID,
					IdleTimeout: 24 * time.Hour,
				})
			})
			if err != nil {
				fails[i] = cam.Name + ": " + err.Error()
				return
			}
			sess.SetGain(cam.TalkGainDB)
			sess.Share(cam.Name)
			legs[i] = &intercomLeg{name: cam.Name, sess: sess, in: make(chan []int16, 64)}
		}()
	}
	wg.Wait()
	var names, failed []string
	var live []*intercomLeg
	for i, l := range legs {
		if l == nil {
			failed = append(failed, fails[i])
			continue
		}
		live = append(live, l)
		names = append(names, l.name)
	}
	if len(live) == 0 {
		log.Printf("control: intercom could not start: %s", strings.Join(failed, "; "))
		say("Talk failed: " + strings.Join(failed, "; "))
		return
	}
	started := time.Now()
	log.Printf("control: intercom started on %s", strings.Join(names, ", "))
	defer func() {
		log.Printf("control: intercom on %s ended after %s", strings.Join(names, ", "), time.Since(started).Round(time.Second))
	}()
	var legsDone sync.WaitGroup
	for _, l := range live {
		legsDone.Add(1)
		go func() {
			defer legsDone.Done()
			defer l.sess.Close()
			ping := time.NewTicker(5 * time.Second)
			defer ping.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ping.C:
					_ = l.sess.Ping()
				case pcm := <-l.in:
					if err := l.sess.Write(rate, pcm); err != nil {
						log.Printf("control: %s: intercom stopped: %v", l.name, err)
						say(l.name + " stopped: " + err.Error())
						return
					}
				}
			}
		}()
	}
	defer legsDone.Wait()
	defer cancel()
	say("connected")
	if len(failed) > 0 {
		say(fmt.Sprintf("Talking to %s. Not reached: %s", strings.Join(names, ", "), strings.Join(failed, "; ")))
	} else {
		say("Talking to " + strings.Join(names, ", "))
	}
	limit := time.AfterFunc(talkMax, func() {
		say(fmt.Sprintf("ended: Ended at the %d minute limit", int(talkMax.Minutes())))
		ws.Close()
	})
	defer limit.Stop()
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
		for _, l := range live {
			select {
			case l.in <- pcm:
			default:
				// A camera this far behind drops a piece rather than
				// holding back everyone else.
			}
		}
	}
}
