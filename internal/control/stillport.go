package control

import (
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A still on the streaming port (#77)
//
// GET /<cam>.jpg and /<cam>_sub.jpg on the streaming port answer with the
// camera's own JPEG, as the page's snapshot.jpg does, so Home Assistant's
// Generic Camera can take its still image from the same place and with the
// same login as its stream. The page's route sits behind the page's cookie
// login, which Generic Camera cannot send.
//
// It is only there when [rtsp] has a login (main.go mounts it behind
// server.RequireLogin), since every still is a connection to the camera
// and, for a battery camera, a wake: on an open port anyone on the network
// could keep a battery camera awake by asking. A still younger than
// stillReuse is answered again instead of asking the camera, so several
// dashboards polling at once cost the camera one snap.

// stillReuse is how long a still is good for: Generic Camera asks every
// 10 seconds while a dashboard shows it. A battery camera's is kept far
// longer, since each new one wakes it.
var stillReuse = map[bool]time.Duration{false: 5 * time.Second, true: 60 * time.Second}

type keptStill struct {
	img []byte
	at  time.Time
}

var stills struct {
	mu sync.Mutex
	m  map[string]keptStill
}

// HandlesStill reports whether r is a still on the streaming port.
func HandlesStill(r *http.Request) bool {
	return strings.HasSuffix(r.URL.Path, ".jpg") && !strings.Contains(strings.TrimPrefix(r.URL.Path, "/"), "/")
}

// StreamStill is the streaming port's still route: ctl's stills when the
// port has a login, and 404 otherwise, or when there is no control page to
// reach the cameras with. ctl may be nil.
func StreamStill(ctl *Server, login bool) http.Handler {
	if !login || ctl == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "a still on this port needs a login under [rtsp] and the control page running; see docs/setup.md", http.StatusNotFound)
		})
	}
	return http.HandlerFunc(ctl.ServeStreamStill)
}

// ServeStreamStill answers GET /<cam>.jpg (main) and /<cam>_sub.jpg (sub).
func (s *Server) ServeStreamStill(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	stem := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/"), ".jpg")
	cam, err := s.byName(stem)
	stream := "main"
	if err != nil {
		// A camera literally named "gate_sub" wins over the suffix, as
		// the stream URLs' lookup does.
		if base, cut := strings.CutSuffix(stem, "_sub"); cut {
			cam, err = s.byName(base)
			stream = "sub"
		}
	}
	if err != nil {
		http.NotFound(w, r)
		return
	}
	key := cam.Name + "/" + stream
	reuse := stillReuse[cam.Sleeps()]
	stills.mu.Lock()
	k, ok := stills.m[key]
	stills.mu.Unlock()
	if !ok || time.Since(k.at) > reuse {
		img, code, msg := s.takeStill(r.Context(), cam, stream)
		if code != 0 {
			if code == http.StatusServiceUnavailable {
				w.Header().Set("Retry-After", strconv.Itoa(int(silentFor.Seconds())))
			}
			if code > 0 {
				http.Error(w, msg, code)
			}
			return
		}
		k = keptStill{img: img, at: time.Now()}
		stills.mu.Lock()
		if stills.m == nil {
			stills.m = map[string]keptStill{}
		}
		stills.m[key] = k
		stills.mu.Unlock()
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Content-Length", strconv.Itoa(len(k.img)))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Last-Modified", k.at.UTC().Format(http.TimeFormat))
	if r.Method == http.MethodHead {
		return
	}
	w.Write(k.img)
}
