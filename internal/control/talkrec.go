package control

import (
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Talk recordings (#55): with record_talk on, talking through a camera from
// the page saves its sub stream, picture and sound, to its Recordings. A
// tone played through talk came back loud in the camera's own audio on both
// cameras with speakers tested (FE-P fisheye and pano, 11-30), so the clip
// carries both sides of the conversation as they sounded there: the camera
// does not cancel its own speaker. It is the stream exactly as a viewer of
// /<camera>_sub.ts receives it, written to a file.

// talkTail is how long recording goes on after the talk button is let go,
// for the answer. talkMax bounds one recording, so a session left open
// cannot fill the disk. Vars so a test can shorten them.
var (
	talkTail = 5 * time.Second
	talkMax  = 10 * time.Minute
)

// talkDir is where camera's talk recordings are kept: beside the config,
// in the data folder, whether or not the clip receiver is on.
func talkDir(configPath, camera string) string {
	return filepath.Join(filepath.Dir(configPath), "talk", camera)
}

var talkStamp = regexp.MustCompile(`_talk_(\d{14})\.ts$`)

// talkRecording is one recording in progress. stop starts its tail.
type talkRecording struct {
	stop chan struct{}
	done chan struct{}
}

// Stop ends the recording talkTail from now. It does not wait for that.
func (t *talkRecording) Stop() {
	if t == nil {
		return
	}
	select {
	case <-t.stop:
	default:
		close(t.stop)
	}
}

// startTalkRecording starts saving cam's sub stream, or its main stream
// when it has no sub, and returns nil when it has neither running here.
func (s *Server) startTalkRecording(cam Camera) *talkRecording {
	if s.opts.Hubs == nil {
		return nil
	}
	h, ok := s.opts.Hubs.Hub(cam.Name + "/sub")
	if !ok {
		if h, ok = s.opts.Hubs.Hub(cam.Name + "/main"); !ok {
			return nil
		}
	}
	dir := talkDir(s.opts.ConfigPath, cam.Name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Printf("control: %s: could not save the talk recording: %v", cam.Name, err)
		return nil
	}
	path := filepath.Join(dir, cam.Name+"_talk_"+time.Now().Format("20060102150405")+".ts")
	f, err := os.Create(path)
	if err != nil {
		log.Printf("control: %s: could not save the talk recording: %v", cam.Name, err)
		return nil
	}
	// Subscribed before the header is written, as a viewer is, so nothing
	// published in between is missed.
	ch, cancel := h.Subscribe()
	t := &talkRecording{stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(t.done)
		defer cancel()
		var media int64
		if hdr := h.Header(); hdr != nil {
			_, err = f.Write(hdr)
		}
		limit := time.NewTimer(talkMax)
		defer limit.Stop()
		var tail <-chan time.Time
		stop := t.stop
		for err == nil {
			select {
			case <-stop:
				stop = nil
				tail = time.After(talkTail)
				continue
			case <-tail:
			case <-limit.C:
			case chunk, open := <-ch:
				if !open {
					break
				}
				var n int
				n, err = f.Write(chunk)
				media += int64(n)
				continue
			}
			break
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		switch {
		case err != nil:
			log.Printf("control: %s: the talk recording stopped: %v", cam.Name, err)
		case media == 0:
			// The stream sent nothing while the button was held (a battery
			// camera asleep, a stream down): no clip is better than an
			// empty one in the list.
			os.Remove(path)
		default:
			log.Printf("control: %s: saved the talk to Recordings (%s)", cam.Name, filepath.Base(path))
		}
	}()
	return t
}

// talkClip is one saved talk recording.
type talkClip struct {
	Rel        string
	Start, End time.Time
	Size       int64
}

// talkClips lists camera's talk recordings, oldest first. The start is in
// the file name; the end is when the file was last written.
func talkClips(configPath, camera string) []talkClip {
	root := talkDir(configPath, camera)
	var out []talkClip
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		m := talkStamp.FindStringSubmatch(d.Name())
		if m == nil {
			return nil
		}
		start, err := time.ParseInLocation("20060102150405", m[1], time.Local)
		if err != nil {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		end := info.ModTime()
		if end.Before(start) {
			end = start
		}
		rel, _ := filepath.Rel(root, p)
		out = append(out, talkClip{Rel: filepath.ToSlash(rel), Start: start, End: end, Size: info.Size()})
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
	return out
}

// serveTalkClip serves one talk recording, to the player or as a download.
func (s *Server) serveTalkClip(w http.ResponseWriter, r *http.Request) {
	cam, err := s.byName(r.PathValue("name"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	root := talkDir(s.opts.ConfigPath, cam.Name)
	rel := filepath.FromSlash(filepath.Clean("/" + r.URL.Query().Get("f")))
	p := filepath.Join(root, rel)
	if !strings.HasPrefix(p, root+string(filepath.Separator)) || !talkStamp.MatchString(p) {
		http.NotFound(w, r)
		return
	}
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filepath.Base(p)))
	}
	w.Header().Set("Content-Type", "video/mp2t")
	http.ServeFile(w, r, p)
}
