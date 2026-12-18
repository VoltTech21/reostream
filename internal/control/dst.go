package control

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/VoltTech21/reostream/internal/cgi"
)

// Daylight saving: the rule the camera's clock follows, the Dst document in
// CGI GetTime / SetTime. Written alone, without the Time document, so the
// clock itself is never set from a stale sample (see readFullTime). The
// bounds are the camera's own range; seen on an E1 fisheye and a Duo
// floodlight (2026-12-08): months 1-12, week 1-5 (5 the last), weekday 0-6
// from Sunday, offset 1-2 hours.

// dstFields are the form's names, each a Dst key.
var dstFields = []string{"offset", "startMon", "startWeek", "startWeekday", "startHour", "startMin",
	"endMon", "endWeek", "endWeekday", "endHour", "endMin"}

type dstView struct {
	Have, Enabled, InEffect bool
	Err                     string
	V                       map[string]int // dstFields' values
}

func readDST(ctx context.Context, c *cgi.Client) (value, rng map[string]any, inEffect bool, err error) {
	v, _, r, err := c.Get(ctx, "GetTime", 0)
	if err != nil {
		return nil, nil, false, err
	}
	var vd struct {
		Dst  map[string]any `json:"Dst"`
		Time map[string]any `json:"Time"`
	}
	var rd struct {
		Dst map[string]any `json:"Dst"`
	}
	if json.Unmarshal(v, &vd) != nil || json.Unmarshal(r, &rd) != nil || vd.Dst == nil {
		return nil, nil, false, fmt.Errorf("GetTime carried no Dst")
	}
	f, _ := vd.Time["isDst"].(float64)
	return vd.Dst, rd.Dst, f == 1, nil
}

func dstViewOf(value map[string]any, inEffect bool) dstView {
	d := dstView{Have: true, InEffect: inEffect, V: map[string]int{}}
	if f, ok := value["enable"].(float64); ok {
		d.Enabled = f == 1
	}
	for _, k := range dstFields {
		if f, ok := value[k].(float64); ok {
			d.V[k] = int(f)
		}
	}
	return d
}

func (s *Server) serveApplyDST(w http.ResponseWriter, r *http.Request) {
	cam, ok := s.timeCamera(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	if applyEveryCamera(r) {
		results := s.applyAll(r.Context(), func(ctx context.Context, c Camera) (WriteResult, error) {
			return s.writeDST(ctx, c, r.Form), nil
		})
		s.redirectFleetResults(w, r, cam, "daylight saving", results)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), probeTimeout)
	defer cancel()
	s.setFlash(w, r, flashFor(cam.Name+": daylight saving", s.writeDST(ctx, cam, r.Form)))
	http.Redirect(w, r, timeBack(r, cam), http.StatusSeeOther)
}

// writeDST writes the daylight saving rule in form to cam, on top of what
// the camera has, and reads it back.
func (s *Server) writeDST(ctx context.Context, cam Camera, form url.Values) WriteResult {
	refused := func(format string, a ...any) WriteResult {
		return WriteResult{Outcome: "refused", Detail: fmt.Sprintf(format, a...)}
	}
	c, err := s.cgiDial(cam)
	if err != nil {
		return refused("%v", err)
	}
	defer c.Close()
	cur, rng, _, err := readDST(ctx, c)
	if err != nil {
		return refused("%v", err)
	}
	next := make(map[string]any, len(cur))
	for k, v := range cur {
		next[k] = v
	}
	next["enable"] = 0
	if form.Get("enable") == "1" {
		next["enable"] = 1
	}
	for _, k := range dstFields {
		text := form.Get(k)
		if text == "" {
			continue // not on the form: left as the camera has it
		}
		n, err := strconv.Atoi(text)
		if err != nil {
			return refused("%s is %q, not a number", k, text)
		}
		if b, ok := rng[k].(map[string]any); ok {
			lo, _ := b["min"].(float64)
			hi, _ := b["max"].(float64)
			if n < int(lo) || n > int(hi) {
				return refused("%s is %d; the camera takes %d to %d", k, n, int(lo), int(hi))
			}
		}
		next[k] = n
	}
	res := WriteResult{Before: []byte(fmt.Sprint(cur))}
	if err := c.Set(ctx, "SetTime", map[string]any{"Dst": next}); err != nil {
		return refused("%v", err)
	}
	after, _, _, err := readDST(ctx, c)
	if err != nil {
		res.Outcome, res.Detail = "accepted", fmt.Sprintf("the camera took it, but reading it back failed: %v", err)
		return res
	}
	for k, want := range next {
		if fmt.Sprint(after[k]) != fmt.Sprint(want) && fmt.Sprint(after[k]) != fmt.Sprint(float64(toInt(want))) {
			res.Outcome, res.Detail = "accepted", fmt.Sprintf("the camera answered success, but %s reads %v", k, after[k])
			return res
		}
	}
	res.Outcome, res.After = "confirmed", []byte(fmt.Sprint(after))
	return res
}

func toInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case float64:
		return int(x)
	}
	return -1
}

type dstOpt struct {
	Value int
	Label string
}

func (dstView) Months() []dstOpt {
	var o []dstOpt
	for i, m := range []string{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"} {
		o = append(o, dstOpt{i + 1, m})
	}
	return o
}

func (dstView) Weeks() []dstOpt {
	return []dstOpt{{1, "first"}, {2, "second"}, {3, "third"}, {4, "fourth"}, {5, "last"}}
}

func (dstView) Weekdays() []dstOpt {
	var o []dstOpt
	for i, d := range []string{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"} {
		o = append(o, dstOpt{i, d})
	}
	return o
}

func (dstView) Hours() []dstOpt {
	var o []dstOpt
	for h := 0; h < 24; h++ {
		o = append(o, dstOpt{h, fmt.Sprintf("%02d:00", h)})
	}
	return o
}
