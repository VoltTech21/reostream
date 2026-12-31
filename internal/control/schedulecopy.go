package control

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/VoltTech21/reostream/internal/baichuan"
)

// copySchedules puts every table of src onto dst where dst has the same
// item with the same number of slots. The rest of dst is kept; what it
// lacks is counted, never added.
func copySchedules(src, dst []byte) (out []byte, copied, skipped int) {
	out = dst
	for _, it := range parseSchedules(src) {
		next, err := setSchedule(out, it.Type, it.Index, it.Table)
		if err != nil {
			skipped++
			continue
		}
		out = next
		copied++
	}
	return out, copied, skipped
}

func (s *Server) readScheduleBlock(ctx context.Context, cam Camera, get uint32) ([]byte, error) {
	conn, err := s.dial(ctx, cam)
	if err != nil {
		return nil, fmt.Errorf("could not connect")
	}
	defer conn.Close()
	rctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	doc, status, err := baichuan.ReadConfig(rctx, conn, get)
	if err != nil || status != 200 {
		return nil, fmt.Errorf("has no such schedule")
	}
	return doc, nil
}

// serveScheduleCopy copies one schedule block, every table of it, from
// this camera to the cameras ticked in its Copy panel.
func (s *Server) serveScheduleCopy(w http.ResponseWriter, r *http.Request) {
	cam, err := s.byName(r.PathValue("name"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	back := returnTo(r, "/cameras/"+url.PathEscape(cam.Name))
	done := func(f Flash) {
		s.setFlash(w, r, f)
		http.Redirect(w, r, back, http.StatusSeeOther)
	}
	block, title := r.FormValue("block"), ""
	for _, sb := range schedBlocks {
		if sb.Block == block {
			title = sb.Title
		}
	}
	pair, ok := pairForName(block)
	if title == "" || !ok {
		http.Error(w, fmt.Sprintf("%q is not a schedule", block), http.StatusBadRequest)
		return
	}
	targets := r.Form["to"]
	if len(targets) == 0 {
		done(Flash{Outcome: "refused", Message: "Pick at least one camera."})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), probeTimeout*time.Duration(1+len(targets)))
	defer cancel()
	src, err := s.readScheduleBlock(ctx, cam, pair.Get)
	if err != nil {
		done(Flash{Outcome: "refused", Message: cam.Name + ": " + title + ": " + err.Error()})
		return
	}
	var ok2, failed []string
	for _, name := range targets {
		if name == cam.Name {
			continue
		}
		note, err := s.copyScheduleTo(ctx, src, name, pair.Get, pair.Set)
		if err != nil {
			failed = append(failed, name+" ("+err.Error()+")")
			continue
		}
		ok2 = append(ok2, name+note)
	}
	f := Flash{Outcome: "confirmed"}
	switch {
	case len(failed) == 0:
		f.Message = title + " copied to " + strings.Join(ok2, ", ")
	case len(ok2) == 0:
		f.Outcome = "refused"
		f.Message = title + " not copied: " + strings.Join(failed, "; ")
	default:
		f.Message = title + " copied to " + strings.Join(ok2, ", ") + ". Not copied: " + strings.Join(failed, "; ")
	}
	done(f)
}

func (s *Server) copyScheduleTo(ctx context.Context, src []byte, name string, get, set uint32) (string, error) {
	target, err := s.byName(name)
	if err != nil {
		return "", fmt.Errorf("not found")
	}
	doc, err := s.readScheduleBlock(ctx, target, get)
	if err != nil {
		return "", err
	}
	body, copied, skipped := copySchedules(src, doc)
	if copied == 0 {
		return "", fmt.Errorf("none of its tables match this camera's")
	}
	res, err := s.writeBlock(ctx, target, set, body, true)
	if err != nil {
		return "", err
	}
	if res.Outcome == "refused" {
		return "", fmt.Errorf("%s", res.Detail)
	}
	if skipped > 0 {
		return fmt.Sprintf(" (%d it does not have skipped)", skipped), nil
	}
	return "", nil
}
