package control

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/VoltTech21/reostream/internal/config"
	"github.com/VoltTech21/reostream/internal/talk"
)

// Quick replies: named clips a camera with a speaker plays on demand, from a
// button beside Talk, the doorbell's quick reply done for any camera with a
// speaker. One of them can be the doorbell's auto reply: played when the
// button is pressed and nobody answers in time (reply_on_press). Kept by
// reostream and played over talk, as sound_follows' clip is; nothing is
// written to the camera.

const replyMax = 30 * time.Second

// replyName turns what a person typed into a name kept as a file name:
// letters, digits, spaces and dashes, at most 40.
func replyName(s string) (string, error) {
	s = strings.TrimSpace(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == ' ', r == '-':
			b.WriteRune(r)
		}
	}
	n := strings.Join(strings.Fields(b.String()), " ")
	if n == "" {
		return "", fmt.Errorf("give the reply a name, in letters and digits")
	}
	if len(n) > 40 {
		n = n[:40]
	}
	return n, nil
}

func (s *Server) replyDir(camera string) string {
	return filepath.Join(filepath.Dir(s.opts.ConfigPath), "sounds", camera, "replies")
}

type replyInfo struct {
	Name    string
	Seconds float64
}

func (s *Server) replies(camera string) []replyInfo {
	ents, err := os.ReadDir(s.replyDir(camera))
	if err != nil {
		return nil
	}
	var out []replyInfo
	for _, e := range ents {
		n, ok := strings.CutSuffix(e.Name(), ".pcm")
		if !ok || e.IsDir() {
			continue
		}
		if fi, err := e.Info(); err == nil {
			out = append(out, replyInfo{Name: n, Seconds: float64(fi.Size()/2) / clipRate})
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

func (s *Server) replyPath(camera, name string) (string, error) {
	n, err := replyName(name)
	if err != nil {
		return "", err
	}
	return filepath.Join(s.replyDir(camera), n+".pcm"), nil
}

// serveReplyUpload saves a reply: ?name= and the page's 16 kHz PCM.
func (s *Server) serveReplyUpload(w http.ResponseWriter, r *http.Request) {
	cam, err := s.byName(r.PathValue("name"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	path, err := s.replyPath(cam.Name, r.URL.Query().Get("reply"))
	if err != nil {
		jsonReply(w, false, err.Error())
		return
	}
	limit := int64(replyMax.Seconds()) * clipRate * 2
	raw, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil || len(raw) < 2 || len(raw)%2 != 0 {
		jsonReply(w, false, "the reply did not arrive whole")
		return
	}
	if int64(len(raw)) > limit {
		jsonReply(w, false, fmt.Sprintf("a reply is at most %d seconds", int(replyMax.Seconds())))
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		jsonReply(w, false, err.Error())
		return
	}
	if err := os.WriteFile(path+".new", raw, 0o644); err != nil {
		jsonReply(w, false, err.Error())
		return
	}
	if err := os.Rename(path+".new", path); err != nil {
		jsonReply(w, false, err.Error())
		return
	}
	jsonReply(w, true, fmt.Sprintf("saved %q, %.1f seconds", strings.TrimSuffix(filepath.Base(path), ".pcm"), float64(len(raw)/2)/clipRate))
}

// serveReplyPlay plays one reply now and answers once it has played.
func (s *Server) serveReplyPlay(w http.ResponseWriter, r *http.Request) {
	cam, err := s.byName(r.PathValue("name"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	name := r.URL.Query().Get("reply")
	path, err := s.replyPath(cam.Name, name)
	if err != nil {
		jsonReply(w, false, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), replyMax+15*time.Second)
	defer cancel()
	if err := s.playPCM(ctx, cam, path, fmt.Sprintf("there is no reply called %q", name)); err != nil {
		if errors.Is(err, errClipBusy) {
			err = errors.New("the speaker is in use; try again when it is free")
		}
		jsonReply(w, false, err.Error())
		return
	}
	log.Printf("control: %s: played the quick reply %q", cam.Name, name)
	jsonReply(w, true, "played")
}

func (s *Server) serveReplyDelete(w http.ResponseWriter, r *http.Request) {
	cam, err := s.byName(r.PathValue("name"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	back := "/cameras/" + url.PathEscape(cam.Name) + "/settings/audio"
	path, err := s.replyPath(cam.Name, r.FormValue("reply"))
	if err == nil {
		err = os.Remove(path)
	}
	if err != nil {
		s.setFlash(w, r, Flash{Outcome: "refused", Message: cam.Name + ": reply not deleted: " + err.Error()})
	} else {
		s.setFlash(w, r, Flash{Outcome: "confirmed", Message: fmt.Sprintf("%s: reply %q deleted", cam.Name, r.FormValue("reply"))})
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// serveAutoReply sets or clears the doorbell's auto reply: config only.
func (s *Server) serveAutoReply(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	back := "/cameras/" + url.PathEscape(name) + "/settings/audio"
	if _, err := s.byName(name); err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	reply := strings.TrimSpace(r.FormValue("reply"))
	cam, note, err := s.editCamera(name, func(cam *config.Camera) error {
		cam.ReplyOnPress, cam.ReplyWait = "", 0
		if reply == "" {
			return nil
		}
		n, err := replyName(reply)
		if err != nil {
			return err
		}
		wait, err := formSeconds(r.FormValue("wait"), "wait")
		if err != nil {
			return err
		}
		cam.ReplyOnPress, cam.ReplyWait = n, wait
		return nil
	})
	f := Flash{Outcome: "confirmed"}
	switch {
	case err != nil:
		f = Flash{Outcome: "refused", Message: name + ": auto reply not saved: " + err.Error()}
	case cam.ReplyOnPress == "":
		f.Message = name + ": auto reply off"
	default:
		f.Message = fmt.Sprintf("%s: a press nobody answers within %d s plays %q", name, cam.ReplyWait, cam.ReplyOnPress)
		if _, err := os.Stat(filepath.Join(s.replyDir(name), cam.ReplyOnPress+".pcm")); err != nil {
			f.Outcome = "accepted"
			f.Message += ", but there is no reply by that name yet: upload it below"
		}
	}
	if note != "" {
		f.Message += " " + note
	}
	s.setFlash(w, r, f)
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// pressReplier plays a doorbell's auto reply when a press goes unanswered.
type pressReplier struct {
	s *Server
	// play plays path on camera; the Server's speaker, or a test's.
	play  func(ctx context.Context, camera, path string) error
	rules map[string]config.Camera // by camera name, those with reply_on_press
	mu    sync.Mutex
	wait  map[string]bool // a press already waiting, per camera
}

func newPressReplier(s *Server, cams []config.Camera) *pressReplier {
	p := &pressReplier{s: s, rules: map[string]config.Camera{}, wait: map[string]bool{}}
	p.play = func(ctx context.Context, camera, path string) error {
		cam, err := s.byName(camera)
		if err != nil {
			return err
		}
		return s.playPCM(ctx, cam, path, fmt.Sprintf("there is no reply at %s", path))
	}
	for _, c := range cams {
		if c.ReplyOnPress != "" {
			p.rules[c.Name] = c
			log.Printf("control: %s: a press nobody answers within %ds plays %q", c.Name, c.ReplyWait, c.ReplyOnPress)
		}
	}
	return p
}

// press is the camera's visitor event starting.
func (p *pressReplier) press(ctx context.Context, camera string, at time.Time) {
	rule, ok := p.rules[camera]
	if !ok {
		return
	}
	p.mu.Lock()
	if p.wait[camera] {
		p.mu.Unlock()
		return // already waiting on an earlier press
	}
	p.wait[camera] = true
	p.mu.Unlock()
	go func() {
		defer func() { p.mu.Lock(); delete(p.wait, camera); p.mu.Unlock() }()
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Duration(rule.ReplyWait) * time.Second):
		}
		if !talk.LastOpened(camera).Before(at) {
			log.Printf("control: %s: the press was answered; no auto reply", camera)
			return
		}
		pctx, cancel := context.WithTimeout(ctx, replyMax+15*time.Second)
		defer cancel()
		path := filepath.Join(p.s.replyDir(camera), rule.ReplyOnPress+".pcm")
		if err := p.play(pctx, camera, path); err != nil {
			log.Printf("control: %s: auto reply not played: %v", camera, err)
			return
		}
		log.Printf("control: %s: played the auto reply %q", camera, rule.ReplyOnPress)
	}()
}
