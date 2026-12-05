package control

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Talk recordings (#55): with record_talk on, talking through a camera from
// the page saves its sub stream, picture and sound, to its Recordings. A
// tone played through talk came back loud in the camera's own audio on both
// cameras with speakers tested (FE-P fisheye and pano, 11-30), so the clip
// carries both sides of the conversation as they sounded there: the camera
// does not cancel its own speaker. It is the stream exactly as a viewer of
// /<camera>_sub.ts receives it, written to a file.

// One recording is one conversation, not one press: it starts with the
// first sound from the page's Talk button and ends talkTail after the last,
// so the answer after each release is in it and a back-and-forth is one
// clip (12-03; with the page now keeping its talk session open until it is
// left, ending with the session recorded the whole visit). talkMax bounds
// one recording, so a session left talking cannot fill the disk. Vars so a
// test can shorten them.
var (
	talkTail = 30 * time.Second
	talkMax  = 10 * time.Minute
)

// talkDir is where camera's talk recordings are kept: beside the config,
// in the data folder, whether or not the clip receiver is on.
func talkDir(configPath, camera string) string {
	return filepath.Join(filepath.Dir(configPath), "talk", camera)
}

var talkStamp = regexp.MustCompile(`_talk_(\d{14})\.ts$`)

// talkRecording is one conversation's recording in progress.
type talkRecording struct {
	heard chan struct{}
	stop  chan struct{}
	done  chan struct{}
	start time.Time

	mu       sync.Mutex
	until    time.Time // when it ends unless the talker speaks again
	stopOnce sync.Once
}

// Heard pushes the end of the recording out to talkTail from now: the
// talker is still talking. Nil-safe, and cheap enough for every block.
func (t *talkRecording) Heard() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.until = time.Now().Add(talkTail)
	t.mu.Unlock()
	select {
	case t.heard <- struct{}{}:
	default:
	}
}

// Stop ends the recording now instead of talkTail after the last sound:
// the page's Stop button. Sound after it starts a new recording.
func (t *talkRecording) Stop() {
	if t != nil {
		t.stopOnce.Do(func() { close(t.stop) })
	}
}

// Ends is when the recording ends if nothing more is said.
func (t *talkRecording) Ends() time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.until
}

// Over reports whether the recording has ended, so the next sound starts a
// new one. A nil recording (none could be started) is never over, so a
// camera with no stream here is not asked again on every block.
func (t *talkRecording) Over() bool {
	if t == nil {
		return false
	}
	select {
	case <-t.done:
		return true
	default:
		return false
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
	// Written as .part and renamed when it ends, so Recordings lists only
	// finished clips: one opened while still being written played as however
	// much was saved, showed its full length only after a refresh, and went
	// silent when seeked back (#55).
	path := filepath.Join(dir, cam.Name+"_talk_"+time.Now().Format("20060102150405")+".ts")
	part := path + ".part"
	f, err := os.Create(part)
	if err != nil {
		log.Printf("control: %s: could not save the talk recording: %v", cam.Name, err)
		return nil
	}
	// Subscribed before the header is written, as a viewer is, so nothing
	// published in between is missed.
	ch, cancel := h.Subscribe()
	now := time.Now()
	t := &talkRecording{heard: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{}),
		start: now, until: now.Add(talkTail)}
	s.talkRecMu.Lock()
	if s.talkRecs == nil {
		s.talkRecs = map[string]*talkRecording{}
	}
	s.talkRecs[cam.Name] = t
	s.talkRecMu.Unlock()
	go func() {
		defer close(t.done)
		defer func() {
			s.talkRecMu.Lock()
			if s.talkRecs[cam.Name] == t {
				delete(s.talkRecs, cam.Name)
			}
			s.talkRecMu.Unlock()
		}()
		defer cancel()
		var media int64
		if hdr := h.Header(); hdr != nil {
			_, err = f.Write(hdr)
		}
		limit := time.NewTimer(talkMax)
		defer limit.Stop()
		tail := time.NewTimer(talkTail)
		defer tail.Stop()
		for err == nil {
			select {
			case <-t.heard:
				tail.Reset(talkTail)
				continue
			case <-tail.C:
			case <-limit.C:
			case <-t.stop:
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
		case media == 0:
			// The stream sent nothing during the conversation (a battery
			// camera asleep, a stream down): no clip is better than an
			// empty one in the list.
			os.Remove(part)
			if err != nil {
				log.Printf("control: %s: the talk recording stopped: %v", cam.Name, err)
			}
			return
		case err != nil:
			// What was saved before the failure is kept.
			log.Printf("control: %s: the talk recording stopped: %v", cam.Name, err)
		}
		if rerr := os.Rename(part, path); rerr != nil {
			log.Printf("control: %s: could not save the talk recording: %v", cam.Name, rerr)
			return
		}
		if err == nil {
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

// serveTalkDelete deletes one talk recording (f, as serveTalkClip takes
// it) or, with all=1, every one of the camera's. They are reostream's own
// files in the data folder, and a test session or two adds up (#55).
func (s *Server) serveTalkDelete(w http.ResponseWriter, r *http.Request) {
	cam, err := s.byName(r.PathValue("name"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	root := talkDir(s.opts.ConfigPath, cam.Name)
	var paths []string
	if r.FormValue("all") == "1" {
		for _, c := range talkClips(s.opts.ConfigPath, cam.Name) {
			paths = append(paths, filepath.Join(root, filepath.FromSlash(c.Rel)))
		}
	} else {
		p, ok := talkPath(root, r.FormValue("f"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		paths = []string{p}
	}
	n := 0
	for _, p := range paths {
		if err := os.Remove(p); errors.Is(err, fs.ErrNotExist) {
			http.NotFound(w, r)
			return
		} else if err != nil {
			log.Printf("control: %s: could not delete talk recording %s: %v", cam.Name, filepath.Base(p), err)
			http.Error(w, "could not delete "+filepath.Base(p)+": "+err.Error(), http.StatusInternalServerError)
			return
		}
		n++
	}
	log.Printf("control: %s: deleted %d talk recording(s)", cam.Name, n)
	fmt.Fprintf(w, "deleted %d\n", n)
}

// talkPath is the file a talk recording's f names under root, refusing
// anything outside it or not named like one.
func talkPath(root, f string) (string, bool) {
	rel := filepath.FromSlash(filepath.Clean("/" + f))
	p := filepath.Join(root, rel)
	if !strings.HasPrefix(p, root+string(filepath.Separator)) || !talkStamp.MatchString(p) {
		return "", false
	}
	return p, true
}

// serveTalkClip serves one talk recording, to the player or as a download.
func (s *Server) serveTalkClip(w http.ResponseWriter, r *http.Request) {
	cam, err := s.byName(r.PathValue("name"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	p, ok := talkPath(talkDir(s.opts.ConfigPath, cam.Name), r.URL.Query().Get("f"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filepath.Base(p)))
	}
	w.Header().Set("Content-Type", "video/mp2t")
	http.ServeFile(w, r, p)
}

// talkRecordingNow is cam's talk recording in progress, or nil.
func (s *Server) talkRecordingNow(camera string) *talkRecording {
	s.talkRecMu.Lock()
	defer s.talkRecMu.Unlock()
	return s.talkRecs[camera]
}

// serveTalkRecordingState tells the camera page whether a talk recording is
// being saved, for its indicator by the Talk button (talk.js): how long it
// has run and how long until it ends if nothing more is said. It answers
// from memory.
func (s *Server) serveTalkRecordingState(w http.ResponseWriter, r *http.Request) {
	cam, err := s.byName(r.PathValue("name"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	var out struct {
		On      bool    `json:"on"`
		Seconds float64 `json:"seconds"`
		Left    float64 `json:"left"`
		Tail    float64 `json:"tail"`
	}
	out.Tail = talkTail.Seconds()
	if t := s.talkRecordingNow(cam.Name); t != nil && !t.Over() {
		now := time.Now()
		out.On, out.Seconds = true, now.Sub(t.start).Seconds()
		if left := t.Ends().Sub(now).Seconds(); left > 0 {
			out.Left = left
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(out)
}

// serveTalkRecordingStop ends cam's talk recording now (the indicator's
// Stop), so it is saved without waiting out the tail.
func (s *Server) serveTalkRecordingStop(w http.ResponseWriter, r *http.Request) {
	cam, err := s.byName(r.PathValue("name"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if t := s.talkRecordingNow(cam.Name); t != nil {
		t.Stop()
		<-t.done
	}
	w.WriteHeader(http.StatusNoContent)
}

// recoverTalkParts saves a talk recording left as .part by a restart in the
// middle of it, so it is listed instead of hidden for good. The camera's
// recording in progress, if any, is left alone.
func (s *Server) recoverTalkParts(camera string) {
	if s.talkRecordingNow(camera) != nil {
		return
	}
	dir := talkDir(s.opts.ConfigPath, camera)
	parts, _ := filepath.Glob(filepath.Join(dir, "*_talk_*.ts.part"))
	for _, p := range parts {
		if err := os.Rename(p, strings.TrimSuffix(p, ".part")); err != nil {
			log.Printf("control: %s: could not save an unfinished talk recording: %v", camera, err)
		}
	}
}
